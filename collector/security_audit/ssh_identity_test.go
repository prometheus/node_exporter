package securityaudit

import (
	"os"
	"path/filepath"
	"testing"
)

// TestSSHLoginIdentityDoesNotGuessRoot distinguishes a real root login from an unset audit identity.
func TestSSHLoginIdentityDoesNotGuessRoot(t *testing.T) {
	root := t.TempDir()
	process := filepath.Join(root, "42")
	if err := os.MkdirAll(filepath.Join(process, "root/etc"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(process, "root/etc/passwd"), []byte("root:x:0:0::/:/bin/bash\nalice:x:1000:1000::/:/bin/bash\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		value, name string
		ok          bool
	}{{"4294967295", "", false}, {"invalid", "", false}, {"0", "root", true}, {"1000", "alice", true}, {"1001", "", false}} {
		if err := os.WriteFile(filepath.Join(process, "loginuid"), []byte(c.value), 0600); err != nil {
			t.Fatal(err)
		}
		_, name, ok := readSSHLoginIdentity(root, 42)
		if name != c.name || ok != c.ok {
			t.Fatalf("loginuid=%s name=%s ok=%t", c.value, name, ok)
		}
	}
}
