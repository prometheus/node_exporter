package securityaudit

import (
	"bytes"
	"debug/dwarf"
	"debug/elf"
	"fmt"
	"strings"

	"golang.org/x/arch/arm64/arm64asm"
	"golang.org/x/arch/x86/x86asm"
)

type sshStructContract struct {
	size   int64
	fields map[string]int64
}

// validateABI verifies the layouts dereferenced by the existing BPF and userspace decoders.
func (index *sshDwarfIndex) validateABI(role, arch string) error {
	contracts := map[string]sshStructContract{}
	if role == "bash" {
		contracts = map[string]sshStructContract{
			"command":       {32, map[string]int64{"type": 0, "flags": 4, "line": 8, "redirects": 16, "value": 24}},
			"word_desc":     {16, map[string]int64{"word": 0, "flags": 8}},
			"word_list":     {16, map[string]int64{"next": 0, "word": 8}},
			"redirect":      {48, map[string]int64{"next": 0, "redirector": 8, "rflags": 16, "flags": 20, "instruction": 24, "redirectee": 32, "here_doc_eof": 40}},
			"for_com":       {32, map[string]int64{"flags": 0, "line": 4, "name": 8, "map_list": 16, "action": 24}},
			"select_com":    {32, map[string]int64{"flags": 0, "line": 4, "name": 8, "map_list": 16, "action": 24}},
			"case_com":      {24, map[string]int64{"flags": 0, "line": 4, "word": 8, "clauses": 16}},
			"pattern_list":  {32, map[string]int64{"next": 0, "patterns": 8, "action": 16, "flags": 24}},
			"while_com":     {24, map[string]int64{"flags": 0, "test": 8, "action": 16}},
			"if_com":        {32, map[string]int64{"flags": 0, "test": 8, "true_case": 16, "false_case": 24}},
			"simple_com":    {24, map[string]int64{"flags": 0, "line": 4, "words": 8, "redirects": 16}},
			"connection":    {32, map[string]int64{"ignore": 0, "first": 8, "second": 16, "connector": 24}},
			"function_def":  {32, map[string]int64{"flags": 0, "line": 4, "name": 8, "command": 16, "source_file": 24}},
			"group_com":     {16, map[string]int64{"ignore": 0, "command": 8}},
			"subshell_com":  {16, map[string]int64{"flags": 0, "line": 4, "command": 8}},
			"arith_com":     {16, map[string]int64{"flags": 0, "line": 4, "exp": 8}},
			"arith_for_com": {40, map[string]int64{"flags": 0, "line": 4, "init": 8, "test": 16, "step": 24, "action": 32}},
			"cond_com":      {40, map[string]int64{"flags": 0, "line": 4, "type": 8, "op": 16, "left": 24, "right": 32}},
			"coproc_com":    {24, map[string]int64{"flags": 0, "name": 8, "command": 16}},
		}
		for _, sequence := range []string{
			"cm_for cm_case cm_while cm_if cm_simple cm_select cm_connection cm_function_def cm_until cm_group cm_arith cm_cond cm_arith_for cm_subshell cm_coproc",
			"r_output_direction r_input_direction r_inputa_direction r_appending_to r_reading_until r_reading_string r_duplicating_input r_duplicating_output r_deblank_reading_until r_close_this r_err_and_out r_input_output r_output_force r_duplicating_input_word r_duplicating_output_word r_move_input r_move_output r_move_input_word r_move_output_word r_append_err_and_out",
		} {
			for value, name := range strings.Fields(sequence) {
				if got, ok := index.enums[name]; !ok || got != int64(value) {
					return fmt.Errorf("ABI enum unverified: %s", name)
				}
			}
		}
		for name, width := range map[string]int64{"interactive_shell": 4, "sourcelevel": 4, "global_command": 8} {
			typ := index.variableTypes[name]
			if typ == nil || typ.Size() != width {
				return fmt.Errorf("ABI variable type unverified: %s", name)
			}
		}
	} else {
		contracts["eprog"] = sshStructContract{56, map[string]int64{"flags": 0, "len": 4, "npats": 8, "nref": 12, "pats": 16, "prog": 24, "strs": 32, "shf": 40, "dump": 48}}
		if value, ok := index.enums["ENDINPUT"]; !ok || value != 37 {
			return fmt.Errorf("zsh token ABI unverified: ENDINPUT")
		}
		for name, width := range map[string]int64{"sourcelevel": 4, "errflag": 4} {
			typ := index.variableTypes[name]
			if typ == nil || typ.Size() != width {
				return fmt.Errorf("ABI variable type unverified: %s", name)
			}
		}
	}
	for name, contract := range contracts {
		definitions := index.structures[name]
		if len(definitions) == 0 {
			return fmt.Errorf("ABI type missing: %s", name)
		}
		for _, st := range definitions {
			if err := sshCheckStruct(st, contract); err != nil {
				return err
			}
		}
	}
	return nil
}

// sshCheckStruct rejects changed member offsets, bitfields, or size in an internal parser type.
func sshCheckStruct(st *dwarf.StructType, expected sshStructContract) error {
	if st.ByteSize != expected.size {
		return fmt.Errorf("ABI size mismatch: %s got=%d want=%d", st.StructName, st.ByteSize, expected.size)
	}
	for name, offset := range expected.fields {
		found := false
		for _, field := range st.Field {
			if field.Name == name {
				found = field.ByteOffset == offset && field.BitSize == 0
				break
			}
		}
		if !found {
			return fmt.Errorf("ABI member mismatch: %s.%s", st.StructName, name)
		}
	}
	return nil
}

// sshUniqueCallReturn decodes real instruction boundaries and accepts exactly one direct parser call.
func sshUniqueCallReturn(file *elf.File, caller sshAutoSymbol, callee uint64) (uint64, error) {
	if caller.address == 0 || caller.size == 0 || caller.size > 4<<20 {
		return 0, fmt.Errorf("caller code range unavailable or too large")
	}
	var code []byte
	for _, segment := range file.Progs {
		if segment.Type != elf.PT_LOAD || segment.Flags&elf.PF_X == 0 || caller.address < segment.Vaddr {
			continue
		}
		delta := caller.address - segment.Vaddr
		if delta > segment.Filesz || caller.size > segment.Filesz-delta {
			continue
		}
		code = make([]byte, caller.size)
		if _, err := segment.ReadAt(code, int64(delta)); err != nil {
			return 0, err
		}
		break
	}
	if len(code) == 0 {
		return 0, fmt.Errorf("caller is outside executable segments")
	}
	return sshDecodeCallReturn(file.Machine, caller.address, code, callee)
}

// sshDecodeCallReturn performs architecture-specific decoding without invoking host tools.
func sshDecodeCallReturn(machine elf.Machine, start uint64, code []byte, callee uint64) (uint64, error) {
	var result uint64
	count := 0
	for offset := 0; offset < len(code); {
		pc := start + uint64(offset)
		length := 0
		switch machine {
		case elf.EM_X86_64:
			// x/arch v0.11 predates CET ENDBR64. It is a four-byte landing pad, not a call.
			if bytes.HasPrefix(code[offset:], []byte{0xf3, 0x0f, 0x1e, 0xfa}) {
				offset += 4
				continue
			}
			inst, err := x86asm.Decode(code[offset:], 64)
			if err != nil || inst.Len == 0 {
				return 0, fmt.Errorf("cannot decode x86 instruction at 0x%x", pc)
			}
			length = inst.Len
			if relative, ok := inst.Args[0].(x86asm.Rel); ok && inst.Op == x86asm.CALL && uint64(int64(pc)+int64(length)+int64(relative)) == callee {
				result = pc + uint64(length)
				count++
			}
		case elf.EM_AARCH64:
			if len(code)-offset < 4 {
				return 0, fmt.Errorf("truncated ARM64 instruction")
			}
			inst, err := arm64asm.Decode(code[offset : offset+4])
			if err != nil {
				return 0, fmt.Errorf("cannot decode ARM64 instruction at 0x%x", pc)
			}
			length = 4
			if relative, ok := inst.Args[0].(arm64asm.PCRel); ok && inst.Op == arm64asm.BL && uint64(int64(pc)+int64(relative)) == callee {
				result = pc + 4
				count++
			}
		default:
			return 0, fmt.Errorf("unsupported instruction architecture")
		}
		offset += length
	}
	if count != 1 {
		return 0, fmt.Errorf("parser direct call count=%d, want exactly one", count)
	}
	return result, nil
}
