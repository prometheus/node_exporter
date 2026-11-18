//go:build linux && (amd64 || arm64)

package securityaudit

import (
	"bufio"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/cilium/ebpf"
)

type sshSocketKey struct{ netns, inode uint64 }
type sshSocketInfo struct {
	inode uint64
	fd    int32
	ip    string
	port  uint32
}
type sshSocketOwner struct {
	snapshot processSnapshot
	socket   sshSocketInfo
	netns    uint64
}

// sshSessionTracker seeds already-running sessions and repairs metadata without overwriting live probes.
type sshSessionTracker struct {
	procRoot string
	sessions *ebpf.Map
	roots    []uint32
	metadata map[uint32]wireSSHSession
}

// newSSHSessionTracker keeps all reconciliation on the collector's event-loop goroutine.
func newSSHSessionTracker(sessions *ebpf.Map, procRoot string, roots []uint32) *sshSessionTracker {
	return &sshSessionTracker{procRoot: procRoot, sessions: sessions, roots: append([]uint32(nil), roots...),
		metadata: make(map[uint32]wireSSHSession)}
}

// isSSHProcessName accepts OpenSSH's traditional and split-process executable names.
func isSSHProcessName(name string) bool {
	return name == "sshd" || name == "sshd-session" || name == "sshd-auth"
}

// reconcile derives connection identity from socket inodes and process generations, including no-PTY sessions.
func (t *sshSessionTracker) reconcile() error {
	snapshots, err := scanProcessTree(t.procRoot)
	if err != nil {
		return err
	}
	selected, err := selectProcessScope(snapshots, t.roots)
	if err != nil {
		return err
	}
	owners := make(map[sshSocketKey]sshSocketOwner)
	tables := make(map[uint64]map[uint64]sshSocketInfo)
	// Prefer the oldest server process holding the same transport over its disposable channel child.
	for pid, snapshot := range snapshots {
		if !isSSHProcessName(snapshot.comm) && !isSSHProcessName(sshShellName(snapshot.executable)) {
			continue
		}
		namespace, nsErr := os.Readlink(filepath.Join(t.procRoot, strconv.Itoa(int(pid)), "ns/net"))
		if nsErr != nil {
			continue
		}
		netns, parseErr := parseSSHBracketID(namespace, "net:")
		if parseErr != nil {
			continue
		}
		table, ok := tables[netns]
		if !ok {
			table = readSSHTCPTable(t.procRoot, pid)
			tables[netns] = table
		}
		sockets := readSSHSocketDescriptors(t.procRoot, pid, table)
		var current bpfSshSession
		if t.sessions.Lookup(pid, &current) == nil && current.StartTicks == snapshot.startTicks && current.SocketInode != 0 {
			filtered := sockets[:0]
			for _, socket := range sockets {
				if socket.inode == current.SocketInode && (current.Netns == 0 || current.Netns == netns) {
					filtered = append(filtered, socket)
				}
			}
			sockets = filtered
		}
		// Forwarding may add several sockets: do not guess which one carries SSH.
		if len(sockets) != 1 {
			continue
		}
		socket := sockets[0]
		key := sshSocketKey{netns, socket.inode}
		previous, exists := owners[key]
		if !exists || snapshot.startTicks < previous.snapshot.startTicks ||
			(snapshot.startTicks == previous.snapshot.startTicks && pid < previous.snapshot.pid) {
			owners[key] = sshSocketOwner{snapshot, socket, netns}
		}
	}
	ownerMetadata := make(map[uint32]wireSSHSession)
	for key, owner := range owners {
		metadata := wireSSHSession{StartTicks: owner.snapshot.startTicks,
			SocketInode: key.inode, Netns: key.netns, SSHDPID: owner.snapshot.pid, SocketFD: owner.socket.fd, RemotePort: owner.socket.port}
		copySSHString(metadata.RemoteIP[:], owner.socket.ip)
		ownerMetadata[owner.snapshot.pid] = metadata
	}
	discovered := make(map[uint32]wireSSHSession)
	for _, snapshot := range selected {
		if snapshot.startTicks == 0 {
			continue
		}
		current := snapshot
		sessionRoot := processSnapshot{}
		seen := make(map[uint32]bool)
		for current.pid != 0 && !seen[current.pid] {
			seen[current.pid] = true
			if base, ok := ownerMetadata[current.pid]; ok {
				base.StartTicks = snapshot.startTicks
				if sessionRoot.pid != 0 {
					base.SessionPID = sessionRoot.pid
					base.SessionStartTicks = sessionRoot.startTicks
					// Audit loginuid survives sudo; current process UID is not the original SSH account.
					if uid, name, known := readSSHLoginIdentity(t.procRoot, sessionRoot.pid); known {
						base.LoginUID = uid
						copySSHString(base.Username[:], name)
						base.HaveUser = 1
					}
				}
				discovered[snapshot.pid] = base
				break
			}
			if !isSSHProcessName(current.comm) && !isSSHProcessName(sshShellName(current.executable)) {
				sessionRoot = current
			}
			parent, ok := snapshots[current.ppid]
			if !ok {
				break
			}
			current = parent
		}
	}
	for pid, metadata := range discovered {
		var existing bpfSshSession
		if err := t.sessions.Lookup(pid, &existing); err == nil && existing.StartTicks == metadata.StartTicks {
			// Probe snapshots are authoritative; seed only previously unseen process generations.
			live := sshSessionFromBPF(existing)
			// A conflicting live socket makes this procfs attribution unsafe.
			if (live.Netns != 0 && live.Netns != metadata.Netns) ||
				(live.SocketInode != 0 && live.SocketInode != metadata.SocketInode) {
				delete(discovered, pid)
				continue
			}
			if live.HaveUser != 0 {
				metadata.LoginUID = live.LoginUID
				metadata.HaveUser = live.HaveUser
				metadata.Username = live.Username
			}
			if live.SessionPID != 0 {
				metadata.SessionPID = live.SessionPID
				metadata.SessionStartTicks = live.SessionStartTicks
			}
		} else if err := t.sessions.Put(pid, sshSessionToBPF(metadata)); err != nil {
			return fmt.Errorf("seed SSH PID %d: %w", pid, err)
		}
		discovered[pid] = metadata
	}
	for pid, old := range t.metadata {
		snapshot, alive := snapshots[pid]
		if alive && snapshot.startTicks == old.StartTicks {
			continue
		}
		var existing bpfSshSession
		// Never delete a newer context installed after a PID was reused.
		if t.sessions.Lookup(pid, &existing) == nil && existing.StartTicks == old.StartTicks {
			_ = t.sessions.Delete(pid)
		}
	}
	t.metadata = discovered
	return nil
}

// enrich fills missing metadata only from the same process generation and a compatible socket.
func (t *sshSessionTracker) enrich(pid uint32, session *wireSSHSession) {
	candidate, ok := t.metadata[pid]
	if !ok || session.StartTicks == 0 || candidate.StartTicks != session.StartTicks ||
		candidate.Netns == 0 || candidate.SocketInode == 0 ||
		(session.Netns != 0 && session.Netns != candidate.Netns) ||
		(session.SocketInode != 0 && session.SocketInode != candidate.SocketInode) {
		return
	}

	// The FD and its owner form a pair; use the procfs pair if the probe did not capture one.
	session.Netns, session.SocketInode = candidate.Netns, candidate.SocketInode
	if session.SSHDPID == 0 || session.SocketFD < 0 {
		session.SSHDPID, session.SocketFD = candidate.SSHDPID, candidate.SocketFD
	}
	if int8ArrayString(session.RemoteIP[:]) == "" {
		session.RemoteIP = candidate.RemoteIP
	}
	if session.RemotePort == 0 {
		session.RemotePort = candidate.RemotePort
	}

	// Never inherit an account from a different channel or a reused session PID.
	if session.SessionPID == 0 && session.SessionStartTicks == 0 {
		session.SessionPID, session.SessionStartTicks = candidate.SessionPID, candidate.SessionStartTicks
	}
	if session.HaveUser == 0 && candidate.HaveUser != 0 &&
		session.SessionPID != 0 && session.SessionStartTicks != 0 &&
		session.SessionPID == candidate.SessionPID && session.SessionStartTicks == candidate.SessionStartTicks {
		session.Username, session.LoginUID, session.HaveUser = candidate.Username, candidate.LoginUID, candidate.HaveUser
	}
}

// remove drops only userspace metadata: the exit probe already removed its kernel generation.
func (t *sshSessionTracker) remove(pid uint32) { delete(t.metadata, pid) }

// parseSSHBracketID decodes procfs's socket:[inode] and net:[inode] links.
func parseSSHBracketID(value, prefix string) (uint64, error) {
	if !strings.HasPrefix(value, prefix+"[") || !strings.HasSuffix(value, "]") {
		return 0, fmt.Errorf("unexpected proc link")
	}
	return strconv.ParseUint(value[len(prefix)+1:len(value)-1], 10, 64)
}

// readSSHSocketDescriptors pairs descriptors with established TCP endpoints in the same namespace.
func readSSHSocketDescriptors(procRoot string, pid uint32, table map[uint64]sshSocketInfo) []sshSocketInfo {
	root := filepath.Join(procRoot, strconv.Itoa(int(pid)), "fd")
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	result := make(map[uint64]sshSocketInfo)
	for _, entry := range entries {
		target, err := os.Readlink(filepath.Join(root, entry.Name()))
		if err != nil {
			continue
		}
		inode, err := parseSSHBracketID(target, "socket:")
		if err != nil {
			continue
		}
		socket, ok := table[inode]
		if !ok {
			continue
		}
		fd, err := strconv.ParseInt(entry.Name(), 10, 32)
		if err != nil || fd < 0 {
			continue
		}
		previous, exists := result[inode]
		if !exists || int32(fd) < previous.fd {
			socket.fd = int32(fd)
			result[inode] = socket
		}
	}
	values := make([]sshSocketInfo, 0, len(result))
	for _, socket := range result {
		values = append(values, socket)
	}
	sort.Slice(values, func(i, j int) bool { return values[i].fd < values[j].fd })
	return values
}

// readSSHTCPTable reads both address families without assuming the SSH listener uses port 22.
func readSSHTCPTable(procRoot string, pid uint32) map[uint64]sshSocketInfo {
	result := make(map[uint64]sshSocketInfo)
	for _, name := range []string{"tcp", "tcp6"} {
		file, err := os.Open(filepath.Join(procRoot, strconv.Itoa(int(pid)), "net", name))
		if err != nil {
			continue
		}
		scanner := bufio.NewScanner(file)
		for scanner.Scan() {
			fields := strings.Fields(scanner.Text())
			if len(fields) < 10 || fields[3] != "01" {
				continue
			}
			inode, err := strconv.ParseUint(fields[9], 10, 64)
			if err != nil {
				continue
			}
			ip, port, err := parseSSHTCPEndpoint(fields[2])
			if err != nil {
				continue
			}
			result[inode] = sshSocketInfo{inode: inode, fd: -1, ip: ip, port: port}
		}
		_ = file.Close()
	}
	return result
}

// parseSSHTCPEndpoint reverses procfs's little-endian 32-bit address words for IPv4 and IPv6.
func parseSSHTCPEndpoint(value string) (string, uint32, error) {
	fields := strings.Split(value, ":")
	if len(fields) != 2 {
		return "", 0, fmt.Errorf("invalid TCP endpoint")
	}
	address, err := hex.DecodeString(fields[0])
	if err != nil || (len(address) != 4 && len(address) != 16) {
		return "", 0, fmt.Errorf("invalid TCP address")
	}
	for i := 0; i < len(address); i += 4 {
		address[i], address[i+1], address[i+2], address[i+3] = address[i+3], address[i+2], address[i+1], address[i]
	}
	port, err := strconv.ParseUint(fields[1], 16, 16)
	if err != nil {
		return "", 0, err
	}
	return net.IP(address).String(), uint32(port), nil
}

// sshSessionFromBPF bridges bpf2go's generated field names without unsafe memory casts.
func sshSessionFromBPF(v bpfSshSession) wireSSHSession {
	return wireSSHSession{StartTicks: v.StartTicks, SessionStartTicks: v.SessionStartTicks,
		SocketInode: v.SocketInode, Netns: v.Netns, SSHDPID: v.SshdPid, SocketFD: v.SocketFd, SessionPID: v.SessionPid,
		LoginUID: v.LoginUid, RemotePort: v.RemotePort, HaveUser: v.HaveUser, Username: v.Username, RemoteIP: v.RemoteIp}
}

// sshSessionToBPF preserves the exact generated ABI when seeding a process snapshot.
func sshSessionToBPF(v wireSSHSession) bpfSshSession {
	return bpfSshSession{StartTicks: v.StartTicks, SessionStartTicks: v.SessionStartTicks,
		SocketInode: v.SocketInode, Netns: v.Netns, SshdPid: v.SSHDPID, SocketFd: v.SocketFD, SessionPid: v.SessionPID,
		LoginUid: v.LoginUID, RemotePort: v.RemotePort, HaveUser: v.HaveUser, Username: v.Username, RemoteIp: v.RemoteIP}
}
