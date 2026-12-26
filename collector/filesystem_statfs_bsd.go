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

//go:build (freebsd || openbsd || dragonfly) && !nofilesystem

package collector

import "sync"

// statMounts fills in the current usage of each filesystem in stats.
func (c *filesystemCollector) statMounts(stats []filesystemStats) {
	// MNT_NOWAIT returns the kernel's cached statistics, which may never be
	// updated, so ask each filesystem for its current ones.
	var wg sync.WaitGroup
	workers := make(chan struct{}, max(*statWorkerCount, 1))
	for i := range stats {
		workers <- struct{}{}
		wg.Go(func() {
			defer func() { <-workers }()
			s := &stats[i]
			fs, err := c.statMount(s.labels.mountPoint)
			if err != nil {
				c.logger.Debug("Error on statfs() system call", "mountpoint", s.labels.mountPoint, "err", err)
				s.labels.deviceError = err.Error()
				s.deviceError = 1
				return
			}
			s.setUsage(&fs)
		})
	}
	wg.Wait()
}
