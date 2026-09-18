//go:build linux && (amd64 || arm64)

package securityaudit

import (
	"fmt"

	"github.com/cilium/ebpf"
	"github.com/cilium/ebpf/btf"
	"github.com/cilium/ebpf/link"
)

// probeTrampoline loads and attaches a side-effect-free fentry program. Version and architecture
// checks cannot account for vendor backports, BPF JIT configuration, lockdown, or target-specific
// attach restrictions, so an actual attach is the only authoritative capability test.
func probeTrampoline(kernelTypes *btf.Spec) error {
	spec, err := loadBpf()
	if err != nil {
		return fmt.Errorf("load probe object: %w", err)
	}
	programSpec := spec.Programs["probe_trampoline"]
	if programSpec == nil {
		return fmt.Errorf("probe object missing probe_trampoline")
	}
	program, err := ebpf.NewProgramWithOptions(programSpec, ebpf.ProgramOptions{KernelTypes: kernelTypes})
	if err != nil {
		return fmt.Errorf("load fentry probe: %w", err)
	}
	defer program.Close()
	attached, err := link.AttachTracing(link.TracingOptions{Program: program})
	if err != nil {
		return fmt.Errorf("attach fentry probe: %w", err)
	}
	return attached.Close()
}

// selectCompatibility chooses one complete backend per enabled module. A failed preferred tracing
// probe is not fatal because the compatibility collector has an explicit kprobe implementation;
// failures in that selected fallback remain fatal during collection load or attachment.
func selectCompatibility(kernel inspectedKernel, modules moduleSet) compatibilityProfile {
	trampolineAvailable := false
	trampolineError := ""
	if modules.enabled(moduleFile) || modules.enabled(moduleNetwork) {
		if err := probeTrampoline(kernel.types); err != nil {
			trampolineError = err.Error()
		} else {
			trampolineAvailable = true
		}
	}

	fileTracingCompatible := false
	if modules.enabled(moduleFile) && trampolineAvailable {
		// File signatures may differ in vendor kernels even when trampolines work. Treat an ABI
		// mismatch as a reason to select the signature-independent kprobe backend.
		fileTracingCompatible = validateAuditFunctionSignatures(kernel.types, modules) == nil
	}
	profile := chooseCompatibility(modules, trampolineAvailable, kernel.inetABI, fileTracingCompatible)
	profile.arch = kernel.arch
	profile.trampolineError = trampolineError
	return profile
}
