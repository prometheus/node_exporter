//go:build linux && (amd64 || arm64)

package securityaudit

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/cilium/ebpf/link"
	"golang.org/x/sys/unix"
)

type sshUserHook struct {
	symbol, program string
	ret             bool
}
type sshProbeTarget struct{ path, role string }
type sshProbeIdentity struct {
	device, inode uint64
	role          string
}

// sshProbeManager owns dynamic uprobe links independently of shared kernel tracing backends.
type sshProbeManager struct {
	loaded          *loadedAuditObjects
	procRoot        string
	logger          *log.Logger
	attached        map[sshProbeIdentity][]link.Link
	reported        map[string]string
	profiles        sshProfiles
	resolver        *sshProfileResolver
	appliedProfiles map[sshProbeIdentity]*sshProfile
	attachLinks     func(sshProbeIdentity, sshProbeTarget) ([]link.Link, error)
}

// newSSHProbeManager creates the runtime binary discovery and idempotent attachment seam.
func newSSHProbeManager(loaded *loadedAuditObjects, procRoot string, logger *log.Logger) *sshProbeManager {
	m := &sshProbeManager{loaded: loaded, procRoot: procRoot, logger: logger,
		attached: make(map[sshProbeIdentity][]link.Link), reported: make(map[string]string)}
	m.appliedProfiles = make(map[sshProbeIdentity]*sshProfile)
	m.attachLinks = m.openLinks
	return m
}

// Close releases every dynamic link when activation is rolled back or the collector shuts down.
func (m *sshProbeManager) Close() {
	for _, links := range m.attached {
		closeLinks(links)
	}
	clear(m.attached)
	clear(m.appliedProfiles)
}

// sshUserHooks groups probes whose partial attachment would produce incorrect command attribution.
func sshUserHooks(role, bashReturnProgram string) []sshUserHook {
	switch role {
	case "sshd_command":
		return []sshUserHook{{"do_child", "handle_ssh_child", false}}
	case "sshd_metadata":
		return []sshUserHook{{"ssh_packet_get_connection_in", "handle_ssh_connection", true},
			{"ssh_remote_ipaddr", "handle_ssh_remote_ip", true}, {"ssh_remote_port", "handle_ssh_remote_port", true},
			{"do_setusercontext", "handle_ssh_user", false}}
	case "bash":
		return []sshUserHook{{"read_command", "handle_bash_parse_enter", false}, {"read_command", bashReturnProgram, true}}
	case "zsh":
		return []sshUserHook{{"parse_event", "handle_zsh_parse_enter", false}, {"parse_event", "handle_zsh_parse_return", true}}
	}
	return nil
}

// reconcile retries missing symbols and discovers newly executed shells without duplicating inode hooks.
func (m *sshProbeManager) reconcile() error {
	targets := []sshProbeTarget{{"/usr/sbin/sshd", "sshd"}, {"/usr/lib/openssh/sshd-session", "sshd"},
		{"/usr/libexec/sshd-session", "sshd"}, {"/usr/libexec/openssh/sshd-session", "sshd"},
		{"/bin/bash", "bash"}, {"/usr/bin/bash", "bash"}, {"/bin/zsh", "zsh"}, {"/usr/bin/zsh", "zsh"}}
	for _, role := range []string{"bash", "zsh"} {
		if path, err := exec.LookPath(role); err == nil {
			targets = append(targets, sshProbeTarget{path, role})
		}
	}
	snapshots, err := scanProcessTree(m.procRoot)
	if err != nil {
		return err
	}
	for pid, snapshot := range snapshots {
		name := sshShellName(strings.TrimSuffix(snapshot.executable, " (deleted)"))
		path := filepath.Join(m.procRoot, fmt.Sprint(pid), "exe")
		switch {
		case isSSHProcessName(name):
			// sshd-auth has no post-auth session functions; its descendant is discovered separately.
			if name != "sshd-auth" {
				targets = append(targets, sshProbeTarget{path, "sshd"})
			}
		case name == "bash":
			targets = append(targets, sshProbeTarget{path, "bash"})
		case name == "zsh":
			targets = append(targets, sshProbeTarget{path, "zsh"})
		default:
			continue
		}

	}
	seen := make(map[sshProbeIdentity]bool)
	for _, target := range targets {
		info, err := os.Stat(target.path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		stat, ok := info.Sys().(*unix.Stat_t)
		if !ok {
			// os.FileInfo uses syscall.Stat_t; unix.Stat follows the same Linux ABI explicitly.
			stat = &unix.Stat_t{}
			if err := unix.Stat(target.path, stat); err != nil {
				continue
			}
		}
		identity := sshProbeIdentity{uint64(stat.Dev), stat.Ino, target.role}
		if seen[identity] {
			continue
		}
		seen[identity] = true
		if target.role == "sshd" {
			m.attachServerGroups(identity, target)
			continue
		}
		if err := m.attach(identity, target); err != nil {
			m.report(target, err.Error())
		}
	}
	return nil
}

// attachServerGroups keeps optional OpenSSH metadata failures separate from command collection.
func (m *sshProbeManager) attachServerGroups(identity sshProbeIdentity, target sshProbeTarget) {
	for _, role := range []string{"sshd_command", "sshd_metadata"} {
		identity.role, target.role = role, role
		if err := m.attach(identity, target); err != nil {
			m.report(target, err.Error())
		}
	}
}

// attach caches a successful group per inode so refreshes only retry failed groups.
func (m *sshProbeManager) attach(identity sshProbeIdentity, target sshProbeTarget) error {
	if links, ok := m.attached[identity]; ok {
		if m.resolver == nil || (target.role != "bash" && target.role != "zsh") {
			return nil
		}
		profile, err := m.refreshShellProfile(identity, target)
		if err != nil {
			closeLinks(links)
			delete(m.attached, identity)
			delete(m.appliedProfiles, identity)
			return err
		}
		if old := m.appliedProfiles[identity]; old != nil && reflect.DeepEqual(old.offsets, profile.offsets) {
			return nil
		}
		// Replace changed addresses only after a complete new selection exists; never overlap hooks.
		closeLinks(links)
		delete(m.attached, identity)
	}
	if len(m.attached) >= 1024 {
		return fmt.Errorf("dynamic_probe_limit=1024")
	}
	links, err := m.attachLinks(identity, target)
	if err != nil {
		return err
	}
	m.attached[identity] = links
	m.report(target, "attached")
	return nil
}

// sshShellDebugPath preserves the target namespace for split debuginfo while using the pinned ELF for code.
func sshShellDebugPath(path, procRoot string) string {
	debugPath := path
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		debugPath = resolved
	}
	if strings.HasPrefix(path, procRoot+"/") {
		if destination, err := os.Readlink(path); err == nil && filepath.IsAbs(destination) {
			debugPath = filepath.Join(filepath.Dir(path), "root", strings.TrimSuffix(destination, " (deleted)"))
		}
	}
	return debugPath
}

// refreshShellProfile rechecks cached failures even while an offline profile is already attached.
func (m *sshProbeManager) refreshShellProfile(identity sshProbeIdentity, target sshProbeTarget) (*sshProfile, error) {
	file, err := os.Open(target.path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var stat unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &stat); err != nil {
		return nil, err
	}
	if uint64(stat.Dev) != identity.device || stat.Ino != identity.inode {
		return nil, fmt.Errorf("binary_changed_retry=true")
	}
	return m.resolver.resolve(fmt.Sprintf("/proc/self/fd/%d", file.Fd()), sshShellDebugPath(target.path, m.procRoot), target.role,
		fmt.Sprintf("%d:%d:%s", identity.device, identity.inode, target.role))
}

// openLinks resolves symbols before attaching and rolls back only this group's partial links.
func (m *sshProbeManager) openLinks(identity sshProbeIdentity, target sshProbeTarget) (attached []link.Link, err error) {
	hooks := sshUserHooks(target.role, m.loaded.bashReturnProgram)
	symbols := make([]string, 0, len(hooks))
	for _, hook := range hooks {
		symbols = append(symbols, hook.symbol)
	}
	// Pin the inode across symbol lookup and perf_event_open so an in-place package upgrade
	// cannot attach a previously calculated offset to an unrelated replacement executable.
	file, err := os.Open(target.path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var stat unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &stat); err != nil {
		return nil, err
	}
	if uint64(stat.Dev) != identity.device || stat.Ino != identity.inode {
		return nil, fmt.Errorf("binary_changed_retry=true")
	}
	pinnedPath := fmt.Sprintf("/proc/self/fd/%d", file.Fd())
	profiles := m.profiles
	if m.resolver != nil && (target.role == "bash" || target.role == "zsh") {
		debugPath := sshShellDebugPath(target.path, m.procRoot)
		profile, resolveErr := m.resolver.resolve(pinnedPath, debugPath, target.role,
			fmt.Sprintf("%d:%d:%s", identity.device, identity.inode, target.role))
		if resolveErr != nil {
			return nil, resolveErr
		}
		profiles = sshProfiles{profile.key: profile}
	}
	offsets, profile, err := sshProbeOffsets(pinnedPath, target.path, target.role, symbols, profiles)
	if err != nil {
		return nil, err
	}
	executable, err := link.OpenExecutable(pinnedPath)
	if err != nil {
		return nil, err
	}
	var parserKey *bpfSshBinaryKey
	// Roll back both links and map registration when any probe in the group fails.
	defer func() {
		if err != nil {
			closeLinks(attached)
			if parserKey != nil {
				_ = m.loaded.objects.SshShells.Delete(parserKey)
			}
		}
	}()
	if target.role == "bash" || target.role == "zsh" {
		// Kernel dev_t uses a 20-bit minor field; userspace stat.Dev uses encoded dev_t.
		parserKey = &bpfSshBinaryKey{Device: uint64(unix.Major(stat.Dev))<<20 | uint64(unix.Minor(stat.Dev)), Inode: stat.Ino}
		if err := m.loaded.objects.SshShells.Put(parserKey, sshParserProfileFor(profile)); err != nil {
			return nil, fmt.Errorf("register parser: %w", err)
		}
	}
	for _, hook := range hooks {
		program, err := m.loaded.program(hook.program)
		if err != nil {
			return attached, err
		}
		options := &link.UprobeOptions{Address: offsets[hook.symbol]}
		var handle link.Link
		if hook.ret {
			handle, err = executable.Uretprobe(hook.symbol, program, options)
		} else {
			handle, err = executable.Uprobe(hook.symbol, program, options)
		}
		if err != nil {
			return attached, fmt.Errorf("hook=%s: %w", hook.symbol, err)
		}
		attached = append(attached, handle)
	}
	if profile != nil {
		if target.role == "bash" || target.role == "zsh" {
			m.appliedProfiles[identity] = profile
		}
		profileFile := sshProfilesFile
		if m.resolver != nil && (target.role == "bash" || target.role == "zsh") {
			profileFile = m.resolver.reportPath
		}
		m.logger.Printf("security_audit SSH profile matched: file=%s role=%s path=%q build_id=%s arch=%s parser_abi=%s",
			profileFile, target.role, target.path, profile.key.buildID, profile.key.arch, profile.parserABI)
	}
	return attached, nil
}

// report emits coverage changes once per target and reason instead of flooding each five-second scan.
func (m *sshProbeManager) report(target sshProbeTarget, status string) {
	key := target.path + ":" + target.role
	if m.reported[key] == status {
		return
	}
	m.reported[key] = status
	m.logger.Printf("security_audit SSH probe: role=%s path=%q status=%q", target.role, target.path, status)
}

// sshEventClock converts the shared BPF CLOCK_BOOTTIME timestamp to UTC wall time.
func sshEventClock() (func(uint64) time.Time, error) {
	var boot unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_BOOTTIME, &boot); err != nil {
		return nil, err
	}
	wall := time.Now().UTC()
	base := uint64(boot.Nano())
	return func(timestamp uint64) time.Time { return wall.Add(time.Duration(int64(timestamp) - int64(base))) }, nil
}
