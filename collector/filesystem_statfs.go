// Copyright 2026 The Prometheus Authors
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

//go:build (linux || freebsd || openbsd || dragonfly) && !nofilesystem

package collector

import (
	"errors"
	"sync"
	"time"

	"github.com/alecthomas/kingpin/v2"
	"golang.org/x/sys/unix"
)

var mountTimeout = kingpin.Flag("collector.filesystem.mount-timeout",
	"how long to wait for a mount to respond before marking it as stale").
	Hidden().Default("5s").Duration()

var statWorkerCount = kingpin.Flag("collector.filesystem.stat-workers",
	"how many stat calls to process simultaneously").
	Hidden().Default("4").Int()

var (
	stuckMounts    = make(map[string]struct{})
	stuckMountsMtx = &sync.Mutex{}

	errMountTimeout = errors.New("mountpoint timeout")

	statfs = unix.Statfs // Replaced in tests.
)

// statMount calls statfs(2) on a mount point, waiting at most mountTimeout.
// statfs(2) can block indefinitely, for instance on an unreachable NFS server.
// A mount that times out is marked as stuck and fails immediately, without
// another statfs(2) call, until the outstanding call returns.
func (c *filesystemCollector) statMount(mountPoint string) (unix.Statfs_t, error) {
	stuckMountsMtx.Lock()
	_, stuck := stuckMounts[mountPoint]
	stuckMountsMtx.Unlock()
	if stuck {
		c.logger.Debug("Mount point is in an unresponsive state", "mountpoint", mountPoint)
		return unix.Statfs_t{}, errMountTimeout
	}

	type result struct {
		buf unix.Statfs_t
		err error
	}
	done := make(chan result, 1)
	go func() {
		var r result
		r.err = statfs(rootfsFilePath(mountPoint), &r.buf)

		stuckMountsMtx.Lock()
		defer stuckMountsMtx.Unlock()
		done <- r
		if _, ok := stuckMounts[mountPoint]; ok {
			c.logger.Debug("Mount point has recovered, monitoring will resume", "mountpoint", mountPoint)
			delete(stuckMounts, mountPoint)
		}
	}()

	select {
	case r := <-done:
		return r.buf, r.err
	case <-time.After(*mountTimeout):
	}

	stuckMountsMtx.Lock()
	defer stuckMountsMtx.Unlock()
	select {
	case r := <-done:
		// The call returned just after the timeout, so the mount isn't stuck.
		return r.buf, r.err
	default:
		c.logger.Debug("Mount point timed out, it is being labeled as stuck and will not be monitored", "mountpoint", mountPoint)
		stuckMounts[mountPoint] = struct{}{}
		return unix.Statfs_t{}, errMountTimeout
	}
}
