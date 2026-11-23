package securityaudit

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// sshCommandFixture creates a complete authenticated command with changeable transport identity.
func sshCommandFixture(text string, source uint32) sshCommandChunk {
	c := sshCommandChunk{received: time.Unix(1000, 0).UTC(), data: []byte(text)}
	if source == 1 {
		c.data = bashFixtureSnapshot(text)
	}
	if source == 2 {
		c.data = zshFixtureSnapshot(text)
	}
	c.Header = wireEventHeader{TimestampNs: 100, EventType: eventSSHCommand, PID: 20, TID: 20, UID: 1000}
	c.Session = wireSSHSession{StartTicks: 100, SessionStartTicks: 100, SocketInode: 50, Netns: 10, SSHDPID: 10, SocketFD: 4, SessionPID: 20, LoginUID: 1000, RemotePort: 52345, HaveUser: 1}
	copyInt8(c.Session.Username[:], "alice")
	copyInt8(c.Session.RemoteIP[:], "2001:db8::1")
	c.CommandID = 123
	c.Source = source
	c.CapturedBytes = uint32(len(c.data))
	c.Flags = sshChunkLast
	return c
}

// bashFixtureSnapshot encodes one simple AST word for processor tests.
func bashFixtureSnapshot(text string) []byte {
	out := make([]byte, 0, 48+len(text))
	for i, kind := range []byte{bashCommand, bashWords, bashWord} {
		var record [16]byte
		binary.LittleEndian.PutUint16(record[:], uint16(i))
		record[3] = kind
		if i > 0 {
			record[2] = 1
		}
		if i == 0 {
			record[4] = 4
		}
		if i == 2 {
			binary.LittleEndian.PutUint32(record[12:], uint32(len(text)))
		}
		out = append(out, record[:]...)
	}
	return append(out, text...)
}

// zshFixtureSnapshot encodes one simple word and its string table.
func zshFixtureSnapshot(text string) []byte {
	out := make([]byte, 4+12, 4+12+len(text)+1)
	binary.LittleEndian.PutUint32(out, 12)
	binary.LittleEndian.PutUint32(out[4:], 6|(1<<5))
	return append(append(out, text...), 0)
}

// sshProcessorFixture isolates clock conversion from kernel and wall-clock state.
func sshProcessorFixture() *sshCommandProcessor {
	return newSSHCommandProcessor(func(ns uint64) time.Time { return time.Unix(100, int64(ns)) }, nil)
}

// TestSSHCommandDecodedInput checks edited text, original identity, event time, and JSONL escaping.
func TestSSHCommandDecodedInput(t *testing.T) {
	p := sshProcessorFixture()
	c := sshCommandFixture("echo '你好'", 1)
	got := p.add(c)
	if len(got) != 1 {
		t.Fatal(got)
	}
	r := got[0]
	wantEventTime := time.Unix(100, 100)
	if r.Command != "echo '你好'" || r.Source != "bash_read_command" || !r.MetadataComplete || r.Shell != "bash" || r.ConnectionKey == nil || *r.ConnectionKey != "10__50" || r.CommandID != "20_20_123" || !r.EventTime.Equal(wantEventTime) || !r.ReceiveTime.Equal(c.received) {
		t.Fatalf("record=%+v", r)
	}
	var output bytes.Buffer
	if err := writeRecord(&output, r); err != nil {
		t.Fatal(err)
	}
	if strings.Count(output.String(), "\n") != 1 {
		t.Fatalf("JSONL=%q", output.String())
	}
	var decoded map[string]any
	if err := json.Unmarshal(output.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["receivetime"] != c.received.Local().Format(time.RFC3339Nano) || decoded["event_time"] != wantEventTime.Local().Format(time.RFC3339Nano) {
		t.Fatalf("unexpected SSH timestamps: receivetime=%v event_time=%v", decoded["receivetime"], decoded["event_time"])
	}
	if decoded["remote_ip"] != "2001:db8::1" || decoded["socket_fd"] != float64(4) || decoded["remote_port"] != float64(52345) || decoded["username"] != "alice" || decoded["connection_key"] != "10__50" {
		t.Fatal(decoded)
	}
	for _, field := range []string{"connection_id", "session_id"} {
		if _, exists := decoded[field]; exists {
			t.Errorf("obsolete JSON field %q", field)
		}
	}
}

// TestSSHCommandChunking covers large complete parser snapshots and missing parts.
func TestSSHCommandChunking(t *testing.T) {
	for _, size := range []int{49, 4095, 4096, 65535, 65536} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			p := sshProcessorFixture()
			text := strings.Repeat("x", size-48)
			c := sshCommandFixture(text, 1)
			var got []*sshCommandRecord
			data := c.data
			for i := uint32(0); len(data) > 0; i++ {
				n := min(len(data), 4095)
				part := c
				part.data = append([]byte(nil), data[:n]...)
				part.ChunkIndex = i
				part.Flags = 0
				data = data[n:]
				if len(data) == 0 {
					part.Flags = sshChunkLast
				}
				got = append(got, p.add(part)...)
			}
			if len(got) != 1 || got[0].Command != text || got[0].Incomplete || got[0].Truncated {
				t.Fatalf("invalid %d-byte assembly", size)
			}
		})
	}
	p := sshProcessorFixture()
	first := sshCommandFixture("prefix", 1)
	first.Flags = 0
	p.add(first)
	last := sshCommandFixture("suffix", 1)
	last.ChunkIndex = 2
	if got := p.add(last); len(got) != 0 || p.discardedParse != 1 {
		t.Fatal("missing chunk silently accepted")
	}
}

// TestSSHCommandZshMetaAcrossChunks decodes Unicode after reassembling a Zsh snapshot.
func TestSSHCommandZshMetaAcrossChunks(t *testing.T) {
	p := sshProcessorFixture()
	first := sshCommandFixture("echo \xe4\xbd\x83\x80", 2)
	last := first
	last.data = append(append([]byte(nil), first.data[:4]...), first.data[len(first.data)-2:]...)
	first.data = first.data[:len(first.data)-2]
	first.Flags = 0
	p.add(first)
	last.ChunkIndex = 1
	got := p.add(last)
	if len(got) != 1 || got[0].Source != "zsh_parse_event" || got[0].CommandID != "20_20_123" || got[0].Command != "echo 你" || got[0].InvalidUTF8 {
		t.Fatalf("zsh=%+v", got)
	}
}

// TestSSHRemoteWaitsForExec does not classify failed shell setup as an executed remote command.
func TestSSHRemoteWaitsForExec(t *testing.T) {
	p := sshProcessorFixture()
	request := sshCommandFixture("printf ok", 3)
	request.Header.UID = 0
	request.Session.HaveUser = 0
	if got := p.add(request); len(got) != 0 {
		t.Fatal("emitted before exec")
	}
	confirmation := sshCommandFixture("", 0)
	confirmation.Header.EventType = eventSSHExec
	confirmation.CommandID = 456
	copyInt8(confirmation.Header.Comm[:], "bash")
	got := p.add(confirmation)
	if len(got) != 1 || got[0].Command != "printf ok" || got[0].CommandID != "20_20_123" || got[0].Source != "ssh_exec" || got[0].UID != 1000 || !got[0].MetadataComplete {
		t.Fatalf("remote=%+v", got)
	}
	p = sshProcessorFixture()
	p.add(request)
	if got := p.flushExpired(request.received.Add(sshCommandTimeout), false); len(got) != 0 || p.discardedRemote != 1 {
		t.Fatal("unconfirmed remote emitted")
	}
}

// TestSSHRemoteWithoutMetadataStillEmitsAfterExec preserves command collection when metadata probes fail.
func TestSSHRemoteWithoutMetadataStillEmitsAfterExec(t *testing.T) {
	p := sshProcessorFixture()
	request := sshCommandFixture("echo SSH_EXEC_TEST", 3)
	request.Session = wireSSHSession{StartTicks: 100, SessionPID: 20, SessionStartTicks: 100, SocketFD: -1}
	if got := p.add(request); len(got) != 0 {
		t.Fatalf("unconfirmed command emitted: %v", got)
	}
	confirmation := request
	confirmation.Header.EventType = eventSSHExec
	confirmation.CommandID++
	copyInt8(confirmation.Header.Comm[:], "bash")
	confirmation.CapturedBytes, confirmation.data = 0, nil
	got := p.add(confirmation)
	if len(got) != 1 {
		t.Fatalf("expected one confirmed command, got %v", got)
	}
	r := got[0]
	if r.Source != "ssh_exec" || r.Command != "echo SSH_EXEC_TEST" || r.CommandID != "20_20_123" ||
		r.ConnectionKey != nil || r.MetadataComplete || r.Incomplete ||
		r.Username != nil || r.RemoteIP != nil || r.RemotePort != nil || r.SocketFD != nil {
		t.Fatalf("unexpected command: %+v", r)
	}
}

// TestSSHConnectionIsolation covers multiplexed channels and reuse of the same PID/socket descriptor.
func TestSSHConnectionIsolation(t *testing.T) {
	p := sshProcessorFixture()
	a := p.add(sshCommandFixture("pwd", 1))[0]
	c := sshCommandFixture("whoami", 2)
	c.Header.PID = 21
	c.Header.TID = 21
	c.Session.StartTicks = 101
	c.Session.SessionPID = 21
	c.Session.SessionStartTicks = 101
	b := p.add(c)[0]
	if a.ConnectionKey == nil || b.ConnectionKey == nil || *a.ConnectionKey != *b.ConnectionKey || a.CommandID == b.CommandID {
		t.Fatal("multiplexed commands should share a connection key but retain separate command IDs")
	}
	c.Session.StartTicks = 102
	c.CommandID++
	c.Session.SocketInode++
	c.data = zshFixtureSnapshot("whoami")
	d := p.add(c)[0]
	if d.ConnectionKey == nil || *d.ConnectionKey != "10__51" {
		t.Fatal("different sockets must have different connection keys")
	}
	c.CommandID++
	c.Session.Netns++
	c.data = zshFixtureSnapshot("whoami")
	e := p.add(c)[0]
	if e.ConnectionKey == nil || *e.ConnectionKey != "11__51" || e.CommandID == d.CommandID {
		t.Fatal("different namespaces must have different connection keys; repeat inputs need separate command IDs")
	}
}

// TestSSHParseLossNeverEmits verifies that incomplete or truncated syntax is not logged as a command.
func TestSSHParseLossNeverEmits(t *testing.T) {
	p := sshProcessorFixture()
	c := sshCommandFixture("partial", 1)
	c.Flags = 0
	p.add(c)
	if got := p.flushExpired(c.received.Add(sshCommandTimeout), false); len(got) != 0 || p.discardedParse != 1 {
		t.Fatal("incomplete parse emitted")
	}
	c = sshCommandFixture("capped", 1)
	c.Flags = sshChunkLast | sshChunkTruncated
	if got := p.add(c); len(got) != 0 || p.discardedParse != 2 {
		t.Fatal("truncated parse emitted")
	}
}

// TestSSHMissingConnectionKeyKeepsCompleteCommand separates metadata loss from command loss.
func TestSSHMissingConnectionKeyKeepsCompleteCommand(t *testing.T) {
	for _, pair := range [][2]uint64{{0, 50}, {10, 0}, {0, 0}} {
		c := sshCommandFixture("pwd", 1)
		c.Session.Netns, c.Session.SocketInode = pair[0], pair[1]
		got := sshProcessorFixture().add(c)
		if len(got) != 1 || got[0].Command != "pwd" || got[0].ConnectionKey != nil || got[0].Incomplete || got[0].MetadataComplete {
			t.Fatalf("socket pair %v: unexpected record %v", pair, got)
		}
		raw, err := json.Marshal(got[0])
		if err != nil || !bytes.Contains(raw, []byte(`"connection_key":null`)) {
			t.Fatalf("missing explicit null key: %s, err=%v", raw, err)
		}
	}
}

// TestSSHDecodeRejectsMalformedChunks checks event routing, lengths, bounds, source values and flags.
func TestSSHDecodeRejectsMalformedChunks(t *testing.T) {
	c := sshCommandFixture("pwd", 1)
	var raw bytes.Buffer
	_ = binary.Write(&raw, binary.NativeEndian, c.wireSSHCommandPrefix)
	raw.Write(c.data)
	decoded, err := decodeAuditEvent(raw.Bytes(), c.received)
	if err != nil || !bytes.Equal(decoded.(sshCommandChunk).data, c.data) {
		t.Fatalf("decode=%v err=%v", decoded, err)
	}
	if _, err := decodeAuditEvent(raw.Bytes()[:raw.Len()-1], c.received); err == nil {
		t.Fatal("short payload accepted")
	}
	for _, mutate := range []func(*wireSSHCommandPrefix){func(p *wireSSHCommandPrefix) { p.Source = 0 }, func(p *wireSSHCommandPrefix) { p.ChunkIndex = 256 }, func(p *wireSSHCommandPrefix) { p.Flags = 8 }, func(p *wireSSHCommandPrefix) { p.CapturedBytes = 4096 }} {
		prefix := c.wireSSHCommandPrefix
		mutate(&prefix)
		raw.Reset()
		_ = binary.Write(&raw, binary.NativeEndian, prefix)
		raw.Write(c.data)
		if _, err := decodeAuditEvent(raw.Bytes(), c.received); err == nil {
			t.Fatal("malformed prefix accepted")
		}
	}
}

// TestSSHBoundedPendingMemory checks bounded assembly storage and shutdown loss reporting.
func TestSSHBoundedPendingMemory(t *testing.T) {
	p := sshProcessorFixture()
	for index := 0; index < sshPendingLimit+5; index++ {
		c := sshCommandFixture("x", 1)
		c.CommandID = uint64(index)
		c.Flags = 0
		if got := p.add(c); len(got) != 0 {
			t.Fatal("evicted parse emitted")
		}
	}
	if len(p.pending) != sshPendingLimit {
		t.Fatal(len(p.pending))
	}
	p.flushExpired(time.Now(), true)
	if len(p.pending) != 0 {
		t.Fatal("shutdown retained command buffers")
	}
}
