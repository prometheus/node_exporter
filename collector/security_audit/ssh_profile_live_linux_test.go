//go:build linux && (amd64 || arm64)

package securityaudit

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/cilium/ebpf"
	"github.com/cilium/ebpf/ringbuf"
	"github.com/cilium/ebpf/rlimit"
	"golang.org/x/sys/unix"
)

// TestSSHOfficialProfileLive validates real parser probes before a downloaded profile can be published.
// It uses two isolated synthetic SSH sessions so it does not require running or changing a host sshd.
func TestSSHOfficialProfileLive(t *testing.T) {
	candidate := os.Getenv("SSH_AUDIT_PROFILE_CANDIDATE")
	binary := os.Getenv("SSH_AUDIT_SHELL_BINARY")
	if os.Getenv("SECURITY_AUDIT_TEST_BPF") != "1" || candidate == "" || binary == "" {
		t.Skip("requires privileged isolated Linux, candidate and shell binary")
	}
	content, err := os.ReadFile(candidate)
	if err != nil {
		t.Fatal(err)
	}
	var report struct {
		Profiles []sshProfileConfig `json:"sshProfiles"`
	}
	if err := json.Unmarshal(content, &report); err != nil || len(report.Profiles) != 1 {
		t.Fatalf("candidate: %v", err)
	}
	config := report.Profiles[0]
	if config.Arch != runtime.GOARCH {
		t.Fatal("candidate architecture differs from test kernel")
	}
	profile, err := config.validate()
	if err != nil {
		t.Fatal(err)
	}
	if err := rlimit.RemoveMemlock(); err != nil {
		t.Fatal(err)
	}
	strategies := []bool{false}
	if config.ProgramType == "bash" {
		strategies = append(strategies, true)
	}
	for _, bounded := range strategies {
		t.Run(fmt.Sprintf("bounded_%t", bounded), func(t *testing.T) {
			loaded, err := loadSelectedBPFObjects(moduleSSH, false, compatibilityProfile{bashBoundedLoop: bounded}, ebpf.CollectionOptions{}, sshBtrfsLayout{}, 16<<20)
			if err != nil {
				t.Fatal(err)
			}
			defer loaded.Close()
			if _, err := configureProcessScope(loaded.objects, nil, moduleSSH); err != nil {
				t.Fatal(err)
			}
			manager := newSSHProbeManager(loaded, "/proc", log.New(io.Discard, "", 0))
			defer manager.Close()
			manager.profiles = sshProfiles{profile.key: profile}
			manager.resolver = newSSHProfileResolver(filepath.Join(t.TempDir(), "audit.log"), manager.profiles, log.New(io.Discard, "", 0))
			var stat unix.Stat_t
			if err := unix.Stat(binary, &stat); err != nil {
				t.Fatal(err)
			}
			identity := sshProbeIdentity{uint64(stat.Dev), stat.Ino, config.ProgramType}
			target := sshProbeTarget{binary, config.ProgramType}
			if err := manager.attach(identity, target); err != nil {
				t.Fatal(err)
			}
			original := manager.attached[identity][0]
			if debug := os.Getenv("SSH_AUDIT_SHELL_DEBUG"); debug != "" {
				// Emulate a matching debug package becoming available while an offline probe is active.
				manager.resolver.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
				manager.resolver.discover = func(path, debugPath, role, _, _ string) SSHProfileCheck {
					return discoverSSHProfile(path, debugPath, role, debug, "")
				}
			}
			if err := manager.attach(identity, target); err != nil {
				t.Fatal(err)
			}
			if manager.attached[identity][0] != original {
				t.Fatal("unchanged offsets caused duplicate/replacement probes")
			}
			if os.Getenv("SSH_AUDIT_SHELL_DEBUG") != "" {
				key := fmt.Sprintf("%d:%d:%s", identity.device, identity.inode, identity.role)
				if manager.resolver.checks[key].SelectedSource != "automatic" {
					t.Fatalf("offline-to-automatic refresh failed: %+v", manager.resolver.checks[key])
				}
			}
			reader, err := ringbuf.NewReader(loaded.objects.Events)
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			type session struct {
				command *exec.Cmd
				input   io.WriteCloser
				stderr  *bytes.Buffer
				pid     uint32
			}
			var sessions []session
			// Start both shells before feeding either one, exercising per-session separation.
			for i := 0; i < 2; i++ {
				args := []string{"--noprofile", "--norc", "-i"}
				if config.ProgramType == "zsh" {
					args = []string{"-f", "-i"}
				}
				command := exec.Command(binary, args...)
				command.Dir = t.TempDir()
				command.Stdout = io.Discard
				stderr := new(bytes.Buffer)
				command.Stderr = stderr
				input, err := command.StdinPipe()
				if err != nil {
					t.Fatal(err)
				}
				if err := command.Start(); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = command.Process.Kill() })
				pid := uint32(command.Process.Pid)
				snapshot, err := readProcessSnapshot("/proc", pid)
				if err != nil {
					t.Fatal(err)
				}
				value := bpfSshSession{StartTicks: snapshot.startTicks, SessionStartTicks: snapshot.startTicks, SessionPid: pid, SocketFd: -1}
				if err := loaded.objects.SshSessions.Put(pid, value); err != nil {
					t.Fatal(err)
				}
				sessions = append(sessions, session{command, input, stderr, pid})
			}
			for i, s := range sessions {
				commands := fmt.Sprintf("\nalias ap_alias='printf alias_marker'\nap_alias\n: builtin_marker\nprintf ordinary_marker_%d\nprintf repeated_marker\nprintf repeated_marker\nprintf '%%s\\n' \\\n continuation_marker\nexit\n", i)
				if _, err := io.WriteString(s.input, commands); err != nil {
					t.Fatal(err)
				}
				s.input.Close()
			}
			for _, s := range sessions {
				if err := s.command.Wait(); err != nil {
					t.Fatalf("shell exit: %v: %s", err, s.stderr.String())
				}
			}
			reader.SetDeadline(time.Now().Add(time.Second))
			processor := sshProcessorFixture()
			captured := map[uint32][]string{}
			for {
				record, err := reader.Read()
				if errors.Is(err, os.ErrDeadlineExceeded) {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				chunk, err := decodeSSHCommandEvent(record.RawSample, time.Now())
				if err != nil {
					t.Fatal(err)
				}
				for _, event := range processor.add(chunk) {
					captured[event.PID] = append(captured[event.PID], event.Command)
				}
			}
			if processor.parseTransportLoss != 0 || processor.parseRenderFailure != 0 {
				t.Fatalf("parser health: transport=%d render=%d", processor.parseTransportLoss, processor.parseRenderFailure)
			}
			for i, s := range sessions {
				counts := map[string]int{}
				for _, command := range captured[s.pid] {
					for _, marker := range []string{"alias_marker", "builtin_marker", "ordinary_marker_", "repeated_marker", "continuation_marker"} {
						// Exclude the alias definition itself when counting actual alias expansion.
						if strings.Contains(command, marker) && !(marker == "alias_marker" && strings.HasPrefix(command, "alias ")) {
							counts[marker]++
						}
					}
					if strings.Contains(command, fmt.Sprintf("ordinary_marker_%d", 1-i)) {
						t.Fatal("cross-session command attribution")
					}
				}
				for marker, want := range map[string]int{"alias_marker": 1, "builtin_marker": 1, "ordinary_marker_": 1, "repeated_marker": 2, "continuation_marker": 1} {
					if counts[marker] != want {
						t.Errorf("session %d marker=%s count=%d want=%d commands=%q stderr=%s", i, marker, counts[marker], want, captured[s.pid], s.stderr.String())
					}
				}
			}
		})
	}
	if t.Failed() {
		return
	}
	if output := os.Getenv("SSH_AUDIT_VERIFICATION_OUTPUT"); output != "" {
		checksum := sha256.Sum256(content)
		release, err := os.ReadFile("/proc/sys/kernel/osrelease")
		if err != nil {
			t.Fatal(err)
		}
		evidence := map[string]any{"candidateSha256": hex.EncodeToString(checksum[:]), "programType": config.ProgramType, "arch": config.Arch,
			"buildId": config.BuildID, "kernelRelease": strings.TrimSpace(string(release)), "probeAttachment": "passed",
			"scenarios": map[string]string{"ordinary": "passed", "alias": "passed", "builtin": "passed", "repeated": "passed", "multiline": "passed", "two_sessions": "passed"}}
		data, err := json.MarshalIndent(evidence, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := sshAtomicWrite(filepath.Clean(output), append(data, '\n')); err != nil {
			t.Fatal(err)
		}
	}
}
