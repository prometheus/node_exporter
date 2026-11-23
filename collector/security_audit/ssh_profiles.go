package securityaudit

import (
	"bytes"
	"debug/elf"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"strconv"
	"strings"
)

const sshProfilesFile = "ebpfConfig.json"

type sshProfileKey struct {
	programType, arch, buildID string
}

type sshProfile struct {
	key       sshProfileKey
	parserABI string
	offsets   map[string]uint64
}

type sshProfiles map[sshProfileKey]*sshProfile

type sshProfileConfig struct {
	ProgramType string            `json:"programType"`
	Arch        string            `json:"arch"`
	BuildID     string            `json:"buildId"`
	ParserABI   string            `json:"parserAbi"`
	AddressType string            `json:"addressType"`
	Offsets     map[string]string `json:"offsets"`
}

type sshProfileLayout struct {
	abi       string
	functions map[string]string // ELF symbol name to configuration field.
	variables map[string]uint64 // Configuration field to readable byte width.
	caller    string
}

// These layouts describe supported parser ABIs; individual build addresses live in configuration.
var sshProfileLayouts = map[string]sshProfileLayout{
	"bash": {
		abi: "bash_lp64_v1", caller: "readerLoopReturn",
		functions: map[string]string{"read_command": "readCommand"},
		variables: map[string]uint64{"interactiveShell": 4, "sourceLevel": 4, "globalCommand": 8},
	},
	"zsh": {
		abi: "zsh_lp64_v1", caller: "loopReturn",
		functions: map[string]string{"parse_event": "parseEvent"},
		variables: map[string]uint64{"interactiveOption": 1, "sourceLevel": 4, "errFlag": 4},
	},
	"sshd": {
		abi: "openssh_lp64_v1",
		functions: map[string]string{
			"do_child": "doChild", "ssh_packet_get_connection_in": "sshPacketGetConnectionIn",
			"ssh_remote_ipaddr": "sshRemoteIpaddr", "ssh_remote_port": "sshRemotePort",
			"do_setusercontext": "doSetusercontext",
		},
	},
}

// loadSSHProfiles reads the external file only when SSH is enabled and reports optional absence.
func loadSSHProfiles(path string, modules moduleSet, logger *log.Logger) (sshProfiles, error) {
	if !modules.enabled(moduleSSH) {
		return nil, nil
	}
	content, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		logger.Printf("security_audit SSH profiles: file=%q status=missing offline_profiles=unavailable", path)
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read SSH profiles %s: %w", path, err)
	}
	profiles, err := parseSSHProfiles(content)
	if err != nil {
		return nil, fmt.Errorf("parse SSH profiles %s: %w", path, err)
	}
	logger.Printf("security_audit SSH profiles: file=%q status=loaded count=%d", path, len(profiles))
	return profiles, nil
}

// parseSSHProfiles validates all configured builds before any profile can be selected for a probe.
func parseSSHProfiles(content []byte) (sshProfiles, error) {
	var config struct {
		Profiles []sshProfileConfig `json:"sshProfiles"`
	}
	decoder := json.NewDecoder(bytes.NewReader(content))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&config); err != nil {
		return nil, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("expected a single JSON object")
	}
	// An explicit array also catches a misspelled or accidentally empty configuration document.
	if config.Profiles == nil {
		return nil, fmt.Errorf("sshProfiles must be an array")
	}
	profiles := make(sshProfiles, len(config.Profiles))
	for index, item := range config.Profiles {
		profile, err := item.validate()
		if err != nil {
			return nil, fmt.Errorf("sshProfiles[%d]: %w", index, err)
		}
		if _, exists := profiles[profile.key]; exists {
			return nil, fmt.Errorf("sshProfiles[%d]: duplicate programType=%s arch=%s buildId=%s",
				index, profile.key.programType, profile.key.arch, profile.key.buildID)
		}
		profiles[profile.key] = profile
	}
	return profiles, nil
}

// ValidateSSHProfileConfig validates one maintenance export using the runtime profile rules.
// When the executable is supplied, it also verifies the build and ELF address ranges.
func ValidateSSHProfileConfig(content []byte, binary string) error {
	profiles, err := parseSSHProfiles(content)
	if err != nil {
		return err
	}
	if len(profiles) != 1 {
		return fmt.Errorf("expected exactly one SSH profile")
	}
	if binary == "" {
		return nil
	}
	file, err := elf.Open(binary)
	if err != nil {
		return err
	}
	defer file.Close()
	for key := range profiles {
		profile := profiles.lookup(file, key.programType)
		if profile == nil {
			return fmt.Errorf("executable does not match profile arch=%s buildId=%s", key.arch, key.buildID)
		}
		return validateSSHProfileAddresses(file, profile)
	}
	return fmt.Errorf("missing SSH profile")
}

// validate parses hexadecimal ELF addresses and enforces the selected ABI's required fields.
func (config sshProfileConfig) validate() (*sshProfile, error) {
	layout, ok := sshProfileLayouts[config.ProgramType]
	if !ok {
		return nil, fmt.Errorf("unsupported programType %q", config.ProgramType)
	}
	if config.Arch != "arm64" && config.Arch != "amd64" {
		return nil, fmt.Errorf("unsupported arch %q", config.Arch)
	}
	buildID, err := hex.DecodeString(config.BuildID)
	if err != nil || len(buildID) == 0 {
		return nil, fmt.Errorf("buildId must be a nonempty hexadecimal ELF build ID")
	}
	if config.ParserABI != layout.abi || config.AddressType != "elf_vaddr" {
		return nil, fmt.Errorf("expected parserAbi=%s addressType=elf_vaddr", layout.abi)
	}
	allowed := make(map[string]bool)
	for _, key := range layout.functions {
		allowed[key] = true
	}
	for key := range layout.variables {
		allowed[key] = true
	}
	if layout.caller != "" {
		allowed[layout.caller] = true
	}
	profile := &sshProfile{
		key:       sshProfileKey{config.ProgramType, config.Arch, hex.EncodeToString(buildID)},
		parserABI: config.ParserABI, offsets: make(map[string]uint64),
	}
	for key, text := range config.Offsets {
		if !allowed[key] {
			return nil, fmt.Errorf("unknown offset %q for %s", key, config.ProgramType)
		}
		address, err := strconv.ParseUint(strings.TrimPrefix(text, "0x"), 16, 64)
		if !strings.HasPrefix(text, "0x") || err != nil || address == 0 {
			return nil, fmt.Errorf("offset %s must be a nonzero 0x-prefixed hexadecimal string", key)
		}
		profile.offsets[key] = address
	}
	if len(profile.offsets) == 0 {
		return nil, fmt.Errorf("offsets must contain at least one function address")
	}
	if config.ProgramType != "sshd" {
		for key := range allowed {
			if profile.offsets[key] == 0 {
				return nil, fmt.Errorf("missing offset %s", key)
			}
		}
	}
	return profile, nil
}

// lookup matches the real executable's architecture and build ID, including split sshd binaries.
func (profiles sshProfiles) lookup(file *elf.File, role string) *sshProfile {
	if role == "sshd_command" || role == "sshd_metadata" {
		role = "sshd"
	}
	arch := ""
	switch file.Machine {
	case elf.EM_AARCH64:
		arch = "arm64"
	case elf.EM_X86_64:
		arch = "amd64"
	}
	if file.Class != elf.ELFCLASS64 || file.Data != elf.ELFDATA2LSB ||
		(file.Type != elf.ET_EXEC && file.Type != elf.ET_DYN) {
		return nil
	}
	return profiles[sshProfileKey{role, arch, hex.EncodeToString(sshELFBuildID(file))}]
}

// sshELFCodeOffset converts a file-backed executable address into an absolute uprobe file offset.
func sshELFCodeOffset(file *elf.File, address uint64) (uint64, error) {
	if file.Machine == elf.EM_AARCH64 && address%4 != 0 {
		return 0, fmt.Errorf("unaligned ARM64 code address 0x%x", address)
	}
	for _, segment := range file.Progs {
		if segment.Type == elf.PT_LOAD && segment.Flags&elf.PF_X != 0 && address >= segment.Vaddr {
			delta := address - segment.Vaddr
			if delta < segment.Filesz && segment.Off <= ^uint64(0)-delta {
				offset := segment.Off + delta
				if offset != 0 {
					return offset, nil
				}
			}
		}
	}
	return 0, fmt.Errorf("code address 0x%x is outside executable file-backed PT_LOAD segments", address)
}

// validateSSHVariable accepts complete variables in readable memory, including zero-initialized BSS.
func validateSSHVariable(file *elf.File, address, width uint64) error {
	for _, segment := range file.Progs {
		if segment.Type == elf.PT_LOAD && segment.Flags&elf.PF_R != 0 && address >= segment.Vaddr {
			delta := address - segment.Vaddr
			if delta < segment.Memsz && width <= segment.Memsz-delta {
				return nil
			}
		}
	}
	return fmt.Errorf("variable address 0x%x width=%d is outside readable PT_LOAD memory", address, width)
}

// sshProbeOffsets validates a matched build and fills only unconfigured functions from ELF symbols.
func sshProbeOffsets(path, debugPath, role string, symbols []string, profiles sshProfiles) (map[string]uint64, *sshProfile, error) {
	file, err := elf.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer file.Close()
	profile := profiles.lookup(file, role)
	if profile == nil && (role == "bash" || role == "zsh") {
		return nil, nil, fmt.Errorf("parser_profile_missing=%s build_id=%s arch=%s config=%s",
			role, hex.EncodeToString(sshELFBuildID(file)), file.Machine, sshProfilesFile)
	}
	result := make(map[string]uint64)
	var missing []string
	for _, symbol := range symbols {
		if profile == nil {
			missing = append(missing, symbol)
			continue
		}
		key := sshProfileLayouts[profile.key.programType].functions[symbol]
		address := profile.offsets[key]
		if address == 0 {
			missing = append(missing, symbol)
			continue
		}
		offset, err := sshELFCodeOffset(file, address)
		if err != nil {
			return nil, nil, fmt.Errorf("profile build_id=%s offset=%s: %w", profile.key.buildID, key, err)
		}
		result[symbol] = offset
	}
	if profile != nil {
		layout := sshProfileLayouts[profile.key.programType]
		if layout.caller != "" {
			if _, err := sshELFCodeOffset(file, profile.offsets[layout.caller]); err != nil {
				return nil, nil, fmt.Errorf("profile build_id=%s offset=%s: %w", profile.key.buildID, layout.caller, err)
			}
		}
		for key, width := range layout.variables {
			if err := validateSSHVariable(file, profile.offsets[key], width); err != nil {
				return nil, nil, fmt.Errorf("profile build_id=%s offset=%s: %w", profile.key.buildID, key, err)
			}
		}
	}
	if len(missing) > 0 {
		resolved, err := sshSymbolOffsetsWithDebugPath(path, debugPath, missing)
		if err != nil {
			return nil, nil, err
		}
		for symbol, offset := range resolved {
			result[symbol] = offset
		}
	}
	return result, profile, nil
}
