//go:build linux && (amd64 || arm64)

package securityaudit

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/cilium/ebpf"
	"golang.org/x/sys/unix"
)

const fileAggregateCapacity = 16384

// prepareFileAggregation configures kernel windows before creation; unused modes allocate only one key.
func prepareFileAggregation(spec *ebpf.CollectionSpec, interval time.Duration) error {
	capacity := uint32(1)
	if interval > 0 {
		capacity = fileAggregateCapacity
	}
	spec.Maps["file_aggregates"].MaxEntries = capacity
	if err := spec.Variables["file_aggregate_interval_ns"].Set(uint64(interval)); err != nil {
		return err
	}
	var boot unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_BOOTTIME, &boot); err != nil {
		return err
	}
	offset := uint64(time.Now().UnixNano() - boot.Nano())
	return spec.Variables["file_aggregate_wall_offset_ns"].Set(offset)
}

// fileAggregateFlusher seals windows and schedules bounded kernel exports without attaching a network hook.
type fileAggregateFlusher struct {
	entries    *ebpf.Map
	program    *ebpf.Program
	interval   time.Duration
	nextScan   time.Time
	pending    []bpfFileAggregateKey
	inFlight   int
	batchLimit int
	requestID  uint64
	draining   bool
}

// newFileAggregateFlusher uses half the ring capacity so ordinary events can still make progress.
func newFileAggregateFlusher(loaded *loadedAuditObjects, interval time.Duration, ringSize uint32) *fileAggregateFlusher {
	limit := int(ringSize) / ((binary.Size(bpfFileAggregateEvent{}) + 8) * 2)
	if limit < 1 {
		limit = 1
	}
	if limit > 64 {
		limit = 64
	}
	return &fileAggregateFlusher{entries: loaded.collection.Maps["file_aggregates"],
		program: loaded.programs["handle_file_aggregate_flush"], interval: interval, batchLimit: limit}
}

// seal moves producers to current/newer windows before enumerating eligible aggregates.
func (f *fileAggregateFlusher) seal(now time.Time) error {
	cutoff := uint64(now.UTC().Truncate(f.interval).UnixNano())
	if f.draining {
		cutoff = ^uint64(0)
	}
	status, err := f.request(bpfFileAggregateKey{WindowStartNs: cutoff})
	if err != nil {
		return fmt.Errorf("seal file aggregation window: %w", err)
	}
	if status != 2 {
		return fmt.Errorf("kernel window seal returned %d", status)
	}
	f.pending = nil
	iterator := f.entries.Iterate()
	var key bpfFileAggregateKey
	var value bpfFileAggregateValue
	for iterator.Next(&key, &value) {
		if key.WindowStartNs < cutoff {
			f.pending = append(f.pending, key)
		}
	}
	if err := iterator.Err(); err != nil {
		return fmt.Errorf("iterate file aggregates: %w", err)
	}
	sort.Slice(f.pending, func(i, j int) bool {
		a, b := f.pending[i], f.pending[j]
		if a.WindowStartNs != b.WindowStartNs {
			return a.WindowStartNs < b.WindowStartNs
		}
		if a.Pid != b.Pid {
			return a.Pid < b.Pid
		}
		if a.Device != b.Device {
			return a.Device < b.Device
		}
		if a.Inode != b.Inode {
			return a.Inode < b.Inode
		}
		return a.EventType < b.EventType
	})
	f.nextScan = now.UTC().Truncate(f.interval).Add(f.interval)
	return nil
}

// step exports another batch only after the reader consumed the previous batch, avoiding a flush burst.
func (f *fileAggregateFlusher) step(now time.Time) error {
	if f.inFlight > 0 {
		return nil
	}
	if len(f.pending) == 0 && (f.draining || !now.Before(f.nextScan)) {
		if err := f.seal(now); err != nil {
			return err
		}
	}
	for sent := 0; sent < f.batchLimit && len(f.pending) > 0; sent++ {
		result, err := f.request(f.pending[0])
		if err != nil {
			return err
		}
		switch result {
		case 0:
			f.inFlight++
			f.pending = f.pending[1:]
		case 1:
			return nil // Busy writer or full ring: retain this key and retry after reading.
		case 2:
			f.pending = f.pending[1:] // Empty/stale key was removed without publishing an event.
		default:
			return fmt.Errorf("file aggregate exporter returned %d", result)
		}
	}
	return nil
}

// request assigns an idempotency token to one atomic seal or export operation.
func (f *fileAggregateFlusher) request(key bpfFileAggregateKey) (uint32, error) {
	f.requestID++
	request := bpfFileAggregateRequest{Key: key, RequestId: f.requestID}
	var data bytes.Buffer
	if err := binary.Write(&data, binary.NativeEndian, request); err != nil {
		return 0, err
	}
	// Socket-filter test-run strips the synthetic Ethernet header before running the exporter.
	result, _, err := f.program.Test(append(make([]byte, 14), data.Bytes()...))
	if err != nil {
		return 0, fmt.Errorf("run file aggregate exporter: %w", err)
	}
	return result, nil
}

// acknowledge releases flush budget only for aggregate records actually consumed from this collection.
func (f *fileAggregateFlusher) acknowledge() {
	if f.inFlight > 0 {
		f.inFlight--
	}
}

// beginDrain must follow producer detachment so final windows cannot create an endless self-audit loop.
func (f *fileAggregateFlusher) beginDrain() { f.draining = true; f.nextScan = time.Time{} }

// drained verifies that the final, sealed snapshot has no pending or in-flight exports.
func (f *fileAggregateFlusher) drained() bool {
	if !f.draining || f.inFlight != 0 || len(f.pending) != 0 {
		return false
	}
	var key bpfFileAggregateKey
	return errors.Is(f.entries.NextKey(nil, &key), ebpf.ErrKeyNotExist)
}
