package securityaudit

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"testing"
	"time"
)

// TestDecodeKernelFileAggregate verifies local timestamps and rejects malformed windows.
func TestDecodeKernelFileAggregate(t *testing.T) {
	originalLocal := time.Local
	time.Local = time.FixedZone("CST", 8*60*60)
	t.Cleanup(func() { time.Local = originalLocal })

	start := time.Date(2026, 11, 20, 6, 54, 50, 0, time.UTC)
	event := wireFileAggregateEvent{WindowStartNs: uint64(start.UnixNano()), WindowEndNs: uint64(start.Add(5 * time.Second).UnixNano()),
		Device: 2049, Inode: 42, Operations: 512, Bytes: 6656, PathResolved: 1}
	event.Header = wireEventHeader{EventType: eventFileWriteAggregate, PID: 7, UID: 1000, GID: 1000}
	copyInt8(event.Header.Comm[:], "writer")
	copyInt8(event.Path[:], "/tmp/data")
	decoded := decodeFixture(t, event)
	record, ok := decoded.(aggregateFileRecord)
	if !ok || record.Aggregation != "5s" || record.EventType != "file_write" || record.Operations != 512 || record.Bytes != 6656 ||
		record.PID != 7 || record.Path != "/tmp/data" || !record.WindowStart.Equal(start) || !record.ReceiveTime.Equal(start.Add(5*time.Second)) {
		t.Fatalf("aggregate=%+v", decoded)
	}
	var output bytes.Buffer
	if err := writeRecord(&output, record); err != nil {
		t.Fatalf("writeRecord() error = %v", err)
	}
	var timestamps struct {
		ReceiveTime string `json:"receivetime"`
		WindowStart string `json:"window_start"`
		WindowEnd   string `json:"window_end"`
	}
	if err := json.Unmarshal(output.Bytes(), &timestamps); err != nil {
		t.Fatalf("json.Unmarshal() error = %v", err)
	}
	if timestamps.ReceiveTime != "2026-11-20T14:54:55+08:00" || timestamps.WindowStart != "2026-11-20T14:54:50+08:00" ||
		timestamps.WindowEnd != timestamps.ReceiveTime {
		t.Fatalf("unexpected aggregate timestamps: %+v", timestamps)
	}

	for _, edit := range []func(*wireFileAggregateEvent){
		func(e *wireFileAggregateEvent) { e.WindowEndNs = e.WindowStartNs },
		func(e *wireFileAggregateEvent) { e.WindowEndNs = e.WindowStartNs + uint64(2*time.Second) },
		func(e *wireFileAggregateEvent) { e.Operations = 0 },
	} {
		invalid := event
		edit(&invalid)
		var data bytes.Buffer
		if err := binary.Write(&data, binary.NativeEndian, invalid); err != nil {
			t.Fatal(err)
		}
		if _, err := decodeAuditEvent(data.Bytes(), time.Now()); err == nil {
			t.Fatal("invalid aggregate accepted")
		}
	}
}
