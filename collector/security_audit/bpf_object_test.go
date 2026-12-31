//go:build linux && (amd64 || arm64)

package securityaudit

import (
	"encoding/binary"
	"os"
	"strings"
	"testing"

	"github.com/cilium/ebpf/btf"
)

// TestSysEnterUsesConstantContextOffsets protects a verifier-sensitive source invariant.
// Raw tracepoint context pointers may only be dereferenced at constant offsets. Passing ctx to a
// helper or selecting ctx->args with a conditional lets Clang generate "ctx + register", which is
// rejected by kernels with "dereference of modified ctx ptr" even for a constant-valued register.
func TestSysEnterUsesConstantContextOffsets(t *testing.T) {
	sourceBytes, err := os.ReadFile("audit.c")
	if err != nil {
		t.Fatalf("ReadFile(audit.c) error = %v", err)
	}
	source := string(sourceBytes)
	functionStart := strings.Index(source, "int handle_sys_enter(")
	if functionStart < 0 {
		t.Fatal("cannot find handle_sys_enter in audit.c")
	}
	functionEnd := strings.Index(source[functionStart:], "\n}\n")
	if functionEnd < 0 {
		t.Fatal("cannot isolate handle_sys_enter in audit.c")
	}
	sysEnterSource := source[functionStart : functionStart+functionEnd]

	for _, snapshot := range []string{
		"volatile unsigned long arg0 = ctx->args[0];",
		"volatile unsigned long arg1 = ctx->args[1];",
		"volatile unsigned long arg2 = ctx->args[2];",
		"volatile unsigned long arg3 = ctx->args[3];",
	} {
		if !strings.Contains(sysEnterSource, snapshot) {
			t.Errorf("audit.c is missing fixed-offset syscall snapshot %q", snapshot)
		}
	}
	if strings.Count(sysEnterSource, "= ctx->args[") != 4 {
		t.Errorf("ctx->args assignment count = %d, want exactly the four fixed snapshots",
			strings.Count(sysEnterSource, "= ctx->args["))
	}
	if strings.Contains(sysEnterSource, "begin_syscall_audit(ctx") {
		t.Error("begin_syscall_audit must not receive the tracepoint context pointer")
	}
	if !strings.Contains(sysEnterSource, "begin_syscall_audit(kind, arg0, arg1, arg2, arg3);") {
		t.Error("begin_syscall_audit must receive only scalar syscall argument snapshots")
	}
}

// TestPendingExecMapHasVerifierPadding checks the conservative bound used by the verifier for
// bpf_probe_read_user_str(pending->argv + offset, read_size, ...). The verifier treats the maximum
// offset and maximum read size independently, so the map value needs tail padding even though the
// program's remaining-byte calculation prevents writes past the logical 16384-byte argv payload.
func TestPendingExecMapHasVerifierPadding(t *testing.T) {
	const (
		maxArgvBytes = uint32(16384)
		maxArgLength = uint32(8192)
	)
	spec, err := loadBpf()
	if err != nil {
		t.Fatalf("LoadCollectionSpec() error = %v", err)
	}
	if pending := spec.Maps["pending_execs"]; pending == nil || pending.MaxEntries != 1024 {
		t.Fatalf("expected pending_execs with 1024 entries, got %v", pending)
	}
	var pendingType *btf.Struct
	if err := spec.Types.TypeByName("exec_pending", &pendingType); err != nil {
		t.Fatalf("missing BTF type exec_pending: %v", err)
	}
	var argvOffset uint32
	for _, member := range pendingType.Members {
		if member.Name == "argv" {
			argvOffset = member.Offset.Bytes()
			break
		}
	}
	if argvOffset == 0 {
		t.Fatal("exec_pending.argv member not found")
	}
	requiredValueSize := argvOffset + (maxArgvBytes - 1) + maxArgLength
	if pendingType.Size < requiredValueSize {
		t.Fatalf("exec_pending size = %d, verifier-safe minimum = %d", pendingType.Size, requiredValueSize)
	}
}

// TestEmbeddedBPFObjectShape parses the generated ELF without loading it into a kernel.
func TestEmbeddedBPFObjectShape(t *testing.T) {
	spec, err := loadBpf()
	if err != nil {
		t.Fatalf("LoadCollectionSpec() error = %v", err)
	}
	wantedPrograms := map[string]string{
		"handle_process_fork":                  "raw_tracepoint/sched_process_fork",
		"handle_process_exec":                  "tracepoint/sched/sched_process_exec",
		"handle_process_exit":                  "tracepoint/sched/sched_process_exit",
		"handle_ssh_process_fork":              "raw_tracepoint/sched_process_fork",
		"handle_ssh_process_exit":              "tracepoint/sched/sched_process_exit",
		"handle_ssh_process_exec":              "tracepoint/sched/sched_process_exec",
		"handle_ssh_connection":                "uretprobe/ssh_packet_get_connection_in",
		"handle_ssh_remote_ip":                 "uretprobe/ssh_remote_ipaddr",
		"handle_ssh_remote_port":               "uretprobe/ssh_remote_port",
		"handle_ssh_user":                      "uprobe/do_setusercontext",
		"handle_ssh_child":                     "uprobe/do_child",
		"handle_bash_parse_enter":              "uprobe/read_command",
		"handle_bash_parse_return":             "uretprobe/read_command",
		"handle_bash_parse_return_bounded":     "uretprobe/read_command",
		"handle_zsh_parse_enter":               "uprobe/parse_event",
		"handle_zsh_parse_return":              "uretprobe/parse_event",
		"handle_inet_csk_accept_v2":            "fexit/inet_csk_accept",
		"handle_inet_csk_accept_v4":            "fexit/inet_csk_accept",
		"handle_inet_csk_accept_kretprobe":     "kretprobe/inet_csk_accept",
		"handle_sys_enter":                     "tracepoint/raw_syscalls/sys_enter",
		"handle_sys_exit":                      "tracepoint/raw_syscalls/sys_exit",
		"handle_do_filp_open":                  "fexit/do_filp_open",
		"handle_filp_close":                    "fentry/filp_close",
		"handle_security_file_open":            "fentry/security_file_open",
		"handle_security_file_permission":      "fentry/security_file_permission",
		"handle_rw_verify_area":                "fentry/rw_verify_area",
		"handle_vfs_read_enter":                "fentry/vfs_read",
		"handle_vfs_read_exit":                 "fexit/vfs_read",
		"handle_vfs_write_enter":               "fentry/vfs_write",
		"handle_vfs_write_exit":                "fexit/vfs_write",
		"handle_vfs_iter_read_enter":           "fentry/vfs_iter_read",
		"handle_vfs_iter_read_exit":            "fexit/vfs_iter_read",
		"handle_vfs_iter_write_enter":          "fentry/vfs_iter_write",
		"handle_vfs_iter_write_exit":           "fexit/vfs_iter_write",
		"handle_vfs_readv_enter":               "fentry/vfs_readv",
		"handle_vfs_readv_exit":                "fexit/vfs_readv",
		"handle_vfs_writev_enter":              "fentry/vfs_writev",
		"handle_vfs_writev_exit":               "fexit/vfs_writev",
		"probe_trampoline":                     "fentry/security_file_open",
		"handle_do_filp_open_kretprobe":        "kretprobe/do_filp_open",
		"handle_filp_close_kprobe":             "kprobe/filp_close",
		"handle_rw_verify_area_kprobe":         "kprobe/rw_verify_area",
		"handle_vfs_read_enter_kprobe":         "kprobe/vfs_read",
		"handle_vfs_read_exit_kretprobe":       "kretprobe/vfs_read",
		"handle_vfs_write_enter_kprobe":        "kprobe/vfs_write",
		"handle_vfs_write_exit_kretprobe":      "kretprobe/vfs_write",
		"handle_vfs_iter_read_enter_kprobe":    "kprobe/vfs_iter_read",
		"handle_vfs_iter_read_exit_kretprobe":  "kretprobe/vfs_iter_read",
		"handle_vfs_iter_write_enter_kprobe":   "kprobe/vfs_iter_write",
		"handle_vfs_iter_write_exit_kretprobe": "kretprobe/vfs_iter_write",
		"handle_vfs_readv_enter_kprobe":        "kprobe/vfs_readv",
		"handle_vfs_readv_exit_kretprobe":      "kretprobe/vfs_readv",
		"handle_vfs_writev_enter_kprobe":       "kprobe/vfs_writev",
		"handle_vfs_writev_exit_kretprobe":     "kretprobe/vfs_writev",
		"handle_file_aggregate_flush":          "socket/file_aggregate_flush",
	}
	if len(spec.Programs) != len(wantedPrograms) {
		t.Fatalf("program count = %d, want %d", len(spec.Programs), len(wantedPrograms))
	}
	for name, section := range wantedPrograms {
		program := spec.Programs[name]
		if program == nil {
			t.Errorf("missing BPF program %q", name)
			continue
		}
		if program.SectionName != section {
			t.Errorf("program %q section = %q, want %q", name, program.SectionName, section)
		}
	}
	for _, name := range []string{"events", "process_contexts", "allowed_pids", "config_map", "stats",
		"pending_execs", "pending_syscalls", "pending_reads", "pending_writes", "syscall_scratch", "io_scratch",
		"ssh_sessions", "ssh_shells", "ssh_input_calls", "ssh_command_scratch",
		"file_aggregates", "file_aggregate_control_map", "file_aggregate_scratch"} {
		if spec.Maps[name] == nil {
			t.Errorf("missing BPF map %q", name)
		}
	}
	wireSizes := map[string]int{
		"process_event":        binary.Size(wireProcessEvent{}),
		"exec_event":           binary.Size(wireExecEvent{}),
		"network_event":        binary.Size(wireNetworkEvent{}),
		"file_event":           binary.Size(wireFileEvent{}),
		"file_aggregate_event": binary.Size(wireFileAggregateEvent{}),
		"signal_event":         binary.Size(wireSignalEvent{}),
		"ssh_control_event":    binary.Size(wireSSHControlEvent{}),
	}
	for name, wireSize := range wireSizes {
		var kernelType *btf.Struct
		if err := spec.Types.TypeByName(name, &kernelType); err != nil {
			t.Fatalf("missing BTF type %q: %v", name, err)
		}
		if int(kernelType.Size) != wireSize {
			t.Fatalf("BTF type %s size = %d, wire size = %d", name, kernelType.Size, wireSize)
		}
	}
	var runtimeConfigType *btf.Struct
	if err := spec.Types.TypeByName("runtime_config", &runtimeConfigType); err != nil {
		t.Fatalf("missing BTF type runtime_config: %v", err)
	}
	// Two u32 fields and twelve syscall IDs form the shared 56-byte ABI.
	if runtimeConfigType.Size != 56 {
		t.Fatalf("runtime_config BTF size = %d, want 56", runtimeConfigType.Size)
	}
	var sshCommandType *btf.Struct
	if err := spec.Types.TypeByName("ssh_command_event", &sshCommandType); err != nil {
		t.Fatalf("missing BTF type ssh_command_event: %v", err)
	}
	if want := binary.Size(wireSSHCommandPrefix{}) + 4096; int(sshCommandType.Size) != want {
		t.Fatalf("ssh_command_event BTF size = %d, want %d", sshCommandType.Size, want)
	}
}
