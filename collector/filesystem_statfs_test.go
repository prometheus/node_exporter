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
	"io"
	"log/slog"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestStatMountStuck(t *testing.T) {
	oldStatfs, oldTimeout := statfs, *mountTimeout
	defer func() { statfs, *mountTimeout = oldStatfs, oldTimeout }()
	*mountTimeout = 20 * time.Millisecond

	calls := make(chan struct{}, 10)
	release := make(chan struct{})
	statfs = func(_ string, _ *unix.Statfs_t) error {
		calls <- struct{}{}
		<-release
		return nil
	}
	c := &filesystemCollector{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}

	// The second attempt must not start another statfs call.
	for range 2 {
		if _, err := c.statMount("/stuck"); !errors.Is(err, errMountTimeout) {
			t.Fatalf("want %v, got %v", errMountTimeout, err)
		}
	}
	if n := len(calls); n != 1 {
		t.Fatalf("want 1 statfs call, got %d", n)
	}

	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, err := c.statMount("/stuck")
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("mount did not recover: %v", err)
		}
		time.Sleep(time.Millisecond)
	}
}
