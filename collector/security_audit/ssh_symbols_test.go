package securityaudit

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// TestSSHNativeELFSymbolOffsets validates real Linux ELF offsets even when unit tests run on macOS.
func TestSSHNativeELFSymbolOffsets(t *testing.T) {
	fixture := os.Getenv("SSH_AUDIT_ELF_FIXTURE")
	if fixture == "" {
		t.Skip("set SSH_AUDIT_ELF_FIXTURE to a cross-compiled security_audit Linux test executable")
	}
	symbol := "github.com/chaolihf/node_exporter/collector/security_audit.TestSSHResolveELFSymbols"
	offsets, err := sshSymbolOffsets(fixture, []string{symbol})
	if err != nil || offsets[symbol] == 0 {
		t.Fatalf("offsets=%v error=%v", offsets, err)
	}
	if _, err := sshSymbolOffsets(fixture, []string{"missing_ssh_function"}); err == nil {
		t.Fatal("missing function accepted")
	}
	data, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	pinned, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer pinned.Close()
	// Replacing the pathname must not change offsets resolved through the retained descriptor.
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	actual, err := sshSymbolOffsetsWithDebugPath(filepath.Join("/dev/fd", fmt.Sprint(pinned.Fd())), path, []string{symbol})
	if err != nil || actual[symbol] != offsets[symbol] {
		t.Fatalf("pinned inode offsets=%v error=%v", actual, err)
	}
}
