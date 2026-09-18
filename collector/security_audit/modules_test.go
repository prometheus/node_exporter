package securityaudit

import (
	"reflect"
	"sort"
	"testing"
)

// TestSelectedProgramNames exercises the module seam without requiring a privileged Linux kernel.
func TestSelectedProgramNames(t *testing.T) {
	tests := []struct {
		name     string
		modules  moduleSet
		pidScope bool
		profile  compatibilityProfile
		want     []string
	}{
		{"network fexit v2", moduleNetwork, false, compatibilityProfile{networkBackend: networkBackendFexitV2},
			[]string{"handle_inet_csk_accept_v2"}},
		{"network fexit v4", moduleNetwork, false, compatibilityProfile{networkBackend: networkBackendFexitV4},
			[]string{"handle_inet_csk_accept_v4"}},
		{"network kretprobe", moduleNetwork, false, compatibilityProfile{networkBackend: networkBackendKretprobe},
			[]string{"handle_inet_csk_accept_kretprobe"}},
		{"ops only", moduleOps, false, compatibilityProfile{}, []string{"handle_sys_enter", "handle_sys_exit"}},
		{"proc only", moduleProc, false, compatibilityProfile{}, []string{"handle_process_exec", "handle_process_exit",
			"handle_process_fork", "handle_sys_enter", "handle_sys_exit"}},
		{"network with pid scope", moduleNetwork, true, compatibilityProfile{networkBackend: networkBackendKretprobe},
			[]string{"handle_inet_csk_accept_kretprobe",
				"handle_process_exit", "handle_process_fork"}},
		{"file tracing", moduleFile, false, compatibilityProfile{fileBackend: fileBackendTracing},
			append(append([]string{}, fileTracingProgramNames...), "handle_sys_enter", "handle_sys_exit")},
		{"file kprobe", moduleFile, false, compatibilityProfile{fileBackend: fileBackendKprobe},
			append(append([]string{}, fileKprobeProgramNames...), "handle_sys_enter", "handle_sys_exit")},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			selected := selectedProgramNames(test.modules, test.pidScope, test.profile)
			got := make([]string, 0, len(selected))
			for name := range selected {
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
