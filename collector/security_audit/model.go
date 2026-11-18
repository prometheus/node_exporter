package securityaudit

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"net"
	"time"
)

const (
	eventProcessFork = iota + 1
	eventProcessExec
	eventProcessExit
	eventInetCSKAccept
	eventFileOpen
	eventFileRead
	eventFileWrite
	eventFileClose
	eventFileUnlink
	eventDirectoryRemove
	eventSignalSend
	eventSSHSessionRefresh
	eventSSHCommand
	eventSSHSessionExit
	eventSSHReserved
	eventSSHExec
	eventFileReadAggregate
	eventFileWriteAggregate
)

const (
	auditSyscallExecve = iota + 1
	auditSyscallExecveat
	auditSyscallOpenat
	auditSyscallOpenat2
	auditSyscallClose
	auditSyscallUnlink
	auditSyscallUnlinkat
	auditSyscallRmdir
	auditSyscallKill
	auditSyscallTkill
	auditSyscallTgkill
	auditSyscallPidfdSendSignal
)

const (
	signalTargetProcess = iota + 1
	signalTargetThread
	signalTargetThreadGroup
	signalTargetCurrentGroup
	signalTargetProcessGroup
	signalTargetAll
	signalTargetPIDFD
)

const (
	addressFamilyIPv4 = 2
	addressFamilyIPv6 = 10
)

// wireEventHeader is the common prefix used to select the variable-size payload.
type wireEventHeader struct {
	TimestampNs uint64
	EventType   uint32
	PID         uint32
	TID         uint32
	UID         uint32
	GID         uint32
	Comm        [16]int8
	Padding     uint32
}

type wireProcessEvent struct {
	Header      wireEventHeader
	DurationNs  uint64
	PPID        uint32
	ExitCode    uint32
	Signal      uint32
	HasExitCode uint8
	CoreDumped  uint8
	Reserved    [2]uint8
	Executable  [256]int8
}

type wireExecEvent struct {
	Header        wireEventHeader
	PPID          uint32
	Argc          uint16
	ArgvTruncated uint8
	Reserved      uint8
	Executable    [256]int8
	Argv          [4096]int8
}

type wireNetworkEvent struct {
	Header     wireEventHeader
	Family     uint16
	LocalPort  uint16
	RemotePort uint16
	Reserved   uint16
	LocalAddr  [16]uint8
	RemoteAddr [16]uint8
}

type wireFileEvent struct {
	Header         wireEventHeader
	RequestedBytes uint64
	Bytes          uint64
	Device         uint64
	Inode          uint64
	Flags          uint64
	Mode           uint64
	Resolve        uint64
	Dirfd          int64
	Result         int64
	FD             uint32
	SyscallKind    uint32
	ErrorNumber    int32
	PathOffset     uint32
	Success        uint8
	PathResolved   uint8
	Reserved       [6]uint8
	RequestedPath  [256]int8
	Path           [512]int8
}

// wireFileAggregateEvent transports one complete kernel window instead of individual I/O operations.
type wireFileAggregateEvent struct {
	Header                           wireEventHeader
	WindowStartNs, WindowEndNs       uint64
	Device, Inode, Operations, Bytes uint64
	PathOffset                       uint32
	PathResolved                     uint8
	Reserved                         [3]uint8
	Path                             [512]int8
}

type wireSignalEvent struct {
	Header      wireEventHeader
	Target      int64
	Result      int64
	ErrorNumber int32
	SyscallKind uint32
	TargetTGID  int32
	TargetTID   int32
	Signal      uint32
	TargetKind  uint32
	Success     uint8
	Reserved    [7]uint8
}

type wireSSHControlEvent struct {
	Header     wireEventHeader
	SubjectPID uint32
	ParentPID  uint32
}

type sshControlRecord struct {
	eventType  uint32
	subjectPID uint32
	parentPID  uint32
}

// processRecord is the stable JSON schema for fork events.
type processRecord struct {
	ReceiveTime time.Time `json:"receivetime"`
	EventType   string    `json:"event_type"`
	PID         uint32    `json:"pid"`
	TID         uint32    `json:"tid"`
	PPID        uint32    `json:"ppid"`
	UID         uint32    `json:"uid"`
	GID         uint32    `json:"gid"`
	Comm        string    `json:"comm"`
	Executable  string    `json:"executable"`
}

// processExecRecord adds the bounded argv captured before a successful exec.
type processExecRecord struct {
	processRecord
	Argv          []string `json:"argv"`
	ArgvTruncated bool     `json:"argv_truncated"`
}

// processExitRecord is the stable JSON schema for final process status.
type processExitRecord struct {
	processRecord
	ExitCode   *uint32 `json:"exit_code"`
	Signal     uint32  `json:"signal"`
	CoreDumped bool    `json:"core_dumped"`
	DurationNS uint64  `json:"duration_ns"`
}

type networkRecord struct {
	ReceiveTime time.Time `json:"receivetime"`
	EventType   string    `json:"event_type"`
	PID         uint32    `json:"pid"`
	TID         uint32    `json:"tid"`
	UID         uint32    `json:"uid"`
	GID         uint32    `json:"gid"`
	Comm        string    `json:"comm"`
	Direction   string    `json:"direction"`
	Protocol    string    `json:"protocol"`
	Family      string    `json:"family"`
	LocalIP     string    `json:"local_ip"`
	LocalPort   uint16    `json:"local_port"`
	RemoteIP    string    `json:"remote_ip"`
	RemotePort  uint16    `json:"remote_port"`
}

type fileOpenRecord struct {
	ReceiveTime   time.Time `json:"receivetime"`
	EventType     string    `json:"event_type"`
	PID           uint32    `json:"pid"`
	TID           uint32    `json:"tid"`
	UID           uint32    `json:"uid"`
	GID           uint32    `json:"gid"`
	Comm          string    `json:"comm"`
	Syscall       string    `json:"syscall"`
	Dirfd         int64     `json:"dirfd"`
	RequestedPath string    `json:"requested_path"`
	Path          string    `json:"path"`
	PathResolved  bool      `json:"path_resolved"`
	Device        uint64    `json:"device"`
	Inode         uint64    `json:"inode"`
	Flags         uint64    `json:"flags"`
	Mode          uint64    `json:"mode"`
	Resolve       uint64    `json:"resolve"`
	FD            int64     `json:"fd"`
	Success       bool      `json:"success"`
	Errno         int32     `json:"errno"`
}

type fileIORecord struct {
	ReceiveTime    time.Time `json:"receivetime"`
	EventType      string    `json:"event_type"`
	PID            uint32    `json:"pid"`
	TID            uint32    `json:"tid"`
	UID            uint32    `json:"uid"`
	GID            uint32    `json:"gid"`
	Comm           string    `json:"comm"`
	Path           string    `json:"path"`
	PathResolved   bool      `json:"path_resolved"`
	Device         uint64    `json:"device"`
	Inode          uint64    `json:"inode"`
	RequestedBytes uint64    `json:"requested_bytes"`
	Bytes          uint64    `json:"bytes"`
}

type fileCloseRecord struct {
	ReceiveTime  time.Time `json:"receivetime"`
	EventType    string    `json:"event_type"`
	PID          uint32    `json:"pid"`
	TID          uint32    `json:"tid"`
	UID          uint32    `json:"uid"`
	GID          uint32    `json:"gid"`
	Comm         string    `json:"comm"`
	FD           uint32    `json:"fd"`
	Path         string    `json:"path"`
	PathResolved bool      `json:"path_resolved"`
	Device       uint64    `json:"device"`
	Inode        uint64    `json:"inode"`
	Success      bool      `json:"success"`
	Errno        int32     `json:"errno"`
}

type unlinkRecord struct {
	ReceiveTime   time.Time `json:"receivetime"`
	EventType     string    `json:"event_type"`
	PID           uint32    `json:"pid"`
	TID           uint32    `json:"tid"`
	UID           uint32    `json:"uid"`
	GID           uint32    `json:"gid"`
	Comm          string    `json:"comm"`
	Syscall       string    `json:"syscall"`
	Dirfd         int64     `json:"dirfd"`
	RequestedPath string    `json:"requested_path"`
	Flags         uint64    `json:"flags"`
	Success       bool      `json:"success"`
	Errno         int32     `json:"errno"`
}

type signalRecord struct {
	ReceiveTime        time.Time `json:"receivetime"`
	EventType          string    `json:"event_type"`
	PID                uint32    `json:"pid"`
	TID                uint32    `json:"tid"`
	UID                uint32    `json:"uid"`
	GID                uint32    `json:"gid"`
	Comm               string    `json:"comm"`
	Syscall            string    `json:"syscall"`
	Signal             uint32    `json:"signal"`
	TargetKind         string    `json:"target_kind"`
	TargetPID          *int64    `json:"target_pid,omitempty"`
	TargetTID          *int32    `json:"target_tid,omitempty"`
	TargetTGID         *int32    `json:"target_tgid,omitempty"`
	TargetProcessGroup *int64    `json:"target_process_group,omitempty"`
	TargetPIDFD        *int64    `json:"target_pidfd,omitempty"`
	Success            bool      `json:"success"`
	Errno              int32     `json:"errno"`
}

// decodeAuditEvent converts one variable-size native-endian RingBuffer record.
func decodeAuditEvent(raw []byte, receiveTime time.Time) (any, error) {
	var header wireEventHeader
	headerSize := binary.Size(header)
	if len(raw) < headerSize {
		return nil, fmt.Errorf("decode event header: audit event size = %d, minimum %d", len(raw), headerSize)
	}
	if err := binary.Read(bytes.NewReader(raw[:headerSize]), binary.NativeEndian, &header); err != nil {
		return nil, fmt.Errorf("decode event header: %w", err)
	}
	switch header.EventType {
	case eventProcessFork, eventProcessExit:
		return decodeProcessEvent(raw, receiveTime)
	case eventProcessExec:
		return decodeExecEvent(raw, receiveTime)
	case eventInetCSKAccept:
		return decodeNetworkEvent(raw, receiveTime)
	case eventFileOpen, eventFileRead, eventFileWrite, eventFileClose, eventFileUnlink, eventDirectoryRemove:
		return decodeFileEvent(raw, receiveTime)
	case eventFileReadAggregate, eventFileWriteAggregate:
		return decodeFileAggregateEvent(raw, receiveTime)
	case eventSignalSend:
		return decodeSignalEvent(raw, receiveTime)
	case eventSSHSessionRefresh, eventSSHSessionExit:
		return decodeSSHControlEvent(raw)
	case eventSSHCommand, eventSSHExec:
		return decodeSSHCommandEvent(raw, receiveTime)
	default:
		return nil, fmt.Errorf("unknown audit event type %d", header.EventType)
	}
}

// decodeSSHControlEvent decodes internal refresh and cleanup notifications.
func decodeSSHControlEvent(raw []byte) (sshControlRecord, error) {
	event, err := decodeWire[wireSSHControlEvent](raw)
	if err != nil {
		return sshControlRecord{}, err
	}
	return sshControlRecord{event.Header.EventType, event.SubjectPID, event.ParentPID}, nil
}

// decodeProcessEvent decodes fork and exit payloads.
func decodeProcessEvent(raw []byte, receiveTime time.Time) (any, error) {
	event, err := decodeWire[wireProcessEvent](raw)
	if err != nil {
		return nil, err
	}
	base := processRecord{receiveTime.UTC(), eventName(event.Header.EventType), event.Header.PID,
		event.Header.TID, event.PPID, event.Header.UID, event.Header.GID,
		int8ArrayString(event.Header.Comm[:]), int8ArrayString(event.Executable[:])}
	if event.Header.EventType == eventProcessFork {
		return base, nil
	}
	var exitCode *uint32
	if event.HasExitCode != 0 {
		value := event.ExitCode
		exitCode = &value
	}
	return processExitRecord{base, exitCode, event.Signal, event.CoreDumped != 0, event.DurationNs}, nil
}

// decodeExecEvent reconstructs the NUL-delimited bounded argv array.
func decodeExecEvent(raw []byte, receiveTime time.Time) (any, error) {
	event, err := decodeWire[wireExecEvent](raw)
	if err != nil {
		return nil, err
	}
	base := processRecord{receiveTime.UTC(), "process_exec", event.Header.PID, event.Header.TID,
		event.PPID, event.Header.UID, event.Header.GID, int8ArrayString(event.Header.Comm[:]),
		int8ArrayString(event.Executable[:])}
	return processExecRecord{base, decodeArgv(event.Argv[:], int(event.Argc)), event.ArgvTruncated != 0}, nil
}

// decodeNetworkEvent renders fixed-size IPv4 or IPv6 addresses.
func decodeNetworkEvent(raw []byte, receiveTime time.Time) (any, error) {
	event, err := decodeWire[wireNetworkEvent](raw)
	if err != nil {
		return nil, err
	}
	family, localIP, remoteIP, err := decodeAddresses(event.Family, event.LocalAddr, event.RemoteAddr)
	if err != nil {
		return nil, err
	}
	return networkRecord{receiveTime.UTC(), "inet_csk_accept", event.Header.PID, event.Header.TID,
		event.Header.UID, event.Header.GID, int8ArrayString(event.Header.Comm[:]), "inbound", "tcp",
		family, localIP, event.LocalPort, remoteIP, event.RemotePort}, nil
}

// decodeFileAggregateEvent preserves the public aggregate JSON fields and fixed UTC window semantics.
func decodeFileAggregateEvent(raw []byte, receiveTime time.Time) (any, error) {
	event, err := decodeWire[wireFileAggregateEvent](raw)
	if err != nil {
		return nil, err
	}
	if event.WindowEndNs <= event.WindowStartNs || event.WindowEndNs > uint64(1<<63-1) || event.Operations == 0 {
		return nil, fmt.Errorf("invalid file aggregate window/counters")
	}
	interval := time.Duration(event.WindowEndNs - event.WindowStartNs)
	switch interval {
	case time.Second, 5 * time.Second, 10 * time.Second, 30 * time.Second, 60 * time.Second:
	default:
		return nil, fmt.Errorf("invalid file aggregate interval %s", interval)
	}
	kind := "file_read"
	if event.Header.EventType == eventFileWriteAggregate {
		kind = "file_write"
	}
	return aggregateFileRecord{ReceiveTime: time.Unix(0, int64(event.WindowEndNs)).UTC(), EventType: kind,
		Aggregation: aggregateIntervalText(interval), WindowStart: time.Unix(0, int64(event.WindowStartNs)).UTC(),
		WindowEnd: time.Unix(0, int64(event.WindowEndNs)).UTC(), PID: event.Header.PID, UID: event.Header.UID, GID: event.Header.GID,
		Comm: int8ArrayString(event.Header.Comm[:]), Path: int8ArrayStringOffset(event.Path[:], event.PathOffset), PathResolved: event.PathResolved != 0,
		Device: event.Device, Inode: event.Inode, Operations: event.Operations, Bytes: event.Bytes}, nil
}

// decodeFileEvent selects the stable JSON shape for one file operation.
func decodeFileEvent(raw []byte, receiveTime time.Time) (any, error) {
	event, err := decodeWire[wireFileEvent](raw)
	if err != nil {
		return nil, err
	}
	received := receiveTime.UTC()
	comm := int8ArrayString(event.Header.Comm[:])
	path := int8ArrayStringOffset(event.Path[:], event.PathOffset)
	requested := int8ArrayString(event.RequestedPath[:])
	success := event.Success != 0
	switch event.Header.EventType {
	case eventFileOpen:
		fd := int64(event.FD)
		if !success {
			fd = -1
		}
		return fileOpenRecord{received, "file_open", event.Header.PID, event.Header.TID,
			event.Header.UID, event.Header.GID, comm, syscallName(event.SyscallKind), event.Dirfd,
			requested, path, event.PathResolved != 0, event.Device, event.Inode, event.Flags,
			event.Mode, event.Resolve, fd, success, event.ErrorNumber}, nil
	case eventFileRead, eventFileWrite:
		return fileIORecord{received, eventName(event.Header.EventType), event.Header.PID,
			event.Header.TID, event.Header.UID, event.Header.GID, comm, path,
			event.PathResolved != 0, event.Device, event.Inode, event.RequestedBytes, event.Bytes}, nil
	case eventFileClose:
		return fileCloseRecord{received, "file_close", event.Header.PID, event.Header.TID,
			event.Header.UID, event.Header.GID, comm, event.FD, path, event.PathResolved != 0,
			event.Device, event.Inode, success, event.ErrorNumber}, nil
	default:
		return unlinkRecord{received, eventName(event.Header.EventType), event.Header.PID,
			event.Header.TID, event.Header.UID, event.Header.GID, comm, syscallName(event.SyscallKind),
			event.Dirfd, requested, event.Flags, success, event.ErrorNumber}, nil
	}
}

// decodeSignalEvent adds only target fields meaningful to the syscall semantics.
func decodeSignalEvent(raw []byte, receiveTime time.Time) (any, error) {
	event, err := decodeWire[wireSignalEvent](raw)
	if err != nil {
		return nil, err
	}
	record := signalRecord{ReceiveTime: receiveTime.UTC(), EventType: "signal_send",
		PID: event.Header.PID, TID: event.Header.TID, UID: event.Header.UID, GID: event.Header.GID,
		Comm: int8ArrayString(event.Header.Comm[:]), Syscall: syscallName(event.SyscallKind),
		Signal: event.Signal, TargetKind: signalTargetName(event.TargetKind),
		Success: event.Success != 0, Errno: event.ErrorNumber}
	switch event.TargetKind {
	case signalTargetProcess:
		record.TargetPID = &event.Target
	case signalTargetThread:
		record.TargetTID = &event.TargetTID
	case signalTargetThreadGroup:
		record.TargetTGID = &event.TargetTGID
		record.TargetTID = &event.TargetTID
	case signalTargetProcessGroup:
		group := -event.Target
		record.TargetProcessGroup = &group
	case signalTargetPIDFD:
		record.TargetPIDFD = &event.Target
	}
	return record, nil
}

// decodeWire validates the exact payload size before native-endian decoding.
func decodeWire[T any](raw []byte) (T, error) {
	var event T
	if len(raw) != binary.Size(event) {
		return event, fmt.Errorf("audit event size = %d, want %d", len(raw), binary.Size(event))
	}
	if err := binary.Read(bytes.NewReader(raw), binary.NativeEndian, &event); err != nil {
		return event, fmt.Errorf("decode audit event: %w", err)
	}
	return event, nil
}

// decodeArgv splits exactly argc NUL-terminated strings from the bounded byte blob.
func decodeArgv(value []int8, argc int) []string {
	result := make([]string, 0, argc)
	offset := 0
	for len(result) < argc && offset < len(value) {
		end := offset
		for end < len(value) && value[end] != 0 {
			end++
		}
		result = append(result, int8ArrayString(value[offset:end]))
		offset = end + 1
	}
	return result
}

func eventName(eventType uint32) string {
	return map[uint32]string{eventProcessFork: "process_fork", eventProcessExec: "process_exec",
		eventProcessExit: "process_exit", eventInetCSKAccept: "inet_csk_accept",
		eventFileOpen: "file_open", eventFileRead: "file_read", eventFileWrite: "file_write",
		eventFileClose: "file_close", eventFileUnlink: "file_unlink",
		eventDirectoryRemove: "directory_remove", eventSignalSend: "signal_send",
		eventSSHCommand: "ssh_command", eventSSHExec: "ssh_exec_confirmed"}[eventType]
}

func syscallName(kind uint32) string {
	return map[uint32]string{auditSyscallExecve: "execve", auditSyscallExecveat: "execveat",
		auditSyscallOpenat: "openat", auditSyscallOpenat2: "openat2", auditSyscallClose: "close",
		auditSyscallUnlink: "unlink", auditSyscallUnlinkat: "unlinkat", auditSyscallRmdir: "rmdir",
		auditSyscallKill: "kill", auditSyscallTkill: "tkill", auditSyscallTgkill: "tgkill",
		auditSyscallPidfdSendSignal: "pidfd_send_signal"}[kind]
}

func signalTargetName(kind uint32) string {
	return map[uint32]string{signalTargetProcess: "process", signalTargetThread: "thread",
		signalTargetThreadGroup: "thread_group", signalTargetCurrentGroup: "current_process_group",
		signalTargetProcessGroup: "process_group", signalTargetAll: "all_permitted",
		signalTargetPIDFD: "pidfd"}[kind]
}

func decodeAddresses(family uint16, local [16]uint8, remote [16]uint8) (string, string, string, error) {
	switch family {
	case addressFamilyIPv4:
		return "ipv4", net.IP(local[:4]).String(), net.IP(remote[:4]).String(), nil
	case addressFamilyIPv6:
		return "ipv6", net.IP(local[:]).String(), net.IP(remote[:]).String(), nil
	default:
		return "", "", "", fmt.Errorf("unsupported address family %d", family)
	}
}

func int8ArrayStringOffset(value []int8, offset uint32) string {
	if offset >= uint32(len(value)) {
		return ""
	}
	return int8ArrayString(value[offset:])
}

func int8ArrayString(value []int8) string {
	bytesValue := make([]byte, len(value))
	for index, item := range value {
		if item == 0 {
			return string(bytesValue[:index])
		}
		bytesValue[index] = byte(item)
	}
	return string(bytesValue)
}
