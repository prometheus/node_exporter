package securityaudit

import (
	"crypto/sha256"
	"debug/dwarf"
	"debug/elf"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// SSHProfileConfig is the portable, build-ID-specific offline profile format.
type SSHProfileConfig = sshProfileConfig

// SSHProfileCheck records discovery evidence separately from the profile selected for use.
type SSHProfileCheck struct {
	CheckedAt      time.Time         `json:"checkedAt"`
	Path           string            `json:"path"`
	ProgramType    string            `json:"programType"`
	Arch           string            `json:"arch,omitempty"`
	BuildID        string            `json:"buildId,omitempty"`
	DebugSources   []string          `json:"debugSources"`
	AutoStatus     string            `json:"autoStatus"`
	AutoError      string            `json:"autoError,omitempty"`
	OfflineError   string            `json:"offlineError,omitempty"`
	SelectedSource string            `json:"selectedSource"`
	Profile        *sshProfileConfig `json:"profile,omitempty"`
	SourceEvidence map[string]string `json:"sourceEvidence,omitempty"`
}

type sshAutoSymbol struct{ address, size uint64 }
type sshDwarfIndex struct {
	symbols        map[string]sshAutoSymbol
	structures     map[string][]*dwarf.StructType
	enums          map[string]int64
	variableTypes  map[string]dwarf.Type
	loopParameters []sshDwarfParameter
}

// DiscoverSSHProfile resolves a single actual ELF without executing it or accessing the network.
// sourceDir is optional evidence for maintenance workflows; it never substitutes unproven addresses.
func DiscoverSSHProfile(path, programType, debugFile, sourceDir string) SSHProfileCheck {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		resolved = path
	}
	return discoverSSHProfile(path, resolved, programType, debugFile, sourceDir)
}

// discoverSSHProfile requires complete addresses and a compatible DWARF ABI before returning success.
func discoverSSHProfile(path, debugPath, role, explicitDebug, sourceDir string) (check SSHProfileCheck) {
	check = SSHProfileCheck{CheckedAt: time.Now().UTC(), Path: debugPath, ProgramType: role,
		AutoStatus: "failed", SelectedSource: "unavailable", DebugSources: []string{}}
	if sourceDir != "" {
		info, err := os.Stat(sourceDir)
		if err != nil || !info.IsDir() {
			check.AutoError = "source-dir is not a readable directory"
			return
		}
		check.SourceEvidence = map[string]string{}
		for _, name := range []string{"command.h", "Src/zsh.h", "Src/parse.c", "Src/init.c"} {
			if content, err := os.ReadFile(filepath.Join(sourceDir, name)); err == nil {
				checksum := sha256.Sum256(content)
				check.SourceEvidence[name] = hex.EncodeToString(checksum[:])
			}
		}
	}
	defer func() {
		if check.AutoError != "" {
			check.AutoStatus = "failed"
		}
	}()
	if role != "bash" && role != "zsh" {
		check.AutoError = "unsupported programType"
		return
	}
	sources, err := openSSHELFSources(path, debugPath, explicitDebug)
	if err != nil {
		check.AutoError = err.Error()
		return
	}
	defer sources.Close()
	file := sources.executable
	check.BuildID = hex.EncodeToString(sshELFBuildID(file))
	check.Arch = "amd64"
	if file.Machine == elf.EM_AARCH64 {
		check.Arch = "arm64"
	}
	if check.BuildID == "" {
		check.AutoError = "missing GNU build ID"
		return
	}
	index := sshDwarfIndex{symbols: map[string]sshAutoSymbol{}, structures: map[string][]*dwarf.StructType{},
		enums: map[string]int64{}, variableTypes: map[string]dwarf.Type{}}
	// Symbols locate code even when an optimizer emits discontiguous DWARF ranges.
	for i, source := range sources.files {
		for _, read := range []func() ([]elf.Symbol, error){source.Symbols, source.DynamicSymbols} {
			symbols, err := read()
			if err != nil && err != elf.ErrNoSymbols {
				check.AutoError = err.Error()
				return
			}
			for _, symbol := range symbols {
				if symbol.Section == elf.SHN_UNDEF || symbol.Value == 0 || (elf.ST_TYPE(symbol.Info) != elf.STT_FUNC && elf.ST_TYPE(symbol.Info) != elf.STT_OBJECT) {
					continue
				}
				if err := index.addSymbol(symbol.Name, symbol.Value, symbol.Size); err != nil {
					check.AutoError = err.Error()
					return
				}
			}
		}
		data, err := source.DWARF()
		if err != nil {
			continue
		}
		check.DebugSources = append(check.DebugSources, sources.paths[i])
		if err := index.read(data, source); err != nil {
			check.AutoError = err.Error()
			return
		}
	}
	if len(check.DebugSources) == 0 {
		check.AutoError = "DWARF debug information unavailable"
		return
	}
	offsets := map[string]uint64{}
	entry, caller := "read_command", "reader_loop"
	variables := map[string]string{"interactiveShell": "interactive_shell", "sourceLevel": "sourcelevel", "globalCommand": "global_command"}
	entryKey, callerKey := "readCommand", "readerLoopReturn"
	if role == "zsh" {
		entry, caller, entryKey, callerKey = "parse_event", "loop", "parseEvent", "loopReturn"
		variables = map[string]string{"sourceLevel": "sourcelevel", "errFlag": "errflag", "interactiveOption": "opts"}
	}
	for key, name := range variables {
		symbol := index.symbols[name]
		if symbol.address == 0 {
			check.AutoError = "variable_missing=" + name
			return
		}
		offsets[key] = symbol.address
	}
	if role == "zsh" {
		opts, ok := index.variableTypes["opts"].(*dwarf.ArrayType)
		interactive, found := index.enums["INTERACTIVE"]
		if !ok || !found || interactive < 0 || interactive >= opts.Count || opts.Type.Size() != 1 {
			check.AutoError = "opts[INTERACTIVE] index/type unverified"
			return
		}
		offsets["interactiveOption"] += uint64(interactive)
	}
	if index.symbols[entry].address == 0 {
		check.AutoError = "function_missing=" + entry
		return
	}
	offsets[entryKey] = index.symbols[entry].address
	returnPC, err := sshUniqueCallReturn(file, index.symbols[caller], offsets[entryKey])
	if err != nil {
		check.AutoError = caller + ": " + err.Error()
		return
	}
	if err := index.validateABI(role, check.Arch); err != nil {
		check.AutoError = err.Error()
		return
	}
	if role == "zsh" && check.Arch == "arm64" {
		verified := false
		for _, parameter := range index.loopParameters {
			if parameter.registerAt(returnPC-4, 22) {
				verified = true
			}
		}
		if !verified {
			check.AutoError = "zsh ARM64 loop(toplevel) x22 location unverified"
			return
		}
	}
	offsets[callerKey] = returnPC
	config := sshProfileConfig{ProgramType: role, Arch: check.Arch, BuildID: check.BuildID,
		ParserABI: sshProfileLayouts[role].abi, AddressType: "elf_vaddr", Offsets: map[string]string{}}
	for key, address := range offsets {
		config.Offsets[key] = fmt.Sprintf("0x%x", address)
	}
	profile, err := config.validate()
	if err == nil {
		err = validateSSHProfileAddresses(file, profile)
	}
	if err != nil {
		check.AutoError = err.Error()
		return
	}
	check.Profile, check.AutoStatus, check.SelectedSource = &config, "success", "automatic"
	return
}

// addSymbol rejects conflicting definitions rather than relying on section iteration order.
func (index *sshDwarfIndex) addSymbol(name string, address, size uint64) error {
	// Only parser-related symbols are relevant; unrelated local static names often repeat.
	switch name {
	case "read_command", "reader_loop", "parse_event", "loop", "interactive_shell", "sourcelevel", "global_command", "opts", "errflag":
	default:
		return nil
	}
	old := index.symbols[name]
	if old.address != 0 && old.address != address {
		return fmt.Errorf("ambiguous_symbol=%s", name)
	}
	if old.size > size {
		size = old.size
	}
	index.symbols[name] = sshAutoSymbol{address, size}
	return nil
}

// sshDwarfAttr follows specification/abstract-origin references with a bounded recursion depth.
func sshDwarfAttr(data *dwarf.Data, entry *dwarf.Entry, attr dwarf.Attr, depth int) any {
	if value := entry.Val(attr); value != nil {
		return value
	}
	if depth >= 8 {
		return nil
	}
	for _, ref := range []dwarf.Attr{dwarf.AttrSpecification, dwarf.AttrAbstractOrigin} {
		if offset, ok := entry.Val(ref).(dwarf.Offset); ok {
			reader := data.Reader()
			reader.Seek(offset)
			if parent, err := reader.Next(); err == nil && parent != nil {
				if value := sshDwarfAttr(data, parent, attr, depth+1); value != nil {
					return value
				}
			}
		}
	}
	return nil
}

// read indexes concrete variable locations, parser types and enum values, never executing DWARF expressions.
func (index *sshDwarfIndex) read(data *dwarf.Data, file *elf.File) error {
	var parents []string
	var base, addrBase uint64
	var version uint16
	reader := data.Reader()
	for {
		entry, err := reader.Next()
		if err != nil {
			return fmt.Errorf("read DWARF: %w", err)
		}
		if entry == nil {
			break
		}
		if entry.Tag == 0 {
			if len(parents) > 0 {
				parents = parents[:len(parents)-1]
			}
			continue
		}
		name, _ := sshDwarfAttr(data, entry, dwarf.AttrName, 0).(string)
		parent := ""
		if len(parents) > 0 {
			parent = parents[len(parents)-1]
		}
		if entry.Children {
			parents = append(parents, name)
		}
		if entry.Tag == dwarf.TagCompileUnit {
			base, _ = entry.Val(dwarf.AttrLowpc).(uint64)
			if value, ok := entry.Val(dwarf.AttrAddrBase).(int64); ok {
				addrBase = uint64(value)
			} else {
				addrBase = 0
			}
			version = sshDwarfVersion(file, entry.Offset)
		}
		if entry.Tag == dwarf.TagFormalParameter && parent == "loop" && name == "toplevel" {
			index.loopParameters = append(index.loopParameters, sshDwarfParameter{file, entry.Val(dwarf.AttrLocation), base, addrBase, version})
		}
		switch entry.Tag {
		case dwarf.TagStructType:
			if entry.Val(dwarf.AttrDeclaration) == true {
				continue
			}
			if typ, err := data.Type(entry.Offset); err == nil {
				if st, ok := typ.(*dwarf.StructType); ok {
					index.structures[st.StructName] = append(index.structures[st.StructName], st)
				}
			}
		case dwarf.TagEnumerationType:
			typ, err := data.Type(entry.Offset)
			if err != nil {
				return err
			}
			if enumeration, ok := typ.(*dwarf.EnumType); ok {
				for _, item := range enumeration.Val {
					if !strings.HasPrefix(item.Name, "cm_") && !strings.HasPrefix(item.Name, "r_") && item.Name != "INTERACTIVE" && item.Name != "ENDINPUT" {
						continue
					}
					if previous, ok := index.enums[item.Name]; ok && previous != item.Val {
						return fmt.Errorf("ambiguous_enum=%s", item.Name)
					}
					index.enums[item.Name] = item.Val
				}
			}
		case dwarf.TagVariable:
			switch name {
			case "interactive_shell", "sourcelevel", "global_command", "opts", "errflag":
			default:
				continue
			}
			expression, _ := entry.Val(dwarf.AttrLocation).([]byte)
			// DW_OP_addr on the supported ELF64 little-endian targets is an absolute ELF address.
			if len(expression) != 9 || expression[0] != 3 {
				continue
			}
			address := uint64(0)
			for i := 8; i >= 1; i-- {
				address = address<<8 | uint64(expression[i])
			}
			if err := index.addSymbol(name, address, 0); err != nil {
				return err
			}
			if offset, ok := sshDwarfAttr(data, entry, dwarf.AttrType, 0).(dwarf.Offset); ok {
				if typ, err := data.Type(offset); err == nil {
					index.variableTypes[name] = sshUnderlyingType(typ)
				}
			}
		case dwarf.TagSubprogram:
			switch name {
			case "read_command", "reader_loop", "parse_event", "loop":
			default:
				continue
			}
			if convention := entry.Val(dwarf.AttrCalling); convention != nil && convention != int64(1) {
				return fmt.Errorf("unsupported calling convention for %s", name)
			}
			ranges, err := data.Ranges(entry)
			if err == nil && len(ranges) == 1 && ranges[0][1] > ranges[0][0] {
				if err := index.addSymbol(name, ranges[0][0], ranges[0][1]-ranges[0][0]); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// sshUnderlyingType unwraps typedef and const/volatile wrappers used by C debug information.
func sshUnderlyingType(typ dwarf.Type) dwarf.Type {
	for i := 0; i < 32; i++ {
		switch t := typ.(type) {
		case *dwarf.TypedefType:
			typ = t.Type
		case *dwarf.QualType:
			typ = t.Type
		default:
			return typ
		}
	}
	return typ
}

// validateSSHProfileAddresses checks all addresses against the actual executable's load segments.
func validateSSHProfileAddresses(file *elf.File, profile *sshProfile) error {
	layout := sshProfileLayouts[profile.key.programType]
	for _, key := range layout.functions {
		if _, err := sshELFCodeOffset(file, profile.offsets[key]); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
	}
	if layout.caller != "" {
		if _, err := sshELFCodeOffset(file, profile.offsets[layout.caller]); err != nil {
			return err
		}
	}
	for key, width := range layout.variables {
		if err := validateSSHVariable(file, profile.offsets[key], width); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
	}
	return nil
}

// sshProfileConfigFor serializes only a complete selected build, preserving the existing wire format.
func sshProfileConfigFor(profile *sshProfile) *sshProfileConfig {
	if profile == nil {
		return nil
	}
	config := &sshProfileConfig{ProgramType: profile.key.programType, Arch: profile.key.arch, BuildID: profile.key.buildID,
		ParserABI: profile.parserABI, AddressType: "elf_vaddr", Offsets: map[string]string{}}
	for key, address := range profile.offsets {
		config.Offsets[key] = fmt.Sprintf("0x%x", address)
	}
	return config
}
