//go:build linux && (amd64 || arm64)

package securityaudit

import (
	"bytes"
	"debug/elf"
	"encoding/hex"
	"errors"
	"log"
	"slices"
	"strings"

	"github.com/cilium/ebpf"
	"github.com/cilium/ebpf/btf"
	"github.com/cilium/ebpf/link"
	"github.com/cilium/ebpf/rlimit"
	"golang.org/x/sys/unix"
	"os"
	"path/filepath"
	"testing"
)

// TestSSHConfiguredProbeAttachment attaches a real probe using an address when its expected symbol is absent.
func TestSSHConfiguredProbeAttachment(t *testing.T) {
	if os.Getenv("SECURITY_AUDIT_TEST_BPF") != "1" {
		t.Skip("set SECURITY_AUDIT_TEST_BPF=1 in an isolated privileged Linux environment")
	}
	if err := rlimit.RemoveMemlock(); err != nil {
		t.Fatal(err)
	}
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	file, err := elf.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	buildID := hex.EncodeToString(sshELFBuildID(file))
	if buildID == "" {
		t.Skip("build Linux test executable with -ldflags='-B gobuildid'")
	}
	symbols, err := file.Symbols()
	if err != nil {
		t.Fatal(err)
	}
	var address uint64
	for _, symbol := range symbols {
		if symbol.Name == "github.com/chaolihf/node_exporter/collector/security_audit.TestSSHConfiguredProbeAttachment" {
			address = symbol.Value
		}
	}
	if address == 0 {
		t.Fatal("fixture function missing")
	}
	arch := "amd64"
	if file.Machine == elf.EM_AARCH64 {
		arch = "arm64"
	}
	profile := &sshProfile{
		key: sshProfileKey{"sshd", arch, buildID}, parserABI: "openssh_lp64_v1",
		offsets: map[string]uint64{"doChild": address},
	}
	loaded, err := loadSelectedBPFObjects(moduleSSH, false, compatibilityProfile{}, ebpf.CollectionOptions{}, sshBtrfsLayout{}, 16<<20)
	if err != nil {
		t.Fatalf("SSH verifier: %+v", err)
	}
	defer loaded.Close()
	manager := newSSHProbeManager(loaded, "/proc", log.New(&bytes.Buffer{}, "", 0))
	defer manager.Close()
	manager.profiles = sshProfiles{profile.key: profile}
	var stat unix.Stat_t
	if err := unix.Stat(path, &stat); err != nil {
		t.Fatal(err)
	}
	identity := sshProbeIdentity{uint64(stat.Dev), stat.Ino, "sshd_command"}
	target := sshProbeTarget{path, "sshd_command"}
	if err := manager.attach(identity, target); err != nil {
		t.Fatalf("configured address attachment: %v", err)
	}
	if len(manager.attached[identity]) != 1 {
		t.Fatal("command probe was not attached")
	}
	manager.Close()
	// Without the configuration, resolving the absent do_child symbol must fail.
	manager.profiles = nil
	if err := manager.attach(identity, target); err == nil {
		t.Fatal("unexpected symbol-only attachment without a do_child symbol")
	}
}

// TestSSHSocketDescriptors discovers TCP transports without requiring PTYs or a specific SSH port.
func TestSSHSocketDescriptors(t *testing.T) {
	root := t.TempDir()
	fds := filepath.Join(root, "42", "fd")
	if err := os.MkdirAll(fds, 0755); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"4": "socket:[123]", "8": "socket:[123]", "5": "/dev/ptmx", "9": "socket:[999]"} {
		if err := os.Symlink(target, filepath.Join(fds, name)); err != nil {
			t.Fatal(err)
		}
	}
	got := readSSHSocketDescriptors(root, 42, map[uint64]sshSocketInfo{123: {inode: 123, ip: "10.0.0.2", port: 50000}})
	if len(got) != 1 || got[0].fd != 4 || got[0].inode != 123 {
		t.Fatal(got)
	}
}

// TestSSHProcTCPAddress checks procfs byte order for both supported address families.
func TestSSHProcTCPAddress(t *testing.T) {
	for _, c := range []struct {
		raw, ip string
		port    uint32
	}{{"0100007F:C350", "127.0.0.1", 50000}, {"00000000000000000000000001000000:0016", "::1", 22}} {
		ip, port, err := parseSSHTCPEndpoint(c.raw)
		if err != nil || ip != c.ip || port != c.port {
			t.Fatalf("%s=%s:%d err=%v", c.raw, ip, port, err)
		}
	}
}

// TestFindTraceFS checks missing mounts are skipped and a valid tracefs root is selected.
func TestFindTraceFS(t *testing.T) {
	root := t.TempDir()
	valid := filepath.Join(root, "trace")
	if err := os.MkdirAll(filepath.Join(valid, "events"), 0755); err != nil {
		t.Fatal(err)
	}
	if got, err := findTraceFS([]string{filepath.Join(root, "missing"), valid}); err != nil || got != valid {
		t.Fatalf("tracefs=%s err=%v", got, err)
	}
}

// TestSSHLoadPrograms exercises the real verifier only in an explicitly enabled isolated Linux environment.
func TestSSHLoadPrograms(t *testing.T) {
	if os.Getenv("SECURITY_AUDIT_TEST_BPF") != "1" {
		t.Skip("set SECURITY_AUDIT_TEST_BPF=1 in an isolated privileged Linux container")
	}
	if err := rlimit.RemoveMemlock(); err != nil {
		t.Fatal(err)
	}
	types, err := btf.LoadKernelSpec()
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name        string
		bounded     bool
		ringbufSize uint32
	}{{"automatic", false, 16 << 20}, {"bounded", true, 64 << 20}} {
		profile := compatibilityProfile{bashBoundedLoop: test.bounded}
		t.Run(test.name, func(t *testing.T) {
			loaded, err := loadSelectedBPFObjects(moduleSSH, false, profile, ebpf.CollectionOptions{Programs: ebpf.ProgramOptions{KernelTypes: types}}, sshBtrfsLayout{}, test.ringbufSize)
			if err != nil {
				t.Fatalf("SSH verifier: %+v", err)
			}
			defer loaded.Close()
			if got := loaded.objects.Events.MaxEntries(); got != test.ringbufSize {
				t.Fatalf("created RingBuffer size=%d, want %d", got, test.ringbufSize)
			}
			t.Logf("selected Bash return probe=%s", loaded.bashReturnProgram)
			if loaded.programs[loaded.bashReturnProgram] == nil {
				t.Fatalf("selected Bash return probe %s is missing", loaded.bashReturnProgram)
			}
		})
	}
}

// TestSSHResolveELFSymbols verifies conversion of a defined function to an executable file offset.
func TestSSHResolveELFSymbols(t *testing.T) {
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	symbol := "github.com/chaolihf/node_exporter/collector/security_audit.TestSSHResolveELFSymbols"
	offsets, err := sshSymbolOffsets(path, []string{symbol})
	if err != nil || offsets[symbol] == 0 {
		t.Fatalf("offsets=%v err=%v", offsets, err)
	}
	if _, err := sshSymbolOffsets(path, []string{"definitely_missing_ssh_symbol"}); err == nil {
		t.Fatal("missing symbol accepted")
	}
}

// TestSSHSessionEnrichmentUsesProcessGeneration rejects stale and incompatible procfs snapshots.
func TestSSHSessionEnrichmentUsesProcessGeneration(t *testing.T) {
	candidate := sshCommandFixture("pwd", 1).Session
	tracker := sshSessionTracker{metadata: map[uint32]wireSSHSession{20: candidate}}
	for _, tc := range []struct {
		name       string
		pid        uint32
		session    wireSSHSession
		wantSocket uint64
		wantUser   uint32
	}{
		{"same process", 20, wireSSHSession{StartTicks: 100, SocketFD: -1}, 50, 1},
		{"reused PID", 20, wireSSHSession{StartTicks: 101, SocketFD: -1}, 0, 0},
		{"different PID", 21, wireSSHSession{StartTicks: 100, SocketFD: -1}, 0, 0},
		{"different namespace", 20, wireSSHSession{StartTicks: 100, Netns: 11, SocketFD: -1}, 0, 0},
		{"different socket", 20, wireSSHSession{StartTicks: 100, SocketInode: 51, SocketFD: -1}, 51, 0},
		{"reused session PID", 20, wireSSHSession{StartTicks: 100, SessionPID: 20, SessionStartTicks: 99, SocketFD: -1}, 50, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tracker.enrich(tc.pid, &tc.session)
			if tc.session.SocketInode != tc.wantSocket || tc.session.HaveUser != tc.wantUser {
				t.Fatalf("enriched session = %+v", tc.session)
			}
			if tc.wantSocket == 50 && (tc.session.Netns != 10 || tc.session.SSHDPID != 10 || tc.session.SocketFD != 4 || tc.session.RemotePort != 52345) {
				t.Fatalf("missing socket metadata: %+v", tc.session)
			}
		})
	}
}

// TestSSHProcAndProbeShareConnectionKey compares the log identity from both attribution paths.
func TestSSHProcAndProbeShareConnectionKey(t *testing.T) {
	probe := sshCommandFixture("pwd", 1)
	tracker := sshSessionTracker{metadata: map[uint32]wireSSHSession{probe.Header.PID: probe.Session}}
	p := sshProcessorFixture()
	p.enrich = tracker.enrich
	direct := p.add(probe)[0]
	probe.Session = wireSSHSession{StartTicks: probe.Session.StartTicks, SocketFD: -1}
	probe.CommandID++
	probe.data = bashFixtureSnapshot("pwd")
	fallback := p.add(probe)[0]
	if direct.ConnectionKey == nil || fallback.ConnectionKey == nil ||
		*direct.ConnectionKey != *fallback.ConnectionKey || !fallback.MetadataComplete {
		t.Fatalf("probe = %+v, procfs = %+v", direct, fallback)
	}
}

// TestOpenSSHProbeGroupsRetryIndependently covers startup failure, refresh and per-group diagnostics.
func TestOpenSSHProbeGroupsRetryIndependently(t *testing.T) {
	for _, tc := range []struct{ name, role, failure, other string }{
		{"missing metadata symbol", "sshd_metadata", "symbol_missing=ssh_packet_get_connection_in", "sshd_command"},
		{"metadata attach error", "sshd_metadata", "hook=ssh_remote_ipaddr: permission denied", "sshd_command"},
		{"missing command symbol", "sshd_command", "symbol_missing=do_child", "sshd_metadata"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			m := newSSHProbeManager(nil, "", log.New(&logs, "", 0))
			defer m.Close()
			var calls []string
			fail := true
			m.attachLinks = func(id sshProbeIdentity, target sshProbeTarget) ([]link.Link, error) {
				if id.role != target.role {
					t.Fatalf("identity role %q differs from target %q", id.role, target.role)
				}
				calls = append(calls, target.role)
				if target.role == tc.role && fail {
					return nil, errors.New(tc.failure)
				}
				return nil, nil
			}
			target := sshProbeTarget{"/usr/libexec/openssh/sshd-session", "sshd"}
			id := sshProbeIdentity{device: 1, inode: 2, role: "sshd"}
			m.attachServerGroups(id, target)
			m.attachServerGroups(id, target)
			fail = false
			m.attachServerGroups(id, target)
			m.attachServerGroups(id, target)
			if want := []string{"sshd_command", "sshd_metadata", tc.role, tc.role}; !slices.Equal(calls, want) {
				t.Fatalf("attach attempts %v, want %v", calls, want)
			}
			for _, status := range []string{
				"role=" + tc.role + " path=\"/usr/libexec/openssh/sshd-session\" status=\"" + tc.failure + "\"",
				"role=" + tc.other + " path=\"/usr/libexec/openssh/sshd-session\" status=\"attached\"",
			} {
				if strings.Count(logs.String(), status) != 1 {
					t.Fatalf("expected one %q in %s", status, logs.String())
				}
			}
		})
	}
	command := sshUserHooks("sshd_command", "")
	if len(command) != 1 || command[0].symbol != "do_child" || command[0].program != "handle_ssh_child" || command[0].ret {
		t.Fatalf("unexpected command hooks: %v", command)
	}
	metadata := sshUserHooks("sshd_metadata", "")
	if len(metadata) != 4 || slices.ContainsFunc(metadata, func(h sshUserHook) bool { return h.symbol == "do_child" }) {
		t.Fatalf("unexpected metadata hooks: %v", metadata)
	}
}
