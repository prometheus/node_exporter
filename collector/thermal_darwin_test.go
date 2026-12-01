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

//go:build !notherm && darwin && cgo

package collector

import (
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

// Apple Silicon does not implement IOPMCopyCPUPowerStatus, so fetchCPUPowerStatus
// reports errNoCPUPowerStatus there. That is an expected condition and must not
// abort the collector, otherwise the temperature sensors, which are read after
// the CPU power status, are never collected.
func TestThermalUpdateWithoutCPUPowerStatus(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	c, err := NewThermCollector(logger)
	if err != nil {
		t.Fatalf("failed to create collector: %v", err)
	}

	ch := make(chan prometheus.Metric, 1024)
	err = c.Update(ch)
	close(ch)

	if errors.Is(err, errNoCPUPowerStatus) {
		t.Fatal("Update returned errNoCPUPowerStatus; a system without CPU power status must still collect temperatures")
	}
	if err != nil {
		t.Fatalf("Update failed: %v", err)
	}
}

func TestThermalState(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	c, err := NewThermCollector(logger)
	if err != nil {
		t.Fatal(err)
	}
	registry := prometheus.NewRegistry()
	registry.MustRegister(NodeCollector{Collectors: map[string]Collector{thermal: c}, logger: logger})
	families, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		if family.GetName() != "node_thermal_state" {
			continue
		}
		var states []string
		active := 0
		for _, m := range family.GetMetric() {
			if len(m.Label) != 1 || m.Label[0].GetName() != "state" || m.Gauge == nil {
				t.Fatalf("expected a gauge with a state label, got %v", m)
			}
			states = append(states, m.Label[0].GetValue())
			switch v := m.Gauge.GetValue(); v {
			case 1:
				active++
			case 0:
			default:
				t.Errorf("expected 0 or 1, got %v", v)
			}
		}
		slices.Sort(states)
		if want := []string{"critical", "fair", "nominal", "serious", "unknown"}; !slices.Equal(states, want) || active != 1 {
			t.Errorf("got states %v (%d active), want %v with exactly one active", states, active, want)
		}
		return
	}
	t.Fatal("missing node_thermal_state")
}

func TestThermalStateIndex(t *testing.T) {
	c := thermCollector{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	for value, want := range map[int]string{
		-1: "unknown",
		0:  "nominal",
		1:  "fair",
		2:  "serious",
		3:  "critical",
		4:  "unknown",
		42: "unknown",
	} {
		if got := thermalStateNames[c.thermalStateIndex(value)]; got != want {
			t.Errorf("thermal state %d: got %q, want %q", value, got, want)
		}
	}
}

// Several IOHID services report the same product name, so the collector must
// qualify the colliding ones. Duplicate label sets are rejected by the registry
// and fail the whole scrape.
func TestThermalTemperaturesAreUnique(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	c, err := NewThermCollector(logger)
	if err != nil {
		t.Fatalf("failed to create collector: %v", err)
	}

	ch := make(chan prometheus.Metric, 4096)
	if err := c.Update(ch); err != nil {
		t.Fatalf("Update failed: %v", err)
	}
	close(ch)

	seen := make(map[string]struct{})
	for m := range ch {
		var pb dto.Metric
		if err := m.Write(&pb); err != nil {
			t.Fatalf("cannot read metric: %v", err)
		}

		var key strings.Builder
		key.WriteString(m.Desc().String())
		for _, l := range pb.GetLabel() {
			key.WriteString("," + l.GetName() + "=" + l.GetValue())
		}

		id := key.String()
		if _, duplicate := seen[id]; duplicate {
			t.Errorf("duplicate metric collected: %s", id)
		}
		seen[id] = struct{}{}
	}
}
