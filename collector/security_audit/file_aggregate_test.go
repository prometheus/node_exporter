package securityaudit

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"
)

// TestDecodeKernelFileAggregate preserves the existing JSON aggregate shape and rejects malformed windows.
func TestDecodeKernelFileAggregate(t *testing.T) {
	start := time.Unix(1700000000, 0).UTC().Truncate(5 * time.Second)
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
