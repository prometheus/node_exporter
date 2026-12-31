package securityaudit

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

var fixtureReceiveTime = time.Date(2026, 8, 27, 2, 30, 0, 123456789, time.UTC)

// TestDecodeInetCSKAccept verifies the exact public event type and IPv4 fields.
func TestDecodeInetCSKAccept(t *testing.T) {
	event := wireNetworkEvent{Family: addressFamilyIPv4, LocalPort: 8443, RemotePort: 51342,
		LocalAddr: [16]uint8{10, 0, 0, 10}, RemoteAddr: [16]uint8{10, 0, 0, 20}}
	event.Header.EventType = eventInetCSKAccept
	event.Header.PID, event.Header.TID, event.Header.UID, event.Header.GID = 4210, 4213, 1000, 1000
	copyInt8(event.Header.Comm[:], "server")
	record := decodeFixture(t, event)
	network, ok := record.(networkRecord)
	if !ok || network.EventType != "inet_csk_accept" || network.LocalIP != "10.0.0.10" || network.RemoteIP != "10.0.0.20" {
		t.Fatalf("unexpected network record: %#v", record)
	}
	encoded, err := json.Marshal(network)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}
	text := string(encoded)
	if !strings.Contains(text, `"receivetime"`) || strings.Contains(text, "observed_at") || strings.Contains(text, "tcp_accept") {
		t.Fatalf("unexpected JSON schema: %s", text)
	}
}

// TestDecodeExecArgv verifies NUL-delimited argv and the truncation marker.
func TestDecodeExecArgv(t *testing.T) {
	event := wireExecEvent{Argc: 2, ArgvTruncated: 1, PPID: 1200}
	event.Header.EventType, event.Header.PID, event.Header.TID = eventProcessExec, 4210, 4210
	copyInt8(event.Header.Comm[:], "less")
	copyInt8(event.Executable[:], "/usr/bin/less")
	copyInt8(event.Argv[:], "less")
	copyInt8(event.Argv[5:], "/var/log/messages")
	record := decodeFixture(t, event)
	exec, ok := record.(processExecRecord)
	if !ok || len(exec.Argv) != 2 || exec.Argv[1] != "/var/log/messages" || !exec.ArgvTruncated {
		t.Fatalf("unexpected exec record: %#v", record)
	}
	encoded, err := json.Marshal(exec)
	if err != nil || !strings.Contains(string(encoded), `"pid":4210`) || !strings.Contains(string(encoded), `"argv":["less","/var/log/messages"]`) {
		t.Fatalf("unexpected exec JSON: %s error=%v", encoded, err)
	}
}

// TestDecodeLongExecArgv checks that a long classpath and the final argument survive decoding.
func TestDecodeLongExecArgv(t *testing.T) {
	event := wireExecEvent{Argc: 64}
	event.Header.EventType = eventProcessExec
	classpath := strings.Repeat("a", 8190)
	// Place the last argument beyond the previous 4096-byte event payload.
	copyInt8(event.Argv[:], "java\x00-classpath\x00"+classpath+"\x00"+strings.Repeat("-X\x00", 60)+"Main")
	exec := decodeFixture(t, event).(processExecRecord)
	if len(exec.Argv) != 64 || exec.Argv[2] != classpath || exec.Argv[63] != "Main" || exec.ArgvTruncated {
		t.Fatalf("unexpected exec decode: argc=%d truncated=%t", len(exec.Argv), exec.ArgvTruncated)
	}
}

// TestDecodeFileAndSignal verifies stable file path and signal target semantics.
func TestDecodeFileAndSignal(t *testing.T) {
	fileEvent := wireFileEvent{Device: 2049, Inode: 123456, RequestedBytes: 4096, Bytes: 1024,
		PathOffset: 500, PathResolved: 1, Success: 1}
	fileEvent.Header.EventType, fileEvent.Header.PID = eventFileRead, 4210
	copyInt8(fileEvent.Path[500:], "/tmp/a")
	fileRecord, ok := decodeFixture(t, fileEvent).(fileIORecord)
	if !ok || fileRecord.Path != "/tmp/a" || fileRecord.Bytes != 1024 {
		t.Fatalf("unexpected file record: %#v", fileRecord)
	}

	signalEvent := wireSignalEvent{Target: -88, Signal: 15, TargetKind: signalTargetProcessGroup,
		SyscallKind: auditSyscallKill, Success: 1}
	signalEvent.Header.EventType = eventSignalSend
	signalRecord, ok := decodeFixture(t, signalEvent).(signalRecord)
	if !ok || signalRecord.TargetProcessGroup == nil || *signalRecord.TargetProcessGroup != 88 {
		t.Fatalf("unexpected signal record: %#v", signalRecord)
	}
}

// TestDecodeSignaledExit verifies null exit_code for signal termination.
func TestDecodeSignaledExit(t *testing.T) {
	event := wireProcessEvent{Signal: 15}
	event.Header.EventType, event.Header.PID, event.Header.TID = eventProcessExit, 7, 7
	record := decodeFixture(t, event)
	exit, ok := record.(processExitRecord)
	if !ok || exit.ExitCode != nil || exit.Signal != 15 {
		t.Fatalf("unexpected exit record: %#v", record)
	}
}

// TestDecodeIPv6 verifies the complete 16-byte address path.
func TestDecodeIPv6(t *testing.T) {
	local := [16]uint8{0x20, 0x01, 0x0d, 0xb8, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0x10}
	remote := [16]uint8{0x20, 0x01, 0x0d, 0xb8, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0x20}
	family, localIP, remoteIP, err := decodeAddresses(addressFamilyIPv6, local, remote)
	if err != nil || family != "ipv6" || localIP != "2001:db8::10" || remoteIP != "2001:db8::20" {
		t.Fatalf("decoded = %s %s %s error=%v", family, localIP, remoteIP, err)
	}
}

// decodeFixture serializes a fixture using the same native ABI as RingBuffer records.
func decodeFixture[T any](t *testing.T, event T) any {
	t.Helper()
	var raw bytes.Buffer
	if err := binary.Write(&raw, binary.NativeEndian, event); err != nil {
		t.Fatalf("binary.Write() error = %v", err)
	}
	record, err := decodeAuditEvent(raw.Bytes(), fixtureReceiveTime)
	if err != nil {
		t.Fatalf("decodeAuditEvent() error = %v", err)
	}
	return record
}

// copyInt8 fills a generated C-style char buffer for test fixtures.
func copyInt8(destination []int8, value string) {
	for index := 0; index < len(value) && index < len(destination)-1; index++ {
		destination[index] = int8(value[index])
	}
}
