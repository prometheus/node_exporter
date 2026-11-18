package securityaudit

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// readSSHLoginIdentity recovers an existing login from audit loginuid, never the sudo-mutable current UID.
func readSSHLoginIdentity(procRoot string, pid uint32) (uint32, string, bool) {
	root := filepath.Join(procRoot, strconv.FormatUint(uint64(pid), 10))
	content, err := os.ReadFile(filepath.Join(root, "loginuid"))
	if err != nil {
		return 0, "", false
	}
	uid, err := strconv.ParseUint(strings.TrimSpace(string(content)), 10, 32)
	if err != nil || uid == 4294967295 {
		return 0, "", false
	}
	// Resolve in the target filesystem; a host account with the same UID may belong to another namespace.
	passwd, err := os.ReadFile(filepath.Join(root, "root/etc/passwd"))
	if err != nil {
		return 0, "", false
	}
	name := ""
	for _, line := range strings.Split(string(passwd), "\n") {
		fields := strings.Split(line, ":")
		if len(fields) < 7 {
			continue
		}
		value, err := strconv.ParseUint(fields[2], 10, 32)
		if err != nil || value != uid {
			continue
		}
		if name != "" || fields[0] == "" || len(fields[0]) >= 64 {
			return 0, "", false
		}
		name = fields[0]
	}
	return uint32(uid), name, name != ""
}
