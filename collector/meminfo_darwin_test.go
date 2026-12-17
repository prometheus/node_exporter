// Copyright The Prometheus Authors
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

//go:build !nomeminfo

package collector

import (
	"io"
	"log/slog"
	"testing"
)

func TestMemInfoMemorystatus(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	collector, err := NewMeminfoCollector(logger)
	if err != nil {
		t.Fatal(err)
	}

	memInfo, err := collector.(*meminfoCollector).getMemInfo()
	if err != nil {
		t.Fatal(err)
	}

	level, ok := memInfo["memorystatus_level"]
	if !ok {
		t.Fatal("missing memorystatus_level")
	}
	if level > 100 {
		t.Errorf("want memorystatus_level to be a percentage, got %v", level)
	}

	pressureLevel, ok := memInfo["memorystatus_vm_pressure_level"]
	if !ok {
		t.Fatal("missing memorystatus_vm_pressure_level")
	}
	switch pressureLevel {
	case 1, 2, 4:
	default:
		t.Errorf("want memorystatus_vm_pressure_level to be 1 (normal), 2 (warning) or 4 (critical), got %v", pressureLevel)
	}
}
