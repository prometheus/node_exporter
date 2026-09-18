//go:build linux && (amd64 || arm64)

package securityaudit

import (
	"encoding/binary"
	"reflect"
	"sort"
	"testing"

	"github.com/cilium/ebpf/asm"
)

// TestPrepareBPFSpecSelectsModulePrograms verifies disabled module programs are removed before load.
func TestPrepareBPFSpecSelectsModulePrograms(t *testing.T) {
	tests := []struct {
		name     string
		modules  moduleSet
		pidScope bool
		profile  compatibilityProfile
		want     []string
	}{
		{"network v2", moduleNetwork, false, compatibilityProfile{networkBackend: networkBackendFexitV2},
			[]string{"handle_inet_csk_accept_v2"}},
		{"network v4", moduleNetwork, false, compatibilityProfile{networkBackend: networkBackendFexitV4},
			[]string{"handle_inet_csk_accept_v4"}},
		{"ops only", moduleOps, false, compatibilityProfile{}, []string{"handle_sys_enter", "handle_sys_exit"}},
		{"proc only", moduleProc, false, compatibilityProfile{}, []string{"handle_process_exec", "handle_process_exit",
			"handle_process_fork", "handle_sys_enter", "handle_sys_exit"}},
		{"network fallback with internal pid scope", moduleNetwork, true,
			compatibilityProfile{networkBackend: networkBackendKretprobe}, []string{"handle_inet_csk_accept_kretprobe",
				"handle_process_exit", "handle_process_fork"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			spec, err := prepareBPFSpec(test.modules, test.pidScope, test.profile)
			if err != nil {
				t.Fatalf("prepareBPFSpec() error = %v", err)
			}
			got := make([]string, 0, len(spec.Programs))
			for name := range spec.Programs {
				got = append(got, name)
			}
			sort.Strings(got)
			sort.Strings(test.want)
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("programs = %v, want %v", got, test.want)
			}
		})
	}
}

// TestKprobeBackendDoesNotCallDPath protects the verifier boundary documented in audit.c.
func TestKprobeBackendDoesNotCallDPath(t *testing.T) {
	spec, err := loadBpf()
	if err != nil {
		t.Fatalf("loadBpf() error = %v", err)
	}
	for _, name := range append(append([]string{}, fileKprobeProgramNames...),
		"handle_inet_csk_accept_kretprobe") {
		program := spec.Programs[name]
		if program == nil {
			t.Fatalf("missing kprobe backend program %q", name)
		}
		for _, instruction := range program.Instructions {
			if instruction.IsBuiltinCall() && asm.BuiltinFunc(instruction.Constant) == asm.FnDPath {
				t.Errorf("kprobe backend program %q calls bpf_d_path", name)
			}
		}
	}
}

// TestBPFSpecContainsOnlyRequiredPrograms guards against accidental connect/fallback hooks.
func TestBPFSpecContainsOnlyRequiredPrograms(t *testing.T) {
	spec, err := loadBpf()
	if err != nil {
		t.Fatalf("loadBpf() error = %v", err)
	}
	wanted := []string{"handle_process_fork", "handle_process_exec", "handle_process_exit",
		"handle_sys_enter", "handle_sys_exit", "probe_trampoline",
		"handle_inet_csk_accept_v2", "handle_inet_csk_accept_v4", "handle_inet_csk_accept_kretprobe"}
	wanted = append(wanted, fileTracingProgramNames...)
	wanted = append(wanted, fileKprobeProgramNames...)
	if len(spec.Programs) != len(wanted) {
		t.Fatalf("program count = %d, want %d: %v", len(spec.Programs), len(wanted), spec.Programs)
	}
	for _, name := range wanted {
		if spec.Programs[name] == nil {
			t.Errorf("missing BPF program %q", name)
		}
	}
	for name := range spec.Programs {
		if name == "tcp_connect" || name == "tcp_accept" {
			t.Errorf("forbidden program %q", name)
		}
	}
	sizes := []struct {
		name      string
		generated int
		wire      int
	}{
		{"process", binary.Size(bpfProcessEvent{}), binary.Size(wireProcessEvent{})},
		{"exec", binary.Size(bpfExecEvent{}), binary.Size(wireExecEvent{})},
		{"network", binary.Size(bpfNetworkEvent{}), binary.Size(wireNetworkEvent{})},
		{"file", binary.Size(bpfFileEvent{}), binary.Size(wireFileEvent{})},
		{"signal", binary.Size(bpfSignalEvent{}), binary.Size(wireSignalEvent{})},
	}
	for _, size := range sizes {
		if size.generated != size.wire {
			t.Fatalf("%s generated event size = %d, wire size = %d", size.name, size.generated, size.wire)
		}
	}
}
