//go:build linux && (amd64 || arm64)

package securityaudit

import (
	"errors"
	"fmt"

	"github.com/cilium/ebpf/btf"
)

// sshBtrfsLayout mirrors ssh_btrfs_layout in audit.c.
type sshBtrfsLayout struct {
	Enabled, VFSInodeOffset, RootOffset, AnonDevOffset uint32
}

// inspectSSHBtrfsLayout tries built-in BTF before looking at the optional module BTF.
func inspectSSHBtrfsLayout(kernel *btf.Spec, loadModule func(string) (*btf.Spec, error)) (sshBtrfsLayout, error) {
	layout, kernelErr := readSSHBtrfsLayout(kernel)
	if kernelErr == nil {
		return layout, nil
	}
	module, err := loadModule("btrfs")
	if err == nil {
		layout, err = readSSHBtrfsLayout(module)
		if err == nil {
			return layout, nil
		}
	}
	return sshBtrfsLayout{}, errors.Join(kernelErr, err)
}

// readSSHBtrfsLayout validates the layout before passing any kernel read offsets to BPF.
func readSSHBtrfsLayout(spec *btf.Spec) (sshBtrfsLayout, error) {
	var inode, root *btf.Struct
	if err := spec.TypeByName("btrfs_inode", &inode); err != nil {
		return sshBtrfsLayout{}, err
	}
	if err := spec.TypeByName("btrfs_root", &root); err != nil {
		return sshBtrfsLayout{}, err
	}
	vfs, err := sshBtrfsMemberOffset(inode, "vfs_inode", func(t btf.Type) bool {
		v, ok := t.(*btf.Struct)
		return ok && v.Name == "inode" && v.Size > 0
	})
	if err != nil {
		return sshBtrfsLayout{}, err
	}
	rootOffset, err := sshBtrfsMemberOffset(inode, "root", func(t btf.Type) bool {
		ptr, ok := t.(*btf.Pointer)
		if !ok {
			return false
		}
		target, ok := btf.UnderlyingType(ptr.Target).(*btf.Struct)
		return ok && target == root
	})
	if err != nil {
		return sshBtrfsLayout{}, err
	}
	dev, err := sshBtrfsMemberOffset(root, "anon_dev", func(t btf.Type) bool {
		value, ok := t.(*btf.Int)
		return ok && value.Size == 4 && value.Encoding == btf.Unsigned
	})
	if err != nil {
		return sshBtrfsLayout{}, err
	}
	return sshBtrfsLayout{Enabled: 1, VFSInodeOffset: vfs, RootOffset: rootOffset, AnonDevOffset: dev}, nil
}

// sshBtrfsMemberOffset accepts only ordinary byte-aligned members contained in their struct.
func sshBtrfsMemberOffset(owner *btf.Struct, name string, valid func(btf.Type) bool) (uint32, error) {
	for _, member := range owner.Members {
		if member.Name != name {
			continue
		}
		size, err := btf.Sizeof(member.Type)
		offset := uint32(member.Offset / 8)
		if err == nil && size > 0 && member.BitfieldSize == 0 && member.Offset%8 == 0 &&
			uint64(offset)+uint64(size) <= uint64(owner.Size) && valid(btf.UnderlyingType(member.Type)) {
			return offset, nil
		}
		break
	}
	return 0, fmt.Errorf("missing or incompatible BTF field %s.%s", owner.Name, name)
}
