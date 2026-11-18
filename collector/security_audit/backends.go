package securityaudit

// fileBackend identifies the kernel hook family selected after the trampoline capability probe.
type fileBackend uint8

const (
	fileBackendDisabled fileBackend = iota
	fileBackendTracing
	fileBackendKprobe
)

// String returns the stable value used by startup and error logs.
func (backend fileBackend) String() string {
	switch backend {
	case fileBackendTracing:
		return "fentry_fexit"
	case fileBackendKprobe:
		return "kprobe_kretprobe"
	default:
		return "disabled"
	}
}

// networkBackend identifies the inet_csk_accept ABI and attachment mechanism.
type networkBackend uint8

const (
	networkBackendDisabled networkBackend = iota
	networkBackendFexitV2
	networkBackendFexitV4
	networkBackendKretprobe
)

// String returns the stable value used by startup and error logs.
func (backend networkBackend) String() string {
	switch backend {
	case networkBackendFexitV2:
		return "fexit_v2"
	case networkBackendFexitV4:
		return "fexit_v4"
	case networkBackendKretprobe:
		return "kretprobe"
	default:
		return "disabled"
	}
}

// compatibilityProfile is the decision-complete result of kernel inspection. Program selection
// and attachment both consume the same profile so an unverified backend cannot be loaded by
// accident.
type compatibilityProfile struct {
	arch                string
	trampolineAvailable bool
	trampolineError     string
	fileBackend         fileBackend
	networkBackend      networkBackend
	inetABI             inetCSKAcceptABI
	bashBoundedLoop     bool
}

const (
	bashHelperReturnProgram  = "handle_bash_parse_return"
	bashBoundedReturnProgram = "handle_bash_parse_return_bounded"
)

// bashReturnProgram selects the Bash return probe for the kernel's loop capability.
func (profile compatibilityProfile) bashReturnProgram() string {
	if profile.bashBoundedLoop {
		return bashBoundedReturnProgram
	}
	return bashHelperReturnProgram
}

// chooseCompatibility is the policy seam exercised by the architecture/version matrix tests.
// Kernel probing supplies facts; this function alone decides which mutually exclusive programs
// may enter the final collection.
func chooseCompatibility(modules moduleSet, trampolineAvailable bool, inetABI inetCSKAcceptABI,
	fileTracingCompatible bool) compatibilityProfile {
	profile := compatibilityProfile{trampolineAvailable: trampolineAvailable, inetABI: inetABI}
	if modules.enabled(moduleFile) {
		if trampolineAvailable && fileTracingCompatible {
			profile.fileBackend = fileBackendTracing
		} else {
			profile.fileBackend = fileBackendKprobe
		}
	}
	if modules.enabled(moduleNetwork) {
		if trampolineAvailable {
			switch inetABI {
			case inetCSKAcceptV2:
				profile.networkBackend = networkBackendFexitV2
			case inetCSKAcceptV4:
				profile.networkBackend = networkBackendFexitV4
			default:
				profile.networkBackend = networkBackendKretprobe
			}
		} else {
			profile.networkBackend = networkBackendKretprobe
		}
	}
	return profile
}

// backendCandidates returns deterministic retry profiles. Preferred tracing is always first;
// network-only and file-only fallbacks are attempted before degrading both modules together.
func backendCandidates(preferred compatibilityProfile, modules moduleSet) []compatibilityProfile {
	candidates := []compatibilityProfile{preferred}
	canFallbackFile := modules.enabled(moduleFile) && preferred.fileBackend == fileBackendTracing
	canFallbackNetwork := modules.enabled(moduleNetwork) &&
		(preferred.networkBackend == networkBackendFexitV2 || preferred.networkBackend == networkBackendFexitV4)
	if canFallbackNetwork {
		candidate := preferred
		candidate.networkBackend = networkBackendKretprobe
		candidates = append(candidates, candidate)
	}
	if canFallbackFile {
		candidate := preferred
		candidate.fileBackend = fileBackendKprobe
		candidates = append(candidates, candidate)
	}
	if canFallbackFile && canFallbackNetwork {
		candidate := preferred
		candidate.fileBackend = fileBackendKprobe
		candidate.networkBackend = networkBackendKretprobe
		candidates = append(candidates, candidate)
	}
	return candidates
}
