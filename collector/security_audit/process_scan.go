package securityaudit

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// processSnapshot is the userspace view used to seed kernel process state.
type processSnapshot struct {
	startTicks uint64
	pid        uint32
	ppid       uint32
	uid        uint32
	gid        uint32
	comm       string
	executable string
}

// scanProcessTree reads a bounded snapshot of /proc without retaining file handles.
func scanProcessTree(procRoot string) (map[uint32]processSnapshot, error) {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return nil, fmt.Errorf("read process directory %q: %w", procRoot, err)
	}

	result := make(map[uint32]processSnapshot)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pidValue, err := strconv.ParseUint(entry.Name(), 10, 32)
		if err != nil || pidValue == 0 {
			continue
		}
		snapshot, err := readProcessSnapshot(procRoot, uint32(pidValue))
		if err != nil {
			// Processes can disappear between ReadDir and file reads; skip that race.
			continue
		}
		result[snapshot.pid] = snapshot
	}
	return result, nil
}

// readProcessSnapshot parses stat/status and resolves the current executable symlink.
func readProcessSnapshot(procRoot string, pid uint32) (processSnapshot, error) {
	base := filepath.Join(procRoot, strconv.FormatUint(uint64(pid), 10))
	statContent, err := os.ReadFile(filepath.Join(base, "stat"))
	if err != nil {
		return processSnapshot{}, err
	}
	commStart := strings.IndexByte(string(statContent), '(')
	commEnd := strings.LastIndexByte(string(statContent), ')')
	if commStart < 0 || commEnd <= commStart {
		return processSnapshot{}, fmt.Errorf("malformed stat for PID %d", pid)
	}
	comm := string(statContent[commStart+1 : commEnd])
	remainder := strings.Fields(string(statContent[commEnd+1:]))
	if len(remainder) < 2 {
		return processSnapshot{}, fmt.Errorf("malformed stat fields for PID %d", pid)
	}
	ppidValue, err := strconv.ParseUint(remainder[1], 10, 32)
	if err != nil {
		return processSnapshot{}, fmt.Errorf("parse PPID for PID %d: %w", pid, err)
	}

	uid, gid := uint32(0), uint32(0)
	if statusContent, readErr := os.ReadFile(filepath.Join(base, "status")); readErr == nil {
		uid, gid = parseStatusIdentity(string(statusContent))
	}
	var startTicks uint64
	if len(remainder) > 19 {
		startTicks, _ = strconv.ParseUint(remainder[19], 10, 64)
	}
	executable, _ := os.Readlink(filepath.Join(base, "exe"))
	return processSnapshot{
		pid:        pid,
		startTicks: startTicks,
		ppid:       uint32(ppidValue),
		uid:        uid,
		gid:        gid,
		comm:       comm,
		executable: executable,
	}, nil
}

// parseStatusIdentity extracts the real UID and GID from a proc status file.
func parseStatusIdentity(content string) (uint32, uint32) {
	var uid, gid uint32
	for _, line := range strings.Split(content, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		switch fields[0] {
		case "Uid:":
			if value, err := strconv.ParseUint(fields[1], 10, 32); err == nil {
				uid = uint32(value)
			}
		case "Gid:":
			if value, err := strconv.ParseUint(fields[1], 10, 32); err == nil {
				gid = uint32(value)
			}
		}
	}
	return uid, gid
}

// selectProcessScope returns every process when roots are empty, otherwise roots and descendants.
func selectProcessScope(snapshots map[uint32]processSnapshot, roots []uint32) ([]processSnapshot, error) {
	if len(roots) == 0 {
		return sortedSnapshots(snapshots), nil
	}
	rootSet := make(map[uint32]struct{}, len(roots))
	for _, root := range roots {
		if _, exists := snapshots[root]; !exists {
			return nil, fmt.Errorf("configured root PID %d does not exist", root)
		}
		rootSet[root] = struct{}{}
	}

	selected := make(map[uint32]processSnapshot)
	for pid, snapshot := range snapshots {
		visited := make(map[uint32]struct{})
		current := pid
		for current != 0 {
			if _, root := rootSet[current]; root {
				selected[pid] = snapshot
				break
			}
			if _, cycle := visited[current]; cycle {
				break
			}
			visited[current] = struct{}{}
			parent, exists := snapshots[current]
			if !exists {
				break
			}
			current = parent.ppid
		}
	}
	return sortedSnapshots(selected), nil
}

// sortedSnapshots makes startup logging and tests deterministic.
func sortedSnapshots(snapshots map[uint32]processSnapshot) []processSnapshot {
	result := make([]processSnapshot, 0, len(snapshots))
	for _, snapshot := range snapshots {
		result = append(result, snapshot)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].pid < result[j].pid })
	return result
}

// snapshotPIDs extracts deterministic TGIDs for startup diagnostics.
func snapshotPIDs(snapshots []processSnapshot) []uint32 {
	result := make([]uint32, len(snapshots))
	for index, snapshot := range snapshots {
		result[index] = snapshot.pid
	}
	return result
}
