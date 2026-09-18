package securityaudit

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/cilium/ebpf/btf"
)

const (
	minimumKernelMajor = 5
	minimumKernelMinor = 10
)

// kernelVersion is the major/minor baseline; attach capabilities are probed separately.
type kernelVersion struct {
	major int
	minor int
}

// parseKernelVersion accepts normal distro release strings such as 6.10.8-200.fc40.
func parseKernelVersion(release string) (kernelVersion, error) {
	parts := strings.SplitN(strings.TrimSpace(release), ".", 3)
	if len(parts) < 2 {
		return kernelVersion{}, fmt.Errorf("cannot parse kernel release %q", release)
	}
	major, err := strconv.Atoi(parts[0])
	if err != nil || major < 0 {
		return kernelVersion{}, fmt.Errorf("cannot parse kernel release %q", release)
	}
	minorText := parts[1]
	minorEnd := 0
	for minorEnd < len(minorText) && minorText[minorEnd] >= '0' && minorText[minorEnd] <= '9' {
		minorEnd++
	}
	if minorEnd == 0 {
		return kernelVersion{}, fmt.Errorf("cannot parse kernel release %q", release)
	}
	minor, err := strconv.Atoi(minorText[:minorEnd])
	if err != nil {
		return kernelVersion{}, fmt.Errorf("cannot parse kernel release %q", release)
	}
	return kernelVersion{major: major, minor: minor}, nil
}

// supported reports whether the release meets the compatibility collector's Linux 5.10 baseline.
func (version kernelVersion) supported() bool {
	return version.major > minimumKernelMajor ||
		(version.major == minimumKernelMajor && version.minor >= minimumKernelMinor)
}

type inetCSKAcceptABI uint8

const (
	inetCSKAcceptUnknown inetCSKAcceptABI = iota
	inetCSKAcceptV2
	inetCSKAcceptV4
)

// classifyInetCSKAccept verifies the two upstream ABIs supported by the compatibility collector.
// A separate BPF fexit program is required for each parameter count because the return value is
// appended after the declared kernel arguments in the tracing context.
func classifyInetCSKAccept(function *btf.Func) (inetCSKAcceptABI, error) {
	prototype, ok := function.Type.(*btf.FuncProto)
	if !ok {
		return inetCSKAcceptUnknown, fmt.Errorf("function=inet_csk_accept unexpected_btf_type=%T", function.Type)
	}
	if !pointerTargetsName(prototype.Return, "sock") {
		return inetCSKAcceptUnknown, fmt.Errorf("function=inet_csk_accept expected_return=struct_sock_pointer actual=%T", prototype.Return)
	}
	if len(prototype.Params) == 0 {
		return inetCSKAcceptUnknown, fmt.Errorf("function=inet_csk_accept expected_params=2_or_4 actual_params=0")
	}
	if !pointerTargetsName(prototype.Params[0].Type, "sock") {
		return inetCSKAcceptUnknown, fmt.Errorf("function=inet_csk_accept parameter=0 expected=struct_sock_pointer")
	}
	switch len(prototype.Params) {
	case 2:
		if !pointerTargetsName(prototype.Params[1].Type, "proto_accept_arg") {
			return inetCSKAcceptUnknown, fmt.Errorf("function=inet_csk_accept parameter=1 expected=struct_proto_accept_arg_pointer")
		}
		return inetCSKAcceptV2, nil
	case 4:
		if !integerType(prototype.Params[1].Type) || !pointerTargetsInteger(prototype.Params[2].Type) ||
			!integerType(prototype.Params[3].Type) {
			return inetCSKAcceptUnknown, fmt.Errorf("function=inet_csk_accept expected_legacy_signature=struct_sock,int,int_pointer,bool")
		}
		return inetCSKAcceptV4, nil
	default:
		return inetCSKAcceptUnknown, fmt.Errorf("function=inet_csk_accept expected_params=2_or_4 actual_params=%d", len(prototype.Params))
	}
}

// integerType accepts typedefs and qualifiers around integer-like BTF parameters, including bool.
func integerType(typ btf.Type) bool {
	_, ok := btf.UnderlyingType(typ).(*btf.Int)
	return ok
}

// pointerTargetsInteger verifies the legacy int *err parameter without relying on typedef spelling.
func pointerTargetsInteger(typ btf.Type) bool {
	pointer, ok := btf.UnderlyingType(typ).(*btf.Pointer)
	return ok && integerType(pointer.Target)
}

type auditFunctionSignature struct {
	name               string
	parameterCount     int
	returnPointer      string
	firstParamPointer  string
	secondParamPointer string
	thirdParamPointer  string
}

// validateAuditFunctionSignatures enforces only the BTF ABIs owned by enabled modules.
func validateAuditFunctionSignatures(spec *btf.Spec, modules moduleSet) error {
	if !modules.enabled(moduleFile) {
		return nil
	}
	signatures := []auditFunctionSignature{
		{name: "do_filp_open", parameterCount: 3, returnPointer: "file",
			secondParamPointer: "filename", thirdParamPointer: "open_flags"},
		{name: "filp_close", parameterCount: 2, firstParamPointer: "file"},
		{name: "security_file_open", parameterCount: 1, firstParamPointer: "file"},
		{name: "security_file_permission", parameterCount: 2, firstParamPointer: "file"},
		{name: "rw_verify_area", parameterCount: 4, secondParamPointer: "file"},
		{name: "vfs_read", parameterCount: 4, firstParamPointer: "file"},
		{name: "vfs_write", parameterCount: 4, firstParamPointer: "file"},
		{name: "vfs_iter_read", parameterCount: 4, firstParamPointer: "file"},
		{name: "vfs_iter_write", parameterCount: 4, firstParamPointer: "file"},
		{name: "vfs_readv", parameterCount: 5, firstParamPointer: "file"},
		{name: "vfs_writev", parameterCount: 5, firstParamPointer: "file"},
	}
	for _, signature := range signatures {
		var function *btf.Func
		if err := spec.TypeByName(signature.name, &function); err != nil {
			return fmt.Errorf("function=%s error=%q", signature.name, err)
		}
		if err := validateAuditFunction(function, signature); err != nil {
			return err
		}
	}
	return nil
}

// validateAuditFunction checks the attach-critical shape without depending on typedef spelling.
func validateAuditFunction(function *btf.Func, expected auditFunctionSignature) error {
	prototype, ok := function.Type.(*btf.FuncProto)
	if !ok {
		return fmt.Errorf("function=%s unexpected_btf_type=%T", expected.name, function.Type)
	}
	if len(prototype.Params) != expected.parameterCount {
		return fmt.Errorf("function=%s expected_params=%d actual_params=%d", expected.name,
			expected.parameterCount, len(prototype.Params))
	}
	if expected.returnPointer != "" {
		if !pointerTargetsName(prototype.Return, expected.returnPointer) {
			return fmt.Errorf("function=%s expected_return=struct_%s_pointer", expected.name, expected.returnPointer)
		}
	} else if _, ok := btf.UnderlyingType(prototype.Return).(*btf.Int); !ok {
		return fmt.Errorf("function=%s expected_return=integer", expected.name)
	}
	if expected.firstParamPointer != "" &&
		!pointerTargetsName(prototype.Params[0].Type, expected.firstParamPointer) {
		return fmt.Errorf("function=%s parameter=0 expected=struct_%s_pointer", expected.name,
			expected.firstParamPointer)
	}
	if expected.secondParamPointer != "" &&
		!pointerTargetsName(prototype.Params[1].Type, expected.secondParamPointer) {
		return fmt.Errorf("function=%s parameter=1 expected=struct_%s_pointer", expected.name,
			expected.secondParamPointer)
	}
	if expected.thirdParamPointer != "" &&
		!pointerTargetsName(prototype.Params[2].Type, expected.thirdParamPointer) {
		return fmt.Errorf("function=%s parameter=2 expected=struct_%s_pointer", expected.name,
			expected.thirdParamPointer)
	}
	return nil
}

// pointerTargetsName unwraps qualifiers and checks the pointed-to BTF type name.
func pointerTargetsName(typ btf.Type, expected string) bool {
	pointer, ok := btf.UnderlyingType(typ).(*btf.Pointer)
	if !ok {
		return false
	}
	target := btf.UnderlyingType(pointer.Target)
	return target.TypeName() == expected
}
