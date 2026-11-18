package securityaudit

import (
	"bytes"
	"debug/dwarf"
	"debug/elf"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestSSHDecodeCallReturn covers instruction boundaries, CET and ambiguous call sites on both targets.
func TestSSHDecodeCallReturn(t *testing.T) {
	for _, test := range []struct {
		name         string
		machine      elf.Machine
		code         []byte
		callee, want uint64
		fail         bool
	}{
		{"amd64", elf.EM_X86_64, []byte{0xf3, 0x0f, 0x1e, 0xfa, 0xe8, 0xf7, 0, 0, 0, 0xc3}, 0x1100, 0x1009, false},
		{"arm64", elf.EM_AARCH64, []byte{0x40, 0, 0, 0x94, 0xc0, 3, 0x5f, 0xd6}, 0x1100, 0x1004, false},
		{"ambiguous amd64", elf.EM_X86_64, []byte{0xe8, 0xfb, 0, 0, 0, 0xe8, 0xf6, 0, 0, 0}, 0x1100, 0, true},
		{"ambiguous arm64", elf.EM_AARCH64, []byte{0x40, 0, 0, 0x94, 0x3f, 0, 0, 0x94}, 0x1100, 0, true},
		{"inlined", elf.EM_X86_64, []byte{0x90, 0xc3}, 0x1100, 0, true},
		{"indirect", elf.EM_X86_64, []byte{0xff, 0xd0}, 0x1100, 0, true},
		{"truncated", elf.EM_AARCH64, []byte{0x40}, 0x1100, 0, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := sshDecodeCallReturn(test.machine, 0x1000, test.code, test.callee)
			if (err != nil) != test.fail || (!test.fail && got != test.want) {
				t.Fatalf("return=%x err=%v", got, err)
			}
		})
	}
}

// TestSSHStructContractRejectsChanges prevents address-only success with incompatible parser types.
func TestSSHStructContractRejectsChanges(t *testing.T) {
	expected := sshStructContract{16, map[string]int64{"word": 0, "flags": 8}}
	st := &dwarf.StructType{CommonType: dwarf.CommonType{ByteSize: 16}, StructName: "word_desc", Field: []*dwarf.StructField{{Name: "word", ByteOffset: 0}, {Name: "flags", ByteOffset: 8}}}
	if err := sshCheckStruct(st, expected); err != nil {
		t.Fatal(err)
	}
	st.Field[1].ByteOffset = 4
	if err := sshCheckStruct(st, expected); err == nil {
		t.Fatal("changed member accepted")
	}
	st.Field[1].ByteOffset = 8
	st.ByteSize = 24
	if err := sshCheckStruct(st, expected); err == nil {
		t.Fatal("changed size accepted")
	}
	index := sshDwarfIndex{enums: map[string]int64{}, structures: map[string][]*dwarf.StructType{}}
	if err := index.validateABI("bash", "amd64"); err == nil {
		t.Fatal("missing type/enum information accepted")
	}
}

// TestSSHAutomaticRejectsIncompleteELF checks that a normal Linux ELF is not treated as a shell ABI.
func TestSSHAutomaticRejectsIncompleteELF(t *testing.T) {
	path := os.Getenv("SSH_AUDIT_ELF_FIXTURE")
	if path == "" {
		t.Skip("set SSH_AUDIT_ELF_FIXTURE to a Linux ELF")
	}
	check := DiscoverSSHProfile(path, "bash", "", "")
	if check.AutoStatus != "failed" || check.Profile != nil || check.AutoError == "" {
		t.Fatalf("incomplete shell accepted: %+v", check)
	}
	check = DiscoverSSHProfile(path, "bash", path+".missing", "")
	if !strings.Contains(check.AutoError, "open debug file") {
		t.Fatalf("explicit missing debug file: %+v", check)
	}
}

// TestSSHResolverSelectionAndCache uses a real ELF and validated segment addresses with injected discovery.
func TestSSHResolverSelectionAndCache(t *testing.T) {
	path := os.Getenv("SSH_AUDIT_ELF_FIXTURE")
	if path == "" {
		t.Skip("set SSH_AUDIT_ELF_FIXTURE to a Linux ELF")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(t.TempDir(), "bash")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	file, err := elf.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var code, variable uint64
	for _, segment := range file.Progs {
		if segment.Type != elf.PT_LOAD {
			continue
		}
		if segment.Flags&elf.PF_X != 0 {
			code = segment.Vaddr + 16
		}
		if segment.Flags&elf.PF_W != 0 && segment.Memsz >= 64 {
			variable = segment.Vaddr + 16
		}
	}
	if code == 0 || variable == 0 {
		t.Fatal("fixture needs code and data PT_LOAD")
	}
	arch := "amd64"
	if file.Machine == elf.EM_AARCH64 {
		arch = "arm64"
	}
	config := &sshProfileConfig{ProgramType: "bash", Arch: arch, BuildID: hex.EncodeToString(sshELFBuildID(file)), ParserABI: "bash_lp64_v1", AddressType: "elf_vaddr", Offsets: map[string]string{}}
	for _, name := range []string{"readCommand", "readerLoopReturn"} {
		config.Offsets[name] = fmt.Sprintf("0x%x", code)
	}
	for _, name := range []string{"interactiveShell", "sourceLevel", "globalCommand"} {
		config.Offsets[name] = fmt.Sprintf("0x%x", variable)
	}
	profile, err := config.validate()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"automatic", "offline", "unavailable"} {
		t.Run(mode, func(t *testing.T) {
			var logs bytes.Buffer
			r := newSSHProfileResolver(filepath.Join(t.TempDir(), "events.log"), nil, log.New(&logs, "", 0))
			if mode != "unavailable" {
				r.offline = sshProfiles{profile.key: profile}
			}
			now := time.Now()
			r.now = func() time.Time { return now }
			calls := 0
			r.discover = func(_, _, _, _, _ string) SSHProfileCheck {
				calls++
				check := SSHProfileCheck{CheckedAt: now, Path: path, ProgramType: "bash", Arch: arch, BuildID: config.BuildID, AutoStatus: "failed", AutoError: "missing DWARF", SelectedSource: "unavailable"}
				if mode == "automatic" {
					check.AutoStatus = "success"
					check.AutoError = ""
					check.SelectedSource = "automatic"
					check.Profile = config
				}
				return check
			}
			for i := 0; i < 2; i++ {
				got, err := r.resolve(path, path, "bash", "inode1")
				if mode == "unavailable" {
					if err == nil {
						t.Fatal("missing profile accepted")
					}
				} else if err != nil || got.key != profile.key {
					t.Fatalf("got=%v err=%v", got, err)
				}
			}
			if calls != 1 {
				t.Fatalf("discovery calls=%d", calls)
			}
			content, err := os.ReadFile(r.reportPath)
			if err != nil {
				t.Fatal(err)
			}
			var report struct {
				Checks   []SSHProfileCheck  `json:"checks"`
				Profiles []sshProfileConfig `json:"sshProfiles"`
			}
			if err := json.Unmarshal(content, &report); err != nil || len(report.Checks) != 1 || report.Checks[0].SelectedSource != mode {
				t.Fatalf("report=%s err=%v", content, err)
			}
			now = now.Add(time.Minute)
			_, _ = r.resolve(path, path, "bash", "inode1")
			want := 2
			if mode == "automatic" {
				want = 1
			}
			if calls != want {
				t.Fatalf("retry calls=%d want=%d", calls, want)
			}
			// A changed inode identity must be checked even while the old result is cached.
			_, _ = r.resolve(path, path, "bash", "inode2")
			if calls != want+1 {
				t.Fatal("new identity reused old cache")
			}
			// Metadata changes invalidate the same inode without waiting for a failure retry deadline.
			updated := append(append([]byte(nil), data...), 0)
			if err := os.WriteFile(path, updated, 0600); err != nil {
				t.Fatal(err)
			}
			_, _ = r.resolve(path, path, "bash", "inode2")
			if calls != want+2 {
				t.Fatal("changed executable metadata reused cached result")
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			if mode != "unavailable" {
				r.reportPath = filepath.Join(t.TempDir(), "missing", "report.txt")
				r.lastReport = nil
				if _, err := r.resolve(path, path, "bash", "inode1"); err != nil {
					t.Fatalf("report failure stopped selected profile: %v", err)
				}
				if !strings.Contains(logs.String(), "autocheck report failed") {
					t.Fatal("report failure was not logged")
				}
			}
		})
	}
}

// TestSSHReportPathsAndFailure verifies stdout mode and atomic publication failure are explicit.
func TestSSHReportPathsAndFailure(t *testing.T) {
	logger := log.New(io.Discard, "", 0)
	if got := newSSHProfileResolver("-", nil, logger).reportPath; got != "ssh_profile_autocheck.txt" {
		t.Fatal(got)
	}
	dir := t.TempDir()
	r := newSSHProfileResolver(filepath.Join(dir, "audit.log"), nil, logger)
	if err := r.writeReport(); err != nil {
		t.Fatal(err)
	}
	if err := sshAtomicWrite(filepath.Join(dir, "missing", "report.txt"), []byte("no")); err == nil {
		t.Fatal("missing parent accepted")
	}
	if _, err := os.Stat(filepath.Join(dir, "audit.log")); !os.IsNotExist(err) {
		t.Fatal("report modified audit destination")
	}
	conflict := newSSHProfileResolver(filepath.Join(dir, "ssh_profile_autocheck.txt"), nil, logger)
	if err := conflict.writeReport(); err == nil {
		t.Fatal("report overwrote configured audit path")
	}
}

// TestSSHAutoRealStrippedDebug validates DWARF recovery and build-ID rejection using an official ELF.
func TestSSHAutoRealStrippedDebug(t *testing.T) {
	binary, debug := os.Getenv("SSH_AUTO_SHELL_BINARY"), os.Getenv("SSH_AUTO_SHELL_DEBUG")
	if binary == "" || debug == "" {
		t.Skip("set official stripped Bash and matching debug fixture paths")
	}
	check := DiscoverSSHProfile(binary, "bash", debug, "")
	if check.AutoStatus != "success" || check.Profile == nil {
		t.Fatalf("matching split debug: %+v", check)
	}
	file, err := elf.Open(binary)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	root := filepath.Join(t.TempDir(), "proc", "123", "root")
	id := hex.EncodeToString(sshELFBuildID(file))
	location := filepath.Join(root, "usr/lib/debug/.build-id", id[:2], id[2:]+".debug")
	if err := os.MkdirAll(filepath.Dir(location), 0755); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(debug)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(location, data, 0600); err != nil {
		t.Fatal(err)
	}
	check = discoverSSHProfile(binary, filepath.Join(root, "bin/bash"), "bash", "", "")
	if check.AutoStatus != "success" {
		t.Fatalf("process-root build-ID lookup: %+v", check)
	}
	debugELF, err := elf.Open(debug)
	if err != nil {
		t.Fatal(err)
	}
	buildID := sshELFBuildID(debugELF)
	debugELF.Close()
	start := bytes.Index(data, buildID)
	if start < 0 {
		t.Fatal("debug build ID missing")
	}
	data[start] ^= 1
	wrong := filepath.Join(t.TempDir(), "wrong.debug")
	if err := os.WriteFile(wrong, data, 0600); err != nil {
		t.Fatal(err)
	}
	check = DiscoverSSHProfile(binary, "bash", wrong, "")
	if check.AutoStatus != "failed" || !strings.Contains(check.AutoError, "debug_build_id_mismatch") {
		t.Fatalf("wrong build accepted: %+v", check)
	}
}
