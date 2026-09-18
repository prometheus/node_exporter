//go:build linux && arm64

package securityaudit

import "golang.org/x/sys/unix"

// auditSyscallNumbers returns generic arm64 IDs and disables absent legacy syscalls.
func auditSyscallNumbers() [12]int32 {
	return [12]int32{
		unix.SYS_EXECVE, unix.SYS_EXECVEAT, unix.SYS_OPENAT, unix.SYS_OPENAT2,
		unix.SYS_CLOSE, -1, unix.SYS_UNLINKAT, -1,
		unix.SYS_KILL, unix.SYS_TKILL, unix.SYS_TGKILL, unix.SYS_PIDFD_SEND_SIGNAL,
	}
}
