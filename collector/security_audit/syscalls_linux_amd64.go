//go:build linux && amd64

package securityaudit

import "golang.org/x/sys/unix"

// auditSyscallNumbers returns syscall IDs in the order expected by runtime_config.
func auditSyscallNumbers() [12]int32 {
	return [12]int32{
		unix.SYS_EXECVE, unix.SYS_EXECVEAT, unix.SYS_OPENAT, unix.SYS_OPENAT2,
		unix.SYS_CLOSE, unix.SYS_UNLINK, unix.SYS_UNLINKAT, unix.SYS_RMDIR,
		unix.SYS_KILL, unix.SYS_TKILL, unix.SYS_TGKILL, unix.SYS_PIDFD_SEND_SIGNAL,
	}
}
