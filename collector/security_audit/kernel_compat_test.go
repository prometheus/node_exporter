package securityaudit

import (
	"reflect"
	"strings"
	"testing"

	"github.com/cilium/ebpf/btf"
)

// TestModuleBTFFunctionNames verifies compatibility checks are scoped to enabled modules.
func TestModuleBTFFunctionNames(t *testing.T) {
	tracing := compatibilityProfile{fileBackend: fileBackendTracing, networkBackend: networkBackendFexitV2}
	if got := moduleProc.btfFunctionNames(tracing); len(got) != 0 {
		t.Fatalf("proc BTF functions = %v, want none", got)
	}
	if got := moduleNetwork.btfFunctionNames(tracing); !reflect.DeepEqual(got, []string{"inet_csk_accept"}) {
		t.Fatalf("network BTF functions = %v", got)
	}
	fileFunctions := moduleFile.btfFunctionNames(tracing)
	if len(fileFunctions) != 11 || fileFunctions[0] != "do_filp_open" || fileFunctions[10] != "vfs_writev" {
		t.Fatalf("file BTF functions = %v", fileFunctions)
	}
	fallback := compatibilityProfile{fileBackend: fileBackendKprobe, networkBackend: networkBackendKretprobe}
	if got := (moduleFile | moduleNetwork).btfFunctionNames(fallback); len(got) != 0 {
		t.Fatalf("fallback BTF function requirements = %v, want none", got)
	}
}

// TestKernelVersionGate verifies the strict Linux 5.10 minimum.
func TestKernelVersionGate(t *testing.T) {
	tests := []struct {
		release   string
		supported bool
	}{
		{"5.9.18", false},
		{"5.10.0", true},
		{"5.15.0-1092-azure", true},
		{"6.9.12", true},
		{"6.10.0", true},
		{"6.10.8-200.fc40", true},
		{"6.12-rc1", true},
		{"7.0.0", true},
	}
	for _, test := range tests {
		version, err := parseKernelVersion(test.release)
		if err != nil {
			t.Fatalf("parseKernelVersion(%q) error = %v", test.release, err)
		}
		if got := version.supported(); got != test.supported {
			t.Errorf("version %q supported = %v, want %v", test.release, got, test.supported)
		}
	}
	if _, err := parseKernelVersion("not-a-version"); err == nil {
		t.Fatal("parseKernelVersion() accepted malformed release")
	}
}

// TestClassifyInetCSKAccept verifies both supported upstream BTF signatures.
func TestClassifyInetCSKAccept(t *testing.T) {
	sockPointer := &btf.Pointer{Target: &btf.Struct{Name: "sock"}}
	argumentPointer := &btf.Pointer{Target: &btf.Struct{Name: "proto_accept_arg"}}
	integer := &btf.Int{Name: "int", Size: 4, Encoding: btf.Signed}
	function := &btf.Func{
		Name: "inet_csk_accept",
		Type: &btf.FuncProto{
			Return: sockPointer,
			Params: []btf.FuncParam{{Name: "sk", Type: sockPointer}, {Name: "arg", Type: argumentPointer}},
		},
	}
	if abi, err := classifyInetCSKAccept(function); err != nil || abi != inetCSKAcceptV2 {
		t.Fatalf("classifyInetCSKAccept(v2) = %v, %v", abi, err)
	}

	function.Type.(*btf.FuncProto).Params = []btf.FuncParam{
		{Name: "sk", Type: sockPointer}, {Name: "flags", Type: integer},
		{Name: "err", Type: &btf.Pointer{Target: integer}}, {Name: "kern", Type: integer},
	}
	if abi, err := classifyInetCSKAccept(function); err != nil || abi != inetCSKAcceptV4 {
		t.Fatalf("classifyInetCSKAccept(v4) = %v, %v", abi, err)
	}

	function.Type.(*btf.FuncProto).Params = function.Type.(*btf.FuncProto).Params[:3]
	if _, err := classifyInetCSKAccept(function); err == nil || !strings.Contains(err.Error(), "actual_params=3") {
		t.Fatalf("classifyInetCSKAccept() error = %v, want parameter mismatch", err)
	}
}

// TestValidateAuditFunction verifies pointer and integer signature requirements for file hooks.
func TestValidateAuditFunction(t *testing.T) {
	filePointer := &btf.Pointer{Target: &btf.Struct{Name: "file"}}
	integer := &btf.Int{Name: "int", Size: 4, Encoding: btf.Signed}
	function := &btf.Func{Name: "vfs_read", Type: &btf.FuncProto{Return: integer,
		Params: []btf.FuncParam{{Name: "file", Type: filePointer}, {Name: "buffer", Type: filePointer},
			{Name: "count", Type: integer}, {Name: "position", Type: filePointer}}}}
	expected := auditFunctionSignature{name: "vfs_read", parameterCount: 4, firstParamPointer: "file"}
	if err := validateAuditFunction(function, expected); err != nil {
		t.Fatalf("validateAuditFunction() error = %v", err)
	}
	function.Type.(*btf.FuncProto).Params = function.Type.(*btf.FuncProto).Params[:3]
	if err := validateAuditFunction(function, expected); err == nil || !strings.Contains(err.Error(), "actual_params=3") {
		t.Fatalf("validateAuditFunction() error = %v, want parameter mismatch", err)
	}
}
