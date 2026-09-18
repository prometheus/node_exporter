package securityaudit

import (
	"reflect"
	"testing"
)

// TestSelectProcessScope verifies roots include every descendant but not unrelated processes.
func TestSelectProcessScope(t *testing.T) {
	snapshots := map[uint32]processSnapshot{
		1:  {pid: 1, ppid: 0},
		10: {pid: 10, ppid: 1},
		11: {pid: 11, ppid: 10},
		12: {pid: 12, ppid: 11},
		20: {pid: 20, ppid: 1},
	}
	selected, err := selectProcessScope(snapshots, []uint32{10})
	if err != nil {
		t.Fatalf("selectProcessScope() error = %v", err)
	}
	if got := snapshotPIDs(selected); !reflect.DeepEqual(got, []uint32{10, 11, 12}) {
		t.Fatalf("selected PIDs = %v, want [10 11 12]", got)
	}
	if _, err := selectProcessScope(snapshots, []uint32{99}); err == nil {
		t.Fatal("selectProcessScope() accepted a missing root PID")
	}
}

// TestParseStatusIdentity verifies real UID/GID selection from proc status rows.
func TestParseStatusIdentity(t *testing.T) {
	uid, gid := parseStatusIdentity("Name:\ttest\nUid:\t1000\t1001\t1001\t1001\nGid:\t2000\t2001\t2001\t2001\n")
	if uid != 1000 || gid != 2000 {
		t.Fatalf("identity = %d:%d, want 1000:2000", uid, gid)
	}
}
