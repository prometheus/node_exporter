//go:build linux && (amd64 || arm64)

package securityaudit

import (
	"fmt"

	"github.com/cilium/ebpf"
)

// prepareBPFSpec removes every unselected backend before kernel verification. This is mandatory
// for cross-version compatibility: merely leaving the incompatible fexit ABI in the collection
// would make the whole load fail even if userspace never attempted to attach it.
func prepareBPFSpec(modules moduleSet, pidScopeEnabled bool,
	profile compatibilityProfile) (*ebpf.CollectionSpec, error) {
	if modules.enabled(moduleFile) && profile.fileBackend == fileBackendDisabled {
		return nil, fmt.Errorf("file module has no compatible backend")
	}
	if modules.enabled(moduleNetwork) && profile.networkBackend == networkBackendDisabled {
		return nil, fmt.Errorf("network module has no compatible backend")
	}
	spec, err := loadBpf()
	if err != nil {
		return nil, err
	}
	selected := selectedProgramNames(modules, pidScopeEnabled, profile)
	for name := range selected {
		if spec.Programs[name] == nil {
			return nil, fmt.Errorf("module registry references missing BPF program %s", name)
		}
	}
	for name := range spec.Programs {
		if !selected[name] {
			delete(spec.Programs, name)
		}
	}
	return spec, nil
}

// loadedAuditObjects owns the selectively loaded collection. Program lookup intentionally remains
// name-based because mutually exclusive backends leave most generated typed fields nil.
type loadedAuditObjects struct {
	objects    bpfObjects
	programs   map[string]*ebpf.Program
	collection *ebpf.Collection
}

// loadSelectedBPFObjects loads one verified backend per enabled module and all shared maps.
func loadSelectedBPFObjects(modules moduleSet, pidScopeEnabled bool, profile compatibilityProfile,
	options ebpf.CollectionOptions) (*loadedAuditObjects, error) {
	spec, err := prepareBPFSpec(modules, pidScopeEnabled, profile)
	if err != nil {
		return nil, err
	}
	collection, err := ebpf.NewCollectionWithOptions(spec, options)
	if err != nil {
		return nil, err
	}
	maps := collection.Maps
	loaded := &loadedAuditObjects{collection: collection, programs: collection.Programs}
	loaded.objects.bpfMaps = bpfMaps{
		AllowedPids: maps["allowed_pids"], ConfigMap: maps["config_map"], Events: maps["events"],
		IoScratch: maps["io_scratch"], PendingExecs: maps["pending_execs"],
		PendingReads: maps["pending_reads"], PendingSyscalls: maps["pending_syscalls"],
		PendingWrites: maps["pending_writes"], ProcessContexts: maps["process_contexts"],
		Stats: maps["stats"], SyscallScratch: maps["syscall_scratch"],
	}
	for name, handle := range map[string]*ebpf.Map{
		"allowed_pids": loaded.objects.AllowedPids, "config_map": loaded.objects.ConfigMap,
		"events": loaded.objects.Events, "process_contexts": loaded.objects.ProcessContexts,
		"stats": loaded.objects.Stats,
	} {
		if handle == nil {
			collection.Close()
			return nil, fmt.Errorf("loaded collection missing map %s", name)
		}
	}
	return loaded, nil
}

// program returns a selected program or an actionable registry error.
func (loaded *loadedAuditObjects) program(name string) (*ebpf.Program, error) {
	program := loaded.programs[name]
	if program == nil {
		return nil, fmt.Errorf("selected BPF program %s is not loaded", name)
	}
	return program, nil
}

// Close releases selected programs and shared maps as one ownership group.
func (loaded *loadedAuditObjects) Close() {
	if loaded != nil && loaded.collection != nil {
		loaded.collection.Close()
	}
}
