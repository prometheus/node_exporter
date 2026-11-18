//go:build linux && (amd64 || arm64)

package securityaudit

import (
	"bytes"
	"errors"
	"os"
	"testing"

	"github.com/cilium/ebpf/btf"
)

// sshBtrfsSpecFixture builds a standalone BTF fixture without needing a particular filesystem.
func sshBtrfsSpecFixture(t *testing.T, types ...btf.Type) *btf.Spec {
	t.Helper()
	builder, err := btf.NewBuilder(types)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := builder.Marshal(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := btf.LoadSpecFromReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	return spec
}

// TestSSHBtrfsLayout checks built-in and module BTF, rejecting incompatible or missing layouts.
func TestSSHBtrfsLayout(t *testing.T) {
	dev := &btf.Int{Name: "unsigned int", Size: 4}
	root := &btf.Struct{Name: "btrfs_root", Size: 32, Members: []btf.Member{
		{Name: "anon_dev", Type: dev, Offset: 16 * 8},
	}}
	inode := &btf.Struct{Name: "btrfs_inode", Size: 128, Members: []btf.Member{
		{Name: "root", Type: &btf.Pointer{Target: root}, Offset: 8 * 8},
		{Name: "vfs_inode", Type: &btf.Struct{Name: "inode", Size: 64}, Offset: 32 * 8},
	}}
	good := sshBtrfsSpecFixture(t, inode)
	empty := sshBtrfsSpecFixture(t, dev)
	want := sshBtrfsLayout{Enabled: 1, VFSInodeOffset: 32, RootOffset: 8, AnonDevOffset: 16}
	if got, err := inspectSSHBtrfsLayout(good, func(string) (*btf.Spec, error) {
		t.Fatal("built-in BTF should not read module BTF")
		return nil, os.ErrNotExist
	}); err != nil || got != want {
		t.Fatalf("built-in layout: %+v, %v", got, err)
	}
	if got, err := inspectSSHBtrfsLayout(empty, func(name string) (*btf.Spec, error) {
		if name != "btrfs" {
			t.Fatalf("unexpected module %q", name)
		}
		return good, nil
	}); err != nil || got != want {
		t.Fatalf("module layout: %+v, %v", got, err)
	}
	if got, err := inspectSSHBtrfsLayout(empty, func(string) (*btf.Spec, error) {
		return nil, os.ErrNotExist
	}); !errors.Is(err, os.ErrNotExist) || got != (sshBtrfsLayout{}) {
		t.Fatalf("missing BTF: %+v, %v", got, err)
	}

	root.Members[0].Type = &btf.Int{Name: "unsigned long", Size: 8}
	if got, err := readSSHBtrfsLayout(sshBtrfsSpecFixture(t, inode)); err == nil || got != (sshBtrfsLayout{}) {
		t.Fatalf("accepted incompatible anon_dev: %+v, %v", got, err)
	}

	// A missing layout leaves the Btrfs branch disabled in the loadable object.
	spec, err := prepareBPFSpec(moduleSSH, false, compatibilityProfile{})
	if err != nil {
		t.Fatal(err)
	}
	var got sshBtrfsLayout
	v := spec.Variables["ssh_btrfs_offsets"]
	if err := v.Get(&got); err != nil || got != (sshBtrfsLayout{}) {
		t.Fatalf("default layout: %+v, %v", got, err)
	}
	if err := v.Set(want); err != nil {
		t.Fatal(err)
	}
	if err := v.Get(&got); err != nil || got != want {
		t.Fatalf("configured layout: %+v, %v", got, err)
	}
}
