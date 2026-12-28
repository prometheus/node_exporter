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

//go:build !noinfiniband

package collector

import (
	"io"
	"log/slog"
	"math"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

// testInfiniBandCollector adapts the InfiniBand collector for prometheus.Registry.
type testInfiniBandCollector struct {
	c Collector
}

func (t testInfiniBandCollector) Describe(ch chan<- *prometheus.Desc) {
	prometheus.DescribeByCollect(t, ch)
}

func (t testInfiniBandCollector) Collect(ch chan<- prometheus.Metric) {
	if err := t.c.Update(ch); err != nil {
		panic(err)
	}
}

// The kernel reports hw_counters/lifespan in milliseconds, so fractional
// seconds must survive the conversion to lifespan_seconds.
func TestInfiniBandLifespanSeconds(t *testing.T) {
	prev := *sysPath
	t.Cleanup(func() { *sysPath = prev })
	*sysPath = "fixtures/sys/infiniband/lifespan"

	c, err := NewInfiniBandCollector(slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}

	reg := prometheus.NewRegistry()
	if err := reg.Register(testInfiniBandCollector{c: c}); err != nil {
		t.Fatalf("register: %v", err)
	}
	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}

	got := map[string]float64{}
	for _, fam := range families {
		if fam.GetName() != "node_infiniband_lifespan_seconds" {
			continue
		}
		for _, m := range fam.Metric {
			for _, l := range m.Label {
				if l.GetName() == "port" {
					got[l.GetValue()] = m.GetGauge().GetValue()
				}
			}
		}
	}

	for _, tc := range []struct {
		port string
		want float64
	}{
		{port: "1", want: 0.01}, // 10 ms, the kernel default.
		{port: "2", want: 1.5},  // 1500 ms.
		{port: "3", want: 0},    // 0 ms.
	} {
		value, ok := got[tc.port]
		if !ok {
			t.Errorf("node_infiniband_lifespan_seconds for port %s not found", tc.port)
			continue
		}
		if math.Abs(value-tc.want) > 1e-9 {
			t.Errorf("node_infiniband_lifespan_seconds for port %s = %v, want %v", tc.port, value, tc.want)
		}
	}
}
