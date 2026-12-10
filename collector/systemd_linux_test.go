// Copyright 2015 The Prometheus Authors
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

//go:build !nosystemd

package collector

import (
	"io"
	"log/slog"
	"regexp"
	"slices"
	"testing"

	"github.com/coreos/go-systemd/v22/dbus"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

// Creates mock UnitLists
func getUnitListFixtures() [][]unit {
	fixture1 := []unit{
		{
			UnitStatus: dbus.UnitStatus{
				Name:        "foo",
				Description: "foo desc",
				LoadState:   "loaded",
				ActiveState: "active",
				SubState:    "running",
				Followed:    "",
				Path:        "/org/freedesktop/systemd1/unit/foo",
				JobId:       0,
				JobType:     "",
				JobPath:     "/",
			},
		},
		{
			UnitStatus: dbus.UnitStatus{
				Name:        "bar",
				Description: "bar desc",
				LoadState:   "not-found",
				ActiveState: "inactive",
				SubState:    "dead",
				Followed:    "",
				Path:        "/org/freedesktop/systemd1/unit/bar",
				JobId:       0,
				JobType:     "",
				JobPath:     "/",
			},
		},
		{
			UnitStatus: dbus.UnitStatus{
				Name:        "foobar",
				Description: "bar desc",
				LoadState:   "not-found",
				ActiveState: "inactive",
				SubState:    "dead",
				Followed:    "",
				Path:        "/org/freedesktop/systemd1/unit/bar",
				JobId:       0,
				JobType:     "",
				JobPath:     "/",
			},
		},
		{
			UnitStatus: dbus.UnitStatus{
				Name:        "baz",
				Description: "bar desc",
				LoadState:   "not-found",
				ActiveState: "inactive",
				SubState:    "dead",
				Followed:    "",
				Path:        "/org/freedesktop/systemd1/unit/bar",
				JobId:       0,
				JobType:     "",
				JobPath:     "/",
			},
		},
	}

	fixture2 := []unit{}

	return [][]unit{fixture1, fixture2}
}

func TestSystemdIgnoreFilter(t *testing.T) {
	fixtures := getUnitListFixtures()
	includePattern := regexp.MustCompile("^foo$")
	excludePattern := regexp.MustCompile("^bar$")
	filtered := filterUnits(fixtures[0], includePattern, excludePattern, slog.New(slog.NewTextHandler(io.Discard, nil)))
	for _, unit := range filtered {
		if excludePattern.MatchString(unit.Name) || !includePattern.MatchString(unit.Name) {
			t.Error(unit.Name, "should not be in the filtered list")
		}
	}
}

func TestSystemdIgnoreFilterDefaultKeepsAll(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	c, err := NewSystemdCollector(logger)
	if err != nil {
		t.Fatal(err)
	}
	fixtures := getUnitListFixtures()
	collector := c.(*systemdCollector)
	filtered := filterUnits(fixtures[0], collector.systemdUnitIncludePattern, collector.systemdUnitExcludePattern, logger)
	// Adjust fixtures by 3 "not-found" units.
	if len(filtered) != len(fixtures[0])-3 {
		t.Error("Default filters removed units")
	}
}

func TestSystemdSummary(t *testing.T) {
	fixtures := getUnitListFixtures()
	summary := summarizeUnits(fixtures[0])

	for _, state := range unitStatesName {
		switch state {
		case "inactive":
			testSummaryHelper(t, state, summary[state], 3.0)
		case "active":
			testSummaryHelper(t, state, summary[state], 1.0)
		default:
			testSummaryHelper(t, state, summary[state], 0.0)
		}
	}
}

func testSummaryHelper(t *testing.T, state string, actual, expected float64) {
	if actual != expected {
		t.Errorf("Summary mode didn't count %s jobs correctly. Actual: %f, expected: %f", state, actual, expected)
	}
}

func newTestSystemdCollector(t *testing.T) *systemdCollector {
	t.Helper()
	c, err := NewSystemdCollector(slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return c.(*systemdCollector)
}

// collectSubStates runs the sub-state collection and returns the sub-state
// values keyed by unit name and then by sub-state label.
func collectSubStates(t *testing.T, c *systemdCollector, units []unit) map[string]map[string]float64 {
	t.Helper()
	ch := make(chan prometheus.Metric, 256)
	c.collectUnitSubStateMetrics(ch, units)
	close(ch)

	got := map[string]map[string]float64{}
	for m := range ch {
		var out dto.Metric
		if err := m.Write(&out); err != nil {
			t.Fatal(err)
		}
		labels := map[string]string{}
		for _, l := range out.GetLabel() {
			labels[l.GetName()] = l.GetValue()
		}
		if len(labels) != 2 {
			t.Errorf("expected labels name and sub_state, got %v", labels)
		}
		if got[labels["name"]] == nil {
			got[labels["name"]] = map[string]float64{}
		}
		if _, dup := got[labels["name"]][labels["sub_state"]]; dup {
			t.Errorf("duplicate series for %v", labels)
		}
		got[labels["name"]][labels["sub_state"]] = out.GetGauge().GetValue()
	}
	return got
}

func TestSystemdUnitSubStateMetrics(t *testing.T) {
	c := newTestSystemdCollector(t)
	cases := []struct {
		unit   unit
		suffix string
	}{
		{unit{UnitStatus: dbus.UnitStatus{Name: "foo.service", ActiveState: "active", SubState: "running"}}, ".service"},
		{unit{UnitStatus: dbus.UnitStatus{Name: "bar.service", ActiveState: "inactive", SubState: "dead"}}, ".service"},
		{unit{UnitStatus: dbus.UnitStatus{Name: "baz.socket", ActiveState: "active", SubState: "listening"}}, ".socket"},
		{unit{UnitStatus: dbus.UnitStatus{Name: "qux.timer", ActiveState: "active", SubState: "waiting"}}, ".timer"},
		{unit{UnitStatus: dbus.UnitStatus{Name: "multi-user.target", ActiveState: "active", SubState: "active"}}, ".target"},
	}
	var units []unit
	for _, tc := range cases {
		units = append(units, tc.unit)
	}
	got := collectSubStates(t, c, units)

	for _, tc := range cases {
		u := tc.unit
		want := unitSubStatesName[tc.suffix]
		if len(got[u.Name]) != len(want) {
			t.Errorf("%s: got %d series, want %d", u.Name, len(got[u.Name]), len(want))
		}
		ones := 0
		for subState, v := range got[u.Name] {
			if !slices.Contains(want, subState) {
				t.Errorf("%s: unexpected sub_state %q", u.Name, subState)
			}
			if v == 1 {
				ones++
				if subState != u.SubState {
					t.Errorf("%s: sub_state %q is set, current is %q", u.Name, subState, u.SubState)
				}
			}
		}
		if ones != 1 {
			t.Errorf("%s: expected exactly one sub_state set to 1, got %d", u.Name, ones)
		}
	}

	if _, ok := got["foo.service"]["listening"]; ok {
		t.Error("service unit must not expose the socket-only sub-state listening")
	}
	if _, ok := got["baz.socket"]["exited"]; ok {
		t.Error("socket unit must not expose the service-only sub-state exited")
	}
}

func TestSystemdUnitSubStateUnknownSubState(t *testing.T) {
	c := newTestSystemdCollector(t)
	units := []unit{
		{UnitStatus: dbus.UnitStatus{Name: "new.service", ActiveState: "active", SubState: "from-the-future"}},
		{UnitStatus: dbus.UnitStatus{Name: "odd.unknown", ActiveState: "active", SubState: "whatever"}},
		{UnitStatus: dbus.UnitStatus{Name: "empty.unknown", ActiveState: "active"}},
	}
	got := collectSubStates(t, c, units)

	if v, ok := got["new.service"]["from-the-future"]; !ok || v != 1 {
		t.Errorf("unknown sub-state of a known type should be exposed with value 1, got %v", got["new.service"])
	}
	if v, ok := got["new.service"]["running"]; !ok || v != 0 {
		t.Errorf("known sub-states should still be exposed with value 0, got %v", got["new.service"])
	}
	if len(got["odd.unknown"]) != 1 || got["odd.unknown"]["whatever"] != 1 {
		t.Errorf("unknown unit type should expose only its current sub-state, got %v", got["odd.unknown"])
	}
	if len(got["empty.unknown"]) != 0 {
		t.Errorf("unit without type or sub-state should expose nothing, got %v", got["empty.unknown"])
	}
}

func TestSystemdUnitSubStatesDoNotRepeat(t *testing.T) {
	for suffix, subStates := range unitSubStatesName {
		seen := map[string]bool{}
		for _, s := range subStates {
			if seen[s] {
				t.Errorf("%s lists sub-state %q twice", suffix, s)
			}
			seen[s] = true
		}
	}
}
