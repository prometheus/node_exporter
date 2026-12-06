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

//go:build !nofilesystem

package collector

import (
	"io"
	"log/slog"
	"testing"

	"github.com/alecthomas/kingpin/v2"
)

// TestGetStatsStuckMountsNoRace marks every other mount of the procfs fixture as stuck
// and checks that every call reports one entry per mount.
//
// GetStats used to append the stuck-mount entries to the result slice from the producer
// goroutine while the collector loop appended the worker results to the same slice, so the
// two appends raced: with -race the detector fired, and without it one of the two entries
// was silently dropped, removing a filesystem from the scrape.
func TestGetStatsStuckMountsNoRace(t *testing.T) {
	if _, err := kingpin.CommandLine.Parse([]string{"--path.procfs", "./fixtures/proc"}); err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	c := &filesystemCollector{logger: logger}

	mps, err := mountPointDetails(logger)
	if err != nil {
		t.Fatalf("mountPointDetails: %v", err)
	}
	if len(mps) == 0 {
		t.Fatal("fixture yielded no mount points")
	}

	// Mark every other mount as stuck, so the producer goroutine reports entries while the
	// workers are still statting the others.
	stuckMountsMtx.Lock()
	for i := 0; i < len(mps); i += 2 {
		stuckMounts[mps[i].mountPoint] = struct{}{}
	}
	stuckMountsMtx.Unlock()

	t.Cleanup(func() {
		stuckMountsMtx.Lock()
		stuckMounts = make(map[string]struct{})
		stuckMountsMtx.Unlock()
	})

	// The collector drops mounts matching the default filters, so compare against the
	// number of mount points it actually considers rather than len(mps).
	expected := 0
	for _, labels := range mps {
		if c.mountPointFilter.ignored(labels.mountPoint) {
			continue
		}
		if c.fsTypeFilter.ignored(labels.fsType) {
			continue
		}
		expected++
	}
	if expected == 0 {
		t.Skip("every fixture mount point is filtered out")
	}

	for i := range 100 {
		stats, err := c.GetStats()
		if err != nil {
			t.Fatalf("call %d: GetStats: %v", i, err)
		}
		if len(stats) != expected {
			t.Fatalf("call %d: expected %d entries, got %d: a filesystem was dropped from the result", i, expected, len(stats))
		}
	}
}
