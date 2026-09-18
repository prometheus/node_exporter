package securityaudit

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// TestFileAggregatorGroupsOneSecondWindow verifies the documented aggregation identity and totals.
func TestFileAggregatorGroupsOneSecondWindow(t *testing.T) {
	aggregator := newFileAggregator(time.Second)
	start := time.Date(2026, 8, 27, 8, 0, 1, 100, time.UTC)
	base := fileIORecord{ReceiveTime: start, EventType: "file_read", PID: 7, UID: 1000,
		GID: 1000, Comm: "less", Path: "/var/log/messages", PathResolved: true,
		Device: 2049, Inode: 123456, Bytes: 4096}
	aggregator.add(base)
	base.ReceiveTime = start.Add(500 * time.Millisecond)
	base.Bytes = 1024
	aggregator.add(base)

	var output bytes.Buffer
	if err := aggregator.flushCompleted(&output, start.Add(900*time.Millisecond)); err != nil {
		t.Fatalf("flushCompleted() error = %v", err)
	}
	if output.Len() != 0 {
		t.Fatalf("incomplete window output = %q", output.String())
	}
	if err := aggregator.flushCompleted(&output, start.Truncate(time.Second).Add(time.Second)); err != nil {
		t.Fatalf("flushCompleted() error = %v", err)
	}
	var record aggregateFileRecord
	if err := json.Unmarshal(bytes.TrimSpace(output.Bytes()), &record); err != nil {
		t.Fatalf("json.Unmarshal() error = %v output=%q", err, output.String())
	}
	if record.Operations != 2 || record.Bytes != 5120 || record.Aggregation != "1s" {
		t.Fatalf("unexpected aggregate record: %+v", record)
	}
	if strings.Contains(output.String(), "requested_bytes") {
		t.Fatalf("aggregate output contains call-level field: %s", output.String())
	}
}

// TestFileAggregatorUsesConfiguredWindow verifies boundaries and JSON metadata for larger windows.
func TestFileAggregatorUsesConfiguredWindow(t *testing.T) {
	aggregator := newFileAggregator(10 * time.Second)
	start := time.Date(2026, 8, 27, 8, 0, 8, 900_000_000, time.UTC)
	record := fileIORecord{ReceiveTime: start, EventType: "file_write", PID: 9, UID: 1000,
		GID: 1000, Comm: "logger", Path: "/tmp/app.log", PathResolved: true,
		Device: 2049, Inode: 55, Bytes: 100}
	aggregator.add(record)
	record.ReceiveTime = start.Add(200 * time.Millisecond)
	record.Bytes = 50
	aggregator.add(record)

	var output bytes.Buffer
	if err := aggregator.flushCompleted(&output, time.Date(2026, 8, 27, 8, 0, 9, 999_999_999, time.UTC)); err != nil {
		t.Fatalf("flushCompleted() error = %v", err)
	}
	if output.Len() != 0 {
		t.Fatalf("incomplete window output = %q", output.String())
	}
	if err := aggregator.flushCompleted(&output, time.Date(2026, 8, 27, 8, 0, 10, 0, time.UTC)); err != nil {
		t.Fatalf("flushCompleted() error = %v", err)
	}
	var aggregated aggregateFileRecord
	if err := json.Unmarshal(bytes.TrimSpace(output.Bytes()), &aggregated); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}
	if aggregated.Aggregation != "10s" || aggregated.Operations != 2 || aggregated.Bytes != 150 {
		t.Fatalf("unexpected aggregate record: %+v", aggregated)
	}
	wantStart := time.Date(2026, 8, 27, 8, 0, 0, 0, time.UTC)
	if !aggregated.WindowStart.Equal(wantStart) || !aggregated.WindowEnd.Equal(wantStart.Add(10*time.Second)) {
		t.Fatalf("window = [%s,%s), want [%s,%s)", aggregated.WindowStart, aggregated.WindowEnd,
			wantStart, wantStart.Add(10*time.Second))
	}
}
