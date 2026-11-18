//go:build linux && (amd64 || arm64)

package securityaudit

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/cilium/ebpf"
	"github.com/cilium/ebpf/ringbuf"
	"github.com/cilium/ebpf/rlimit"
)

// TestFileAggregateRunnerDrain exercises the real event loop and flushes an incomplete final window on Close.
func TestFileAggregateRunnerDrain(t *testing.T) {
	if os.Getenv("SECURITY_AUDIT_TEST_BPF") != "1" {
		t.Skip("requires isolated privileged Linux with host PID namespace")
	}
	dir := t.TempDir()
	target, err := os.CreateTemp(dir, "target-")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	info, err := target.Stat()
	if err != nil {
		t.Fatal(err)
	}
	inode := info.Sys().(*syscall.Stat_t).Ino
	cfg := DefaultConfig()
	cfg.Modules = "file"
	cfg.PIDs = fmt.Sprint(os.Getpid())
	cfg.Output = filepath.Join(dir, "audit.log")
	cfg.RingbufSize = "4MB"
	cfg.FileRWMode = "aggregate"
	cfg.FileRWAggregateInterval = "5s"
	cfg.StatsInterval = "0"
	runner, err := Start(context.Background(), cfg, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 512; i++ {
		if _, err := target.Write([]byte("payload\n")); err != nil {
			t.Error(err)
			break
		}
	}
	closed := make(chan error, 1)
	go func() { closed <- runner.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("shutdown did not drain kernel aggregates")
	}
	paths, err := filepath.Glob(filepath.Join(dir, "audit-*.log"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("output shards: %v %v", paths, err)
	}
	var operations, totalBytes uint64
	for _, path := range paths {
		file, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		scanner := bufio.NewScanner(file)
		for scanner.Scan() {
			var record aggregateFileRecord
			if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
				t.Fatal(err)
			}
			if record.Inode == inode && record.EventType == "file_write" {
				if record.Aggregation != "5s" {
					t.Fatalf("raw I/O escaped kernel aggregation: %s", scanner.Text())
				}
				operations += record.Operations
				totalBytes += record.Bytes
			}
		}
		if err := scanner.Err(); err != nil {
			t.Fatal(err)
		}
		file.Close()
	}
	if operations != 512 || totalBytes != 512*8 {
		t.Fatalf("final window lost operations: count=%d bytes=%d", operations, totalBytes)
	}
}

// TestFileAggregateBackpressure keeps failed exports intact and proves request retry idempotence.
func TestFileAggregateBackpressure(t *testing.T) {
	if os.Getenv("SECURITY_AUDIT_TEST_BPF") != "1" {
		t.Skip("requires privileged isolated Linux")
	}
	if err := rlimit.RemoveMemlock(); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadSelectedBPFObjects(moduleFile, false, compatibilityProfile{fileBackend: fileBackendKprobe}, ebpf.CollectionOptions{}, sshBtrfsLayout{}, 64<<10, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer loaded.Close()
	control := bpfFileAggregateControl{MinWindowNs: 10 * uint64(time.Second)}
	if err := loaded.collection.Maps["file_aggregate_control_map"].Put(uint32(0), control); err != nil {
		t.Fatal(err)
	}
	entries := loaded.collection.Maps["file_aggregates"]
	program := loaded.programs["handle_file_aggregate_flush"]
	run := func(key bpfFileAggregateKey, id uint64) uint32 {
		t.Helper()
		var data bytes.Buffer
		if err := binary.Write(&data, binary.NativeEndian, bpfFileAggregateRequest{Key: key, RequestId: id}); err != nil {
			t.Fatal(err)
		}
		result, _, err := program.Test(append(make([]byte, 14), data.Bytes()...))
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	var blocked bpfFileAggregateKey
	var request uint64
	published := 0
	for i := 0; i < 256; i++ {
		key := bpfFileAggregateKey{WindowStartNs: uint64(time.Second), Pid: 7, Device: 1, Inode: uint64(i + 1), EventType: eventFileWriteAggregate}
		value := bpfFileAggregateValue{}
		value.Event.Header.EventType = eventFileWriteAggregate
		value.Event.Header.Pid = 7
		value.Event.WindowStartNs = key.WindowStartNs
		value.Event.WindowEndNs = key.WindowStartNs + uint64(5*time.Second)
		value.Event.Inode = key.Inode
		value.Event.Operations = 2
		value.Event.Bytes = 17
		if err := entries.Put(key, value); err != nil {
			t.Fatal(err)
		}
		request++
		result := run(key, request)
		if result == 1 {
			blocked = key
			break
		}
		if result != 0 {
			t.Fatalf("export result=%d", result)
		}
		published++
		if result := run(key, request); result != 0 {
			t.Fatalf("idempotent retry result=%d", result)
		}
	}
	if blocked.Inode == 0 {
		t.Fatal("failed to fill the test ring")
	}
	var retained bpfFileAggregateValue
	if err := entries.Lookup(blocked, &retained); err != nil || retained.Event.Operations != 2 {
		t.Fatalf("backpressure lost counters: %+v %v", retained, err)
	}
	reader, err := ringbuf.NewReader(loaded.objects.Events)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	consume := func() int {
		t.Helper()
		count := 0
		reader.SetDeadline(time.Now().Add(50 * time.Millisecond))
		for {
			record, err := reader.Read()
			if errors.Is(err, os.ErrDeadlineExceeded) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := decodeAuditEvent(record.RawSample, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			if aggregate, ok := decoded.(aggregateFileRecord); !ok || aggregate.Operations != 2 {
				t.Fatalf("bad aggregate: %+v", decoded)
			}
			count++
		}
		return count
	}
	if count := consume(); count != published {
		t.Fatalf("duplicate/missing exports: %d want %d", count, published)
	}
	request++
	if result := run(blocked, request); result != 0 {
		t.Fatalf("retry after draining result=%d", result)
	}
	if count := consume(); count != 1 {
		t.Fatalf("retained aggregate exported %d times", count)
	}
	if err := entries.Lookup(blocked, &retained); !errors.Is(err, ebpf.ErrKeyNotExist) {
		t.Fatalf("exported entry retained: %v", err)
	}
}

// TestFileAggregateConcurrentWindows checks exact totals while a window seal races multiple writers.
func TestFileAggregateConcurrentWindows(t *testing.T) {
	if os.Getenv("SECURITY_AUDIT_TEST_BPF") != "1" {
		t.Skip("requires privileged isolated Linux with host PID namespace")
	}
	if err := rlimit.RemoveMemlock(); err != nil {
		t.Fatal(err)
	}
	file, err := os.CreateTemp(t.TempDir(), "concurrent-")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	inode := info.Sys().(*syscall.Stat_t).Ino
	profile := compatibilityProfile{fileBackend: fileBackendKprobe}
	loaded, err := loadSelectedBPFObjects(moduleFile, true, profile, ebpf.CollectionOptions{}, sshBtrfsLayout{}, 64<<10, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer loaded.Close()
	if _, err := configureProcessScope(loaded.objects, []uint32{uint32(os.Getpid())}, moduleFile); err != nil {
		t.Fatal(err)
	}
	reader, err := ringbuf.NewReader(loaded.objects.Events)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	links, err := attachAuditPrograms(loaded, moduleFile, true, profile)
	if err != nil {
		t.Fatal(err)
	}
	defer closeLinks(links)
	f := newFileAggregateFlusher(loaded, 5*time.Second, 64<<10)
	var group sync.WaitGroup
	var finished atomic.Bool
	for worker := 0; worker < 8; worker++ {
		group.Add(1)
		go func() {
			defer group.Done()
			for i := 0; i < 512; i++ {
				if _, err := syscall.Write(int(file.Fd()), []byte("12345678")); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	go func() { group.Wait(); finished.Store(true) }()
	virtual := time.Now().UTC().Truncate(5 * time.Second)
	var operations, totalBytes uint64
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if finished.Load() && !f.draining {
			closeLinks(links)
			f.beginDrain()
		}
		virtual = virtual.Add(5 * time.Second)
		if err := f.step(virtual); err != nil {
			t.Fatal(err)
		}
		if f.drained() {
			break
		}
		reader.SetDeadline(time.Now().Add(5 * time.Millisecond))
		record, err := reader.Read()
		if errors.Is(err, os.ErrDeadlineExceeded) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := decodeAuditEvent(record.RawSample, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if aggregate, ok := decoded.(aggregateFileRecord); ok {
			f.acknowledge()
			if aggregate.Inode == inode && aggregate.EventType == "file_write" {
				operations += aggregate.Operations
				totalBytes += aggregate.Bytes
			}
		}
	}
	group.Wait()
	if !f.drained() || operations != 4096 || totalBytes != 4096*8 {
		t.Fatalf("concurrent seal lost/duplicated I/O: operations=%d bytes=%d drained=%t", operations, totalBytes, f.drained())
	}
}

// TestFileAggregateCapacityReportsLoss prevents a bounded map from silently evicting unexported totals.
func TestFileAggregateCapacityReportsLoss(t *testing.T) {
	if os.Getenv("SECURITY_AUDIT_TEST_BPF") != "1" {
		t.Skip("requires privileged isolated Linux with host PID namespace")
	}
	if err := rlimit.RemoveMemlock(); err != nil {
		t.Fatal(err)
	}
	file, err := os.CreateTemp(t.TempDir(), "capacity-")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	profile := compatibilityProfile{fileBackend: fileBackendKprobe}
	loaded, err := loadSelectedBPFObjects(moduleFile, true, profile, ebpf.CollectionOptions{}, sshBtrfsLayout{}, 64<<10, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer loaded.Close()
	if _, err := configureProcessScope(loaded.objects, []uint32{uint32(os.Getpid())}, moduleFile); err != nil {
		t.Fatal(err)
	}
	entries := loaded.collection.Maps["file_aggregates"]
	for i := 0; i < fileAggregateCapacity; i++ {
		if err := entries.Put(bpfFileAggregateKey{Inode: uint64(i + 1)}, bpfFileAggregateValue{}); err != nil {
			t.Fatal(err)
		}
	}
	links, err := attachAuditPrograms(loaded, moduleFile, true, profile)
	if err != nil {
		t.Fatal(err)
	}
	defer closeLinks(links)
	if _, err := file.Write([]byte("full\n")); err != nil {
		t.Fatal(err)
	}
	count, err := ebpf.PossibleCPU()
	if err != nil {
		t.Fatal(err)
	}
	values := make([]uint64, count)
	if err := loaded.objects.Stats.Lookup(uint32(19), &values); err != nil {
		t.Fatal(err)
	}
	var lost uint64
	for _, value := range values {
		lost += value
	}
	if lost == 0 {
		t.Fatal("full aggregate map lost an operation without health counter")
	}
	var first bpfFileAggregateValue
	if err := entries.Lookup(bpfFileAggregateKey{Inode: 1}, &first); err != nil {
		t.Fatalf("unexported key silently evicted: %v", err)
	}
}
