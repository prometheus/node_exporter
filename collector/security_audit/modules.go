package securityaudit

import (
	"fmt"
	"strings"
)

// moduleSet is shared with the BPF runtime module bitmap. Keep these bit values aligned with
// audit_module_flag in audit.c so a single configuration write controls every event path.
type moduleSet uint32

const (
	moduleProc moduleSet = 1 << iota
	moduleFile
	moduleNetwork
	moduleOps
	moduleSSH

	defaultModules = moduleProc | moduleFile | moduleNetwork | moduleOps
	allModules     = defaultModules | moduleSSH
)

type moduleDefinition struct {
	name         string
	flag         moduleSet
	events       string
	btfFunctions []string
	programs     []string
}

// moduleRegistry is the single public vocabulary for configuration, compatibility checks, and
// startup reporting. Program attachment details remain behind the Linux implementation seam.
var moduleRegistry = []moduleDefinition{
	{name: "proc", flag: moduleProc, events: "fork,exec,exit", programs: []string{
		"handle_process_fork", "handle_process_exec", "handle_process_exit",
	}},
	{name: "file", flag: moduleFile, events: "open,read,write,close", btfFunctions: []string{
		"do_filp_open", "filp_close", "security_file_open", "security_file_permission", "rw_verify_area",
		"vfs_read", "vfs_write", "vfs_iter_read", "vfs_iter_write", "vfs_readv", "vfs_writev",
	}},
	{name: "network", flag: moduleNetwork, events: "inet_csk_accept", btfFunctions: []string{"inet_csk_accept"}},
	{name: "ops", flag: moduleOps, events: "unlink,directory_remove,signal_send"},
	{name: "ssh", flag: moduleSSH, events: "command", programs: []string{
		"handle_ssh_process_fork",
		"handle_ssh_process_exit",
		"handle_ssh_process_exec",
		"handle_ssh_connection",
		"handle_ssh_remote_ip",
		"handle_ssh_remote_port",
		"handle_ssh_user",
		"handle_ssh_child",
		"handle_bash_parse_enter",
		"handle_zsh_parse_enter",
		"handle_zsh_parse_return",
	}},
}

var fileTracingProgramNames = []string{
	"handle_do_filp_open", "handle_filp_close", "handle_security_file_open",
	"handle_security_file_permission", "handle_rw_verify_area",
	"handle_vfs_read_enter", "handle_vfs_read_exit", "handle_vfs_write_enter", "handle_vfs_write_exit",
	"handle_vfs_iter_read_enter", "handle_vfs_iter_read_exit",
	"handle_vfs_iter_write_enter", "handle_vfs_iter_write_exit",
	"handle_vfs_readv_enter", "handle_vfs_readv_exit",
	"handle_vfs_writev_enter", "handle_vfs_writev_exit",
}

var fileKprobeProgramNames = []string{
	"handle_do_filp_open_kretprobe", "handle_filp_close_kprobe", "handle_rw_verify_area_kprobe",
	"handle_vfs_read_enter_kprobe", "handle_vfs_read_exit_kretprobe",
	"handle_vfs_write_enter_kprobe", "handle_vfs_write_exit_kretprobe",
	"handle_vfs_iter_read_enter_kprobe", "handle_vfs_iter_read_exit_kretprobe",
	"handle_vfs_iter_write_enter_kprobe", "handle_vfs_iter_write_exit_kretprobe",
	"handle_vfs_readv_enter_kprobe", "handle_vfs_readv_exit_kretprobe",
	"handle_vfs_writev_enter_kprobe", "handle_vfs_writev_exit_kretprobe",
}

// selectedProgramNames converts public module selection into the minimal kernel program set.
// Fork and exit remain internal dependencies when a PID scope must follow and clean descendants.
func selectedProgramNames(modules moduleSet, pidScopeEnabled bool,
	profile compatibilityProfile) map[string]bool {
	selected := make(map[string]bool)
	for _, definition := range moduleRegistry {
		if definition.flag == moduleFile || definition.flag == moduleNetwork {
			continue
		}
		if !modules.enabled(definition.flag) {
			continue
		}
		for _, name := range definition.programs {
			selected[name] = true
		}
	}
	if modules.enabled(moduleSSH) {
		selected[profile.bashReturnProgram()] = true
	}
	if modules.enabled(moduleFile) {
		selected["handle_file_aggregate_flush"] = true
		programs := fileTracingProgramNames
		if profile.fileBackend == fileBackendKprobe {
			programs = fileKprobeProgramNames
		}
		for _, name := range programs {
			selected[name] = true
		}
	}
	if modules.enabled(moduleNetwork) {
		switch profile.networkBackend {
		case networkBackendFexitV2:
			selected["handle_inet_csk_accept_v2"] = true
		case networkBackendFexitV4:
			selected["handle_inet_csk_accept_v4"] = true
		case networkBackendKretprobe:
			selected["handle_inet_csk_accept_kretprobe"] = true
		}
	}
	if pidScopeEnabled {
		selected["handle_process_fork"] = true
		selected["handle_process_exit"] = true
	}
	if modules.enabled(moduleProc) || modules.enabled(moduleFile) || modules.enabled(moduleOps) {
		selected["handle_sys_enter"] = true
		selected["handle_sys_exit"] = true
	}
	return selected
}

// parseModules converts the case-sensitive comma-separated interface into a stable bitmap.
func parseModules(text string) (moduleSet, error) {
	if text == "" {
		return 0, fmt.Errorf("module list cannot be empty")
	}
	var enabled moduleSet
	for _, item := range strings.Split(text, ",") {
		if item == "" || strings.TrimSpace(item) != item {
			return 0, fmt.Errorf("invalid module %q", item)
		}
		matched := false
		for _, definition := range moduleRegistry {
			if item == definition.name {
				enabled |= definition.flag
				matched = true
				break
			}
		}
		if !matched {
			return 0, fmt.Errorf("unknown module %q", item)
		}
	}
	if enabled == 0 {
		return 0, fmt.Errorf("at least one module is required")
	}
	return enabled, nil
}

// enabled reports whether all bits in the requested module are active.
func (modules moduleSet) enabled(requested moduleSet) bool {
	return modules&requested == requested
}

// names returns enabled module names in canonical startup-log order.
func (modules moduleSet) names() []string {
	result := make([]string, 0, len(moduleRegistry))
	for _, definition := range moduleRegistry {
		if modules.enabled(definition.flag) {
			result = append(result, definition.name)
		}
	}
	return result
}

// btfFunctionNames returns only compatibility requirements owned by enabled modules.
func (modules moduleSet) btfFunctionNames(profile compatibilityProfile) []string {
	var result []string
	for _, definition := range moduleRegistry {
		if !modules.enabled(definition.flag) {
			continue
		}
		if definition.flag == moduleFile && profile.fileBackend != fileBackendTracing {
			continue
		}
		if definition.flag == moduleNetwork && profile.networkBackend == networkBackendKretprobe {
			continue
		}
		result = append(result, definition.btfFunctions...)
	}
	return result
}
