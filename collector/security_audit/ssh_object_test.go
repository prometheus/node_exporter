package securityaudit

import (
	"encoding/binary"
	"slices"
	"testing"

	"github.com/cilium/ebpf"
	"github.com/cilium/ebpf/asm"
	"github.com/cilium/ebpf/btf"
)

// TestSSHObjectsForBothArchitectures validates the embedded ELF ABI without loading a Linux program.
func TestSSHObjectsForBothArchitectures(t *testing.T) {
	for _, path := range []string{"bpf_x86_bpfel.o", "bpf_arm64_bpfel.o"} {
		t.Run(path, func(t *testing.T) {
			spec, err := ebpf.LoadCollectionSpec(path)
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"handle_ssh_connection", "handle_ssh_child", "handle_ssh_user", "handle_bash_parse_return", "handle_zsh_parse_return"} {
				program := spec.Programs[name]
				if program == nil || program.Type != ebpf.Kprobe {
					t.Fatalf("missing uprobe program %s", name)
				}
			}
			helper := spec.Programs[bashHelperReturnProgram]
			bounded := spec.Programs[bashBoundedReturnProgram]
			if bounded == nil || bounded.Type != ebpf.Kprobe {
				t.Fatal("missing bounded-loop Bash uretprobe")
			}
			callsLoop := func(ins asm.Instruction) bool {
				return ins.IsBuiltinCall() && asm.BuiltinFunc(ins.Constant) == asm.FnLoop
			}
			if !slices.ContainsFunc(helper.Instructions, callsLoop) || slices.ContainsFunc(bounded.Instructions, callsLoop) {
				t.Fatal("bpf_loop must be reachable only from the helper uretprobe")
			}
			if !slices.ContainsFunc(bounded.Instructions, func(ins asm.Instruction) bool {
				return ins.IsFunctionCall() && ins.Reference() == "bash_ast_bounded_step"
			}) {
				t.Fatal("bounded loop must call the independently verified step")
			}
			var step *btf.Func
			if err := spec.Types.TypeByName("bash_ast_bounded_step", &step); err != nil {
				t.Fatal(err)
			}
			if step.Linkage != btf.GlobalFunc {
				t.Fatal("bounded step must have global BTF linkage for independent verification")
			}
			for _, name := range []string{"ssh_pending_reads", "ssh_pending_writes", "ssh_read_scratch"} {
				if spec.Maps[name] != nil {
					t.Fatalf("obsolete PTY map %s", name)
				}
			}
			for name, want := range map[string]int{"ssh_session": binary.Size(wireSSHSession{}), "ssh_command_event": binary.Size(wireSSHCommandPrefix{}) + 4096, "runtime_config": 56} {
				var wireType *btf.Struct
				if err := spec.Types.TypeByName(name, &wireType); err != nil {
					t.Fatal(err)
				}
				if int(wireType.Size) != want {
					t.Fatalf("%s size=%d expected=%d", name, wireType.Size, want)
				}
			}
			if spec.Maps["stats"].MaxEntries != 21 {
				t.Fatal("SSH health counters do not match object")
			}
		})
	}
}
