package securityaudit

import (
	"bytes"
	"debug/elf"
	"encoding/hex"
	"encoding/json"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestSSHProfilesValidation exercises the shipped profiles and rejects ambiguous or unusable edits.
func TestSSHProfilesValidation(t *testing.T) {
	content, err := os.ReadFile("../../ebpfConfig.json")
	if err != nil {
		t.Fatal(err)
	}
	profiles, err := parseSSHProfiles(content)
	if err != nil || len(profiles) == 0 {
		t.Fatalf("shipped profiles=%v error=%v", profiles, err)
	}
	var config struct {
		Profiles []sshProfileConfig `json:"sshProfiles"`
	}
	if err := json.Unmarshal(content, &config); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name string
		edit func(*sshProfileConfig)
	}{
		{"unknown program", func(p *sshProfileConfig) { p.ProgramType = "other" }},
		{"unknown arch", func(p *sshProfileConfig) { p.Arch = "riscv64" }},
		{"invalid build", func(p *sshProfileConfig) { p.BuildID = "xyz" }},
		{"unknown ABI", func(p *sshProfileConfig) { p.ParserABI = "bash_lp64_v2" }},
		{"runtime address", func(p *sshProfileConfig) { p.AddressType = "runtime" }},
		{"missing address", func(p *sshProfileConfig) { delete(p.Offsets, "readCommand") }},
		{"unknown address", func(p *sshProfileConfig) { p.Offsets["typo"] = "0x1000" }},
		{"zero address", func(p *sshProfileConfig) { p.Offsets["readCommand"] = "0x0" }},
		{"overflow", func(p *sshProfileConfig) { p.Offsets["readCommand"] = "0x10000000000000000" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Decode afresh so each edit is isolated, including changes to the offset map.
			var fresh struct {
				Profiles []sshProfileConfig `json:"sshProfiles"`
			}
			if err := json.Unmarshal(content, &fresh); err != nil {
				t.Fatal(err)
			}
			test.edit(&fresh.Profiles[0])
			data, err := json.Marshal(fresh)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := parseSSHProfiles(data); err == nil {
				t.Fatal("invalid profile was accepted")
			}
		})
	}
	config.Profiles = append(config.Profiles, config.Profiles[0])
	duplicate, _ := json.Marshal(config)
	for _, invalid := range [][]byte{duplicate, []byte(`{}`), []byte(`null`), []byte(`{"sshProfiles":null}`), []byte(`{"sshProfiles":[],"typo":1}`), append(content, []byte(` {}`)...)} {
		if _, err := parseSSHProfiles(invalid); err == nil {
			t.Fatalf("invalid document accepted: %.100s", invalid)
		}
	}
}

// TestLoadSSHProfiles verifies opt-in file access and the distinction between absence and errors.
func TestLoadSSHProfiles(t *testing.T) {
	var logs bytes.Buffer
	logger := log.New(&logs, "", 0)
	path := filepath.Join(t.TempDir(), "ebpfConfig.json")
	if _, err := loadSSHProfiles(path, moduleSSH, logger); err != nil || !strings.Contains(logs.String(), "status=missing") {
		t.Fatalf("missing file: error=%v logs=%s", err, logs.String())
	}
	if err := os.WriteFile(path, []byte(`invalid`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadSSHProfiles(path, moduleProc, logger); err != nil {
		t.Fatalf("disabled SSH read the invalid file: %v", err)
	}
	if _, err := loadSSHProfiles(path, moduleSSH, logger); err == nil {
		t.Fatal("enabled SSH ignored malformed JSON")
	}
	if err := os.WriteFile(path, []byte(`{"sshProfiles":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if profiles, err := loadSSHProfiles(path, moduleSSH, logger); err != nil || len(profiles) != 0 {
		t.Fatalf("empty explicit list: %v %v", profiles, err)
	}
}

// TestSSHProfileAddressBounds distinguishes file offsets, virtual addresses and BSS memory bounds.
func TestSSHProfileAddressBounds(t *testing.T) {
	file := &elf.File{FileHeader: elf.FileHeader{Machine: elf.EM_AARCH64}, Progs: []*elf.Prog{
		{ProgHeader: elf.ProgHeader{Type: elf.PT_LOAD, Flags: elf.PF_R | elf.PF_X, Off: 0x200, Vaddr: 0x1000, Filesz: 0x40, Memsz: 0x80}},
		{ProgHeader: elf.ProgHeader{Type: elf.PT_LOAD, Flags: elf.PF_R | elf.PF_W, Off: 0x300, Vaddr: 0x3000, Filesz: 8, Memsz: 0x80}},
	}}
	if offset, err := sshELFCodeOffset(file, 0x1020); err != nil || offset != 0x220 {
		t.Fatalf("converted offset=0x%x error=%v", offset, err)
	}
	for _, address := range []uint64{0x1021, 0x1040, 0x3000, ^uint64(0)} {
		if _, err := sshELFCodeOffset(file, address); err == nil {
			t.Fatalf("invalid code address 0x%x accepted", address)
		}
	}
	if err := validateSSHVariable(file, 0x3078, 8); err != nil {
		t.Fatalf("BSS variable rejected: %v", err)
	}
	if err := validateSSHVariable(file, 0x3079, 8); err == nil {
		t.Fatal("variable crosses segment boundary")
	}
}

// TestSSHConfiguredOffsetsOnELF verifies the real resolver on PIE/EXEC files and stripped binaries.
func TestSSHConfiguredOffsetsOnELF(t *testing.T) {
	fixture := os.Getenv("SSH_AUDIT_ELF_FIXTURE")
	if fixture == "" {
		t.Skip("set SSH_AUDIT_ELF_FIXTURE to a Linux test executable with a GNU Build ID")
	}
	file, err := elf.Open(fixture)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	buildID := hex.EncodeToString(sshELFBuildID(file))
	if buildID == "" {
		t.Fatal("fixture needs a GNU Build ID (Go linker -B gobuildid)")
	}
	symbols, err := file.Symbols()
	if err != nil {
		t.Fatal(err)
	}
	const symbolName = "github.com/chaolihf/node_exporter/collector/security_audit.TestSSHResolveELFSymbols"
	var address uint64
	for _, symbol := range symbols {
		if symbol.Name == symbolName {
			address = symbol.Value
		}
	}
	arch := "amd64"
	if file.Machine == elf.EM_AARCH64 {
		arch = "arm64"
	}
	config := sshProfileConfig{
		ProgramType: "sshd", Arch: arch, BuildID: buildID, ParserABI: "openssh_lp64_v1", AddressType: "elf_vaddr",
		Offsets: map[string]string{"doChild": "0x" + strconv.FormatUint(address, 16)},
	}
	profile, err := config.validate()
	if err != nil {
		t.Fatal(err)
	}
	profiles := sshProfiles{profile.key: profile}
	resolved, matched, err := sshProbeOffsets(fixture, fixture, "sshd_command", []string{"do_child", symbolName}, profiles)
	if err != nil || matched != profile || resolved["do_child"] == 0 || resolved["do_child"] != resolved[symbolName] {
		t.Fatalf("profile + symbol resolution: %v matched=%v error=%v", resolved, matched, err)
	}
	wrong := profile.key
	wrong.buildID += "00"
	wrongProfiles := sshProfiles{wrong: profile}
	if wrongProfiles.lookup(file, "sshd") != nil {
		t.Fatal("wrong Build ID matched")
	}
	if _, _, err := sshProbeOffsets(fixture, fixture, "bash", []string{"read_command"}, profiles); err == nil {
		t.Fatal("unconfigured shell accepted")
	}
	strip, err := exec.LookPath("llvm-strip")
	if err != nil {
		t.Skip("llvm-strip is needed for the stripped executable check")
	}
	stripped := filepath.Join(t.TempDir(), "stripped")
	if output, err := exec.Command(strip, "--strip-all", "-o", stripped, fixture).CombinedOutput(); err != nil {
		t.Fatalf("strip: %v %s", err, output)
	}
	resolved, _, err = sshProbeOffsets(stripped, stripped, "sshd_command", []string{"do_child"}, profiles)
	if err != nil || resolved["do_child"] == 0 {
		t.Fatalf("configured address on stripped ELF: %v %v", resolved, err)
	}
}
