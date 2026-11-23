package securityaudit

import (
	"fmt"
	"io"
	"sort"
	"time"
)

type aggregateKey struct {
	WindowStart int64
	PID         uint32
	Device      uint64
	Inode       uint64
	EventType   string
}

type aggregateFileRecord struct {
	ReceiveTime  time.Time `json:"receivetime"`
	EventType    string    `json:"event_type"`
	Aggregation  string    `json:"aggregation"`
	WindowStart  time.Time `json:"window_start"`
	WindowEnd    time.Time `json:"window_end"`
	PID          uint32    `json:"pid"`
	UID          uint32    `json:"uid"`
	GID          uint32    `json:"gid"`
	Comm         string    `json:"comm"`
	Path         string    `json:"path"`
	PathResolved bool      `json:"path_resolved"`
	Device       uint64    `json:"device"`
	Inode        uint64    `json:"inode"`
	Operations   uint64    `json:"operations"`
	Bytes        uint64    `json:"bytes"`
}

// fileAggregator groups read/write records into fixed UTC one-second windows.
type fileAggregator struct {
	interval time.Duration
	records  map[aggregateKey]*aggregateFileRecord
}

// newFileAggregator creates empty aggregation state owned by the reader goroutine.
func newFileAggregator(interval time.Duration) *fileAggregator {
	return &fileAggregator{interval: interval, records: make(map[aggregateKey]*aggregateFileRecord)}
}

// add merges one positive-byte file I/O record into its stable file identity window.
func (aggregator *fileAggregator) add(record fileIORecord) {
	windowStart := record.ReceiveTime.Truncate(aggregator.interval).Local()
	key := aggregateKey{windowStart.UnixNano(), record.PID, record.Device, record.Inode, record.EventType}
	aggregated := aggregator.records[key]
	if aggregated == nil {
		aggregated = &aggregateFileRecord{
			ReceiveTime: windowStart.Add(aggregator.interval), EventType: record.EventType,
			Aggregation: aggregateIntervalText(aggregator.interval), WindowStart: windowStart,
			WindowEnd: windowStart.Add(aggregator.interval),
			PID:       record.PID, UID: record.UID, GID: record.GID, Comm: record.Comm,
			Path: record.Path, PathResolved: record.PathResolved, Device: record.Device, Inode: record.Inode,
		}
		aggregator.records[key] = aggregated
	}
	aggregated.Operations++
	aggregated.Bytes += record.Bytes
}

// flushCompleted writes every window whose end is not later than the supplied time.
func (aggregator *fileAggregator) flushCompleted(writer io.Writer, now time.Time) error {
	return aggregator.flush(writer, func(record *aggregateFileRecord) bool {
		return !record.WindowEnd.After(now.UTC())
	})
}

// flushAll writes all retained windows during graceful shutdown.
func (aggregator *fileAggregator) flushAll(writer io.Writer) error {
	return aggregator.flush(writer, func(*aggregateFileRecord) bool { return true })
}

// flush writes selected records in deterministic window/file order and removes them.
func (aggregator *fileAggregator) flush(writer io.Writer, selected func(*aggregateFileRecord) bool) error {
	keys := make([]aggregateKey, 0, len(aggregator.records))
	for key, record := range aggregator.records {
		if selected(record) {
			keys = append(keys, key)
		}
	}
	sort.Slice(keys, func(left, right int) bool {
		if keys[left].WindowStart != keys[right].WindowStart {
			return keys[left].WindowStart < keys[right].WindowStart
		}
		if keys[left].PID != keys[right].PID {
			return keys[left].PID < keys[right].PID
		}
		if keys[left].Device != keys[right].Device {
			return keys[left].Device < keys[right].Device
		}
		if keys[left].Inode != keys[right].Inode {
			return keys[left].Inode < keys[right].Inode
		}
		return keys[left].EventType < keys[right].EventType
	})
	for _, key := range keys {
		if err := writeRecord(writer, aggregator.records[key]); err != nil {
			return fmt.Errorf("write aggregated file event: %w", err)
		}
		delete(aggregator.records, key)
	}
	return nil
}
