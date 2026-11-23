package securityaudit

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"net"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	sshCommandMaxBytes = 64 * 1024
	sshChunkLast       = 1
	sshChunkTruncated  = 2
	sshChunkReadFailed = 4
	sshCommandTimeout  = 5 * time.Second
	sshPendingLimit    = 1024
)

// wireSSHSession is the generation-bound connection snapshot shared with audit.c.
type wireSSHSession struct {
	StartTicks        uint64
	SessionStartTicks uint64
	SocketInode       uint64
	Netns             uint64
	SSHDPID           uint32
	SocketFD          int32
	SessionPID        uint32
	LoginUID          uint32
	RemotePort        uint32
	HaveUser          uint32
	Username          [64]int8
	RemoteIP          [48]int8
}

// wireSSHCommandPrefix precedes a bounded variable-length command chunk.
type wireSSHCommandPrefix struct {
	Header        wireEventHeader
	Session       wireSSHSession
	CommandID     uint64
	Source        uint32
	ChunkIndex    uint32
	CapturedBytes uint32
	Flags         uint32
}

type sshCommandChunk struct {
	wireSSHCommandPrefix
	received time.Time
	data     []byte
}

// sshCommandRecord is the public SSH command JSONL contract; absent metadata stays null.
type sshCommandRecord struct {
	ReceiveTime      time.Time `json:"receivetime"`
	EventTime        time.Time `json:"event_time"`
	EventType        string    `json:"event_type"`
	ConnectionKey    *string   `json:"connection_key"`
	CommandID        string    `json:"command_id"`
	PID              uint32    `json:"pid"`
	TID              uint32    `json:"tid"`
	UID              uint32    `json:"uid"`
	Shell            string    `json:"shell"`
	Username         *string   `json:"username"`
	SSHDPID          *uint32   `json:"sshd_pid"`
	SocketFD         *int32    `json:"socket_fd"`
	RemoteIP         *string   `json:"remote_ip"`
	RemotePort       *uint32   `json:"remote_port"`
	Command          string    `json:"command"`
	Source           string    `json:"source"`
	Truncated        bool      `json:"truncated"`
	Incomplete       bool      `json:"incomplete"`
	InvalidUTF8      bool      `json:"invalid_utf8"`
	MetadataComplete bool      `json:"metadata_complete"`
}

type sshCommandKey struct {
	pid, tid uint32
	id       uint64
}
type sshProcessKey struct {
	pid   uint32
	start uint64
}
type sshCommandAssembly struct {
	first      sshCommandChunk
	data       []byte
	next       uint32
	last       bool
	incomplete bool
	truncated  bool
}

// sshCommandProcessor joins chunks without deriving command text from terminal escape sequences.
type sshCommandProcessor struct {
	pending            map[sshCommandKey]*sshCommandAssembly
	confirmed          map[sshProcessKey]sshCommandChunk
	eventTime          func(uint64) time.Time
	enrich             func(uint32, *wireSSHSession)
	discardedRemote    uint64
	incompleteCount    uint64
	discardedParse     uint64
	parseTransportLoss uint64
	parseRenderFailure uint64
}

// newSSHCommandProcessor injects timestamp conversion and metadata enrichment for deterministic tests.
func newSSHCommandProcessor(eventTime func(uint64) time.Time, enrich func(uint32, *wireSSHSession)) *sshCommandProcessor {
	return &sshCommandProcessor{pending: make(map[sshCommandKey]*sshCommandAssembly),
		confirmed: make(map[sshProcessKey]sshCommandChunk),
		eventTime: eventTime, enrich: enrich}
}

// decodeSSHCommandEvent rejects malformed sizes, flags, source identifiers and excessive chunks.
func decodeSSHCommandEvent(raw []byte, received time.Time) (sshCommandChunk, error) {
	var prefix wireSSHCommandPrefix
	size := binary.Size(prefix)
	if len(raw) < size {
		return sshCommandChunk{}, fmt.Errorf("SSH command prefix: size=%d expected>=%d", len(raw), size)
	}
	if err := binary.Read(bytes.NewReader(raw[:size]), binary.NativeEndian, &prefix); err != nil {
		return sshCommandChunk{}, err
	}
	maxIndex := uint32(16)
	if prefix.Source == 1 {
		maxIndex = sshBashNodeLimit - 1
	}
	if prefix.CapturedBytes > 4095 || prefix.ChunkIndex > maxIndex || prefix.Flags & ^uint32(7) != 0 ||
		len(raw) != size+int(prefix.CapturedBytes) || prefix.Source > 3 ||
		(prefix.Header.EventType == eventSSHCommand && prefix.Source == 0) ||
		(prefix.Header.EventType == eventSSHExec && (prefix.CapturedBytes != 0 || prefix.ChunkIndex != 0)) {
		return sshCommandChunk{}, fmt.Errorf("invalid SSH command chunk: source=%d index=%d bytes=%d size=%d flags=%d", prefix.Source, prefix.ChunkIndex, prefix.CapturedBytes, len(raw), prefix.Flags)
	}
	return sshCommandChunk{prefix, received.UTC(), append([]byte(nil), raw[size:]...)}, nil
}

// add emits complete parser snapshots after rendering, but waits for successful exec for remote requests.
func (p *sshCommandProcessor) add(chunk sshCommandChunk) []*sshCommandRecord {
	var result []*sshCommandRecord
	process := sshProcessKey{chunk.Header.PID, chunk.Session.StartTicks}
	if chunk.Header.EventType == eventSSHExec {
		for key, state := range p.pending {
			if state.first.Source != 3 || key.pid != process.pid || state.first.Session.StartTicks != process.start {
				continue
			}
			if state.last {
				result = appendSSHRecord(result, p.finish(key, state, &chunk))
			} else {
				p.confirmed[process] = chunk
			}
		}
		return result
	}
	key := sshCommandKey{chunk.Header.PID, chunk.Header.TID, chunk.CommandID}
	state := p.pending[key]
	if state == nil {
		if len(p.pending) >= sshPendingLimit {
			result = append(result, p.evictOldest()...)
		}
		state = &sshCommandAssembly{first: chunk}
		p.pending[key] = state
	}
	// Missing chunks never become silently complete commands; retain only the contiguous prefix.
	if chunk.ChunkIndex != state.next {
		state.incomplete = true
	}
	// Each Zsh part repeats the validated code-size prefix; preserve it only once.
	payload := chunk.data
	if chunk.Source == 2 {
		if len(payload) < 4 || (chunk.ChunkIndex != 0 && (len(state.data) < 4 || !bytes.Equal(state.data[:4], payload[:4]))) {
			state.incomplete = true
		} else if chunk.ChunkIndex != 0 {
			payload = payload[4:]
		}
	}
	if !state.incomplete {
		remaining := sshCommandMaxBytes - len(state.data)
		count := len(payload)
		if count > remaining {
			count = remaining
			state.truncated = true
		}
		state.data = append(state.data, payload[:count]...)
	}
	state.next = chunk.ChunkIndex + 1
	state.incomplete = state.incomplete || chunk.Flags&sshChunkReadFailed != 0
	state.truncated = state.truncated || chunk.Flags&sshChunkTruncated != 0
	state.last = chunk.Flags&sshChunkLast != 0
	if state.last {
		if chunk.Source == 3 {
			if confirmation, ok := p.confirmed[process]; ok {
				result = appendSSHRecord(result, p.finish(key, state, &confirmation))
			}
		} else {
			result = appendSSHRecord(result, p.finish(key, state, nil))
		}
	}
	return result
}

// appendSSHRecord omits dropped parser snapshots from the output list.
func appendSSHRecord(records []*sshCommandRecord, record *sshCommandRecord) []*sshCommandRecord {
	if record != nil {
		return append(records, record)
	}
	return records
}

// finish formats one immutable input snapshot and erases the retained raw buffer.
func (p *sshCommandProcessor) finish(key sshCommandKey, state *sshCommandAssembly, confirmation *sshCommandChunk) *sshCommandRecord {
	delete(p.pending, key)
	if state.first.Source == 3 {
		delete(p.confirmed, sshProcessKey{key.pid, state.first.Session.StartTicks})
	}
	session := state.first.Session
	shell := map[uint32]string{1: "bash", 2: "zsh"}[state.first.Source]
	if confirmation != nil {
		session = confirmation.Session
		state.first.Header.UID = confirmation.Header.UID
		shell = int8ArrayString(confirmation.Header.Comm[:])
	}
	if p.enrich != nil {
		p.enrich(key.pid, &session)
	}
	var connectionKey *string
	if session.Netns != 0 && session.SocketInode != 0 {
		value := fmt.Sprintf("%d__%d", session.Netns, session.SocketInode)
		connectionKey = &value
	}
	defer clear(state.data)
	defer clear(state.first.data)
	var text []byte
	if state.first.Source == 3 {
		text = append([]byte(nil), state.data...)
	} else {
		var err error
		if state.incomplete || state.truncated || !state.last {
			p.discardedParse++
			p.parseTransportLoss++
			return nil
		}
		if state.first.Source == 1 {
			text, err = renderBashSnapshot(state.data)
		} else {
			text, err = renderZshSnapshot(state.data)
		}
		if err != nil {
			p.discardedParse++
			p.parseRenderFailure++
			return nil
		}
	}
	defer clear(text)
	if len(text) == 0 && !state.incomplete {
		return nil
	}
	record := &sshCommandRecord{ReceiveTime: state.first.received.Local(),
		EventTime: p.eventTime(state.first.Header.TimestampNs).Local(), EventType: "ssh_command",
		ConnectionKey: connectionKey,
		CommandID:     fmt.Sprintf("%d_%d_%d", key.pid, key.tid, key.id),
		PID:           key.pid, TID: key.tid, UID: state.first.Header.UID, Shell: shell,
		Command:   string(bytes.ToValidUTF8(text, []byte("\ufffd"))),
		Source:    map[uint32]string{1: "bash_read_command", 2: "zsh_parse_event", 3: "ssh_exec"}[state.first.Source],
		Truncated: state.truncated, Incomplete: state.incomplete || !state.last, InvalidUTF8: !utf8.Valid(text)}
	if session.HaveUser != 0 {
		name := int8ArrayString(session.Username[:])
		if name != "" {
			record.Username = &name
		}
	}
	if session.SSHDPID != 0 {
		value := session.SSHDPID
		record.SSHDPID = &value
	}
	if session.SocketFD >= 0 {
		value := session.SocketFD
		record.SocketFD = &value
	}
	if ip := int8ArrayString(session.RemoteIP[:]); net.ParseIP(ip) != nil {
		record.RemoteIP = &ip
	}
	if session.RemotePort > 0 && session.RemotePort <= 65535 {
		value := session.RemotePort
		record.RemotePort = &value
	}
	record.MetadataComplete = connectionKey != nil && session.SessionPID != 0 && session.SessionStartTicks != 0 &&
		record.Username != nil && record.SSHDPID != nil && record.SocketFD != nil && record.RemoteIP != nil && record.RemotePort != nil && shell != ""
	if record.Incomplete {
		p.incompleteCount++
	}
	return record
}

// evictOldest bounds retained command memory without reporting an unconfirmed remote request as executed.
func (p *sshCommandProcessor) evictOldest() []*sshCommandRecord {
	var oldest sshCommandKey
	var state *sshCommandAssembly
	for key, candidate := range p.pending {
		if state == nil || candidate.first.received.Before(state.first.received) {
			oldest, state = key, candidate
		}
	}
	if state == nil {
		return nil
	}
	if state.first.Source == 3 {
		clear(state.data)
		delete(p.pending, oldest)
		delete(p.confirmed, sshProcessKey{oldest.pid, state.first.Session.StartTicks})
		p.discardedRemote++
		return nil
	}
	state.incomplete = true
	return appendSSHRecord(nil, p.finish(oldest, state, nil))
}

// flushExpired handles missing last chunks and bounded remote-exec confirmation waits.
func (p *sshCommandProcessor) flushExpired(now time.Time, all bool) []*sshCommandRecord {
	var records []*sshCommandRecord
	for key, state := range p.pending {
		if !all && now.Sub(state.first.received) < sshCommandTimeout {
			continue
		}
		if state.first.Source == 3 {
			process := sshProcessKey{key.pid, state.first.Session.StartTicks}
			if confirmation, ok := p.confirmed[process]; ok {
				state.incomplete = true
				records = appendSSHRecord(records, p.finish(key, state, &confirmation))
			} else {
				clear(state.data)
				delete(p.pending, key)
				p.discardedRemote++
			}
		} else {
			state.incomplete = true
			records = appendSSHRecord(records, p.finish(key, state, nil))
		}
	}
	for key, confirmation := range p.confirmed {
		if all || now.Sub(confirmation.received) >= sshCommandTimeout {
			delete(p.confirmed, key)
		}
	}
	return records
}

// remove flushes exited generations before clearing their successful-exec confirmations.
func (p *sshCommandProcessor) remove(pid uint32) []*sshCommandRecord {
	var records []*sshCommandRecord
	for key, state := range p.pending {
		if key.pid != pid {
			continue
		}
		if state.first.Source == 3 {
			process := sshProcessKey{pid, state.first.Session.StartTicks}
			if confirmation, ok := p.confirmed[process]; ok {
				state.incomplete = true
				records = appendSSHRecord(records, p.finish(key, state, &confirmation))
			} else {
				clear(state.data)
				delete(p.pending, key)
				p.discardedRemote++
			}
		} else {
			state.incomplete = true
			records = appendSSHRecord(records, p.finish(key, state, nil))
		}
	}
	for key := range p.confirmed {
		if key.pid == pid {
			delete(p.confirmed, key)
		}
	}
	return records
}

// sshShellName normalizes a shell path without rewriting unknown shell identities.
func sshShellName(path string) string {
	if slash := strings.LastIndexByte(path, '/'); slash >= 0 {
		return path[slash+1:]
	}
	return path
}

// copySSHString copies a bounded metadata value with an explicit NUL terminator.
func copySSHString(destination []int8, value string) {
	clear(destination)
	for i := 0; i < len(value) && i < len(destination)-1; i++ {
		destination[i] = int8(value[i])
	}
}
