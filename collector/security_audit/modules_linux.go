//go:build linux && (amd64 || arm64)

package securityaudit

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"github.com/cilium/ebpf"
	"github.com/cilium/ebpf/asm"
	"github.com/cilium/ebpf/features"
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
	objects           bpfObjects
	programs          map[string]*ebpf.Program
	collection        *ebpf.Collection
	bashReturnProgram string
}

// loadSelectedBPFObjects loads one verified backend per enabled module and all shared maps.
func loadSelectedBPFObjects(modules moduleSet, pidScopeEnabled bool, profile compatibilityProfile,
	options ebpf.CollectionOptions, sshBtrfs sshBtrfsLayout, ringbufSize uint32, aggregation ...time.Duration) (*loadedAuditObjects, error) {
	if modules.enabled(moduleSSH) {
		// Probe the helper directly so vendor backports can use it too.
		if err := features.HaveProgramHelper(ebpf.Kprobe, asm.FnLoop); err != nil {
			if !errors.Is(err, ebpf.ErrNotSupported) {
				return nil, fmt.Errorf("probe Bash loop helper: %w", err)
			}
			profile.bashBoundedLoop = true
		}
	}
	spec, err := prepareBPFSpec(modules, pidScopeEnabled, profile)
	if err != nil {
		return nil, err
	}
	// Apply the validated capacity before map creation for every backend and module fallback.
	events := spec.Maps["events"]
	if events == nil {
		return nil, fmt.Errorf("BPF object is missing events RingBuffer")
	}
	events.MaxEntries = ringbufSize
	interval := time.Duration(0)
	if modules.enabled(moduleFile) && len(aggregation) > 0 {
		interval = aggregation[0]
	}
	if err := prepareFileAggregation(spec, interval); err != nil {
		return nil, fmt.Errorf("configure kernel file aggregation: %w", err)
	}
	if interval == 0 {
		// Raw mode must not acquire a new program-type or test-run capability dependency.
		delete(spec.Programs, "handle_file_aggregate_flush")
	}
	// Zero offsets keep Btrfs identity disabled without affecting other filesystems or modules.
	if modules.enabled(moduleSSH) {
		if err := spec.Variables["ssh_btrfs_offsets"].Set(sshBtrfs); err != nil {
			return nil, fmt.Errorf("configure SSH Btrfs layout: %w", err)
		}
	}
	collection, err := ebpf.NewCollectionWithOptions(spec, options)
	if err != nil {
		return nil, err
	}
	if interval > 0 {
		// Validate the production exporter before attaching producers or announcing readiness.
		// A zero key/token against the initial zero watermark is a side-effect-free deferred request.
		var request bytes.Buffer
		request.Write(make([]byte, 14))
		if err := binary.Write(&request, binary.NativeEndian, bpfFileAggregateRequest{Key: bpfFileAggregateKey{EventType: eventFileReadAggregate}}); err != nil {
			collection.Close()
			return nil, err
		}
		status, _, probeErr := collection.Programs["handle_file_aggregate_flush"].Test(request.Bytes())
		if probeErr != nil || status != 1 {
			collection.Close()
			return nil, fmt.Errorf("probe kernel file aggregate exporter: status=%d error=%v", status, probeErr)
		}
	}
	maps := collection.Maps
	loaded := &loadedAuditObjects{
		collection: collection, programs: collection.Programs, bashReturnProgram: profile.bashReturnProgram(),
	}
	loaded.objects.bpfMaps = bpfMaps{
		AllowedPids: maps["allowed_pids"], ConfigMap: maps["config_map"], Events: maps["events"],
		IoScratch: maps["io_scratch"], PendingExecs: maps["pending_execs"],
		PendingReads: maps["pending_reads"], PendingSyscalls: maps["pending_syscalls"],
		PendingWrites: maps["pending_writes"], ProcessContexts: maps["process_contexts"],
		SshSessions: maps["ssh_sessions"], SshShells: maps["ssh_shells"],
		SshInputCalls: maps["ssh_input_calls"], SshCommandScratch: maps["ssh_command_scratch"],
		Stats: maps["stats"], SyscallScratch: maps["syscall_scratch"],
	}
	for name, handle := range map[string]*ebpf.Map{
		"allowed_pids": loaded.objects.AllowedPids, "config_map": loaded.objects.ConfigMap,
		"events": loaded.objects.Events, "process_contexts": loaded.objects.ProcessContexts,
		"ssh_sessions": loaded.objects.SshSessions, "ssh_shells": loaded.objects.SshShells,
		"ssh_input_calls": loaded.objects.SshInputCalls, "ssh_command_scratch": loaded.objects.SshCommandScratch,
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
