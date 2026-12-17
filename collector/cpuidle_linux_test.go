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

//go:build !nocpuidle

package collector

import (
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

type testCPUIdleCollector struct {
	mc Collector
}

func (c testCPUIdleCollector) Collect(ch chan<- prometheus.Metric) {
	c.mc.Update(ch)
}

func (c testCPUIdleCollector) Describe(ch chan<- *prometheus.Desc) {
	prometheus.DescribeByCollect(c, ch)
}

// cpuIdleFixtureMetrics covers a CPU with four states including a disabled
// one (cpu0), a CPU with two states (cpu1), and a CPU from a kernel that does
// not provide the above/below/rejected attributes (cpu2). cpu3 has no cpuidle
// directory.
const cpuIdleFixtureMetrics = `
# HELP node_cpuidle_state_above_total Number of times the idle state was entered but the CPU was idle for less than the target residency, so a shallower state would have been a better choice.
# TYPE node_cpuidle_state_above_total counter
node_cpuidle_state_above_total{cpu="0",name="POLL",state="0"} 0
node_cpuidle_state_above_total{cpu="0",name="C1",state="1"} 412
node_cpuidle_state_above_total{cpu="0",name="C1E",state="2"} 88123
node_cpuidle_state_above_total{cpu="0",name="C6",state="3"} 24243157
node_cpuidle_state_above_total{cpu="1",name="POLL",state="0"} 1
node_cpuidle_state_above_total{cpu="1",name="C6",state="1"} 100
# HELP node_cpuidle_state_below_total Number of times the idle state was entered but the CPU was idle long enough that a deeper state would have been a better choice.
# TYPE node_cpuidle_state_below_total counter
node_cpuidle_state_below_total{cpu="0",name="POLL",state="0"} 3
node_cpuidle_state_below_total{cpu="0",name="C1",state="1"} 77001
node_cpuidle_state_below_total{cpu="0",name="C1E",state="2"} 150444
node_cpuidle_state_below_total{cpu="0",name="C6",state="3"} 0
node_cpuidle_state_below_total{cpu="1",name="POLL",state="0"} 0
node_cpuidle_state_below_total{cpu="1",name="C6",state="1"} 0
# HELP node_cpuidle_state_disabled Whether the idle state is disabled for the CPU (1) or enabled (0).
# TYPE node_cpuidle_state_disabled gauge
node_cpuidle_state_disabled{cpu="0",name="POLL",state="0"} 0
node_cpuidle_state_disabled{cpu="0",name="C1",state="1"} 0
node_cpuidle_state_disabled{cpu="0",name="C1E",state="2"} 1
node_cpuidle_state_disabled{cpu="0",name="C6",state="3"} 0
node_cpuidle_state_disabled{cpu="1",name="POLL",state="0"} 0
node_cpuidle_state_disabled{cpu="1",name="C6",state="1"} 0
node_cpuidle_state_disabled{cpu="2",name="POLL",state="0"} 0
node_cpuidle_state_disabled{cpu="2",name="C2",state="1"} 0
# HELP node_cpuidle_state_entries_total Number of times the idle state was entered, from the sysfs attribute 'usage'.
# TYPE node_cpuidle_state_entries_total counter
node_cpuidle_state_entries_total{cpu="0",name="POLL",state="0"} 9
node_cpuidle_state_entries_total{cpu="0",name="C1",state="1"} 1500123
node_cpuidle_state_entries_total{cpu="0",name="C1E",state="2"} 2300456
node_cpuidle_state_entries_total{cpu="0",name="C6",state="3"} 51200069
node_cpuidle_state_entries_total{cpu="1",name="POLL",state="0"} 17
node_cpuidle_state_entries_total{cpu="1",name="C6",state="1"} 48000000
node_cpuidle_state_entries_total{cpu="2",name="POLL",state="0"} 33
node_cpuidle_state_entries_total{cpu="2",name="C2",state="1"} 60000
# HELP node_cpuidle_state_exit_latency_seconds Exit latency of the idle state in seconds.
# TYPE node_cpuidle_state_exit_latency_seconds gauge
node_cpuidle_state_exit_latency_seconds{cpu="0",name="POLL",state="0"} 0
node_cpuidle_state_exit_latency_seconds{cpu="0",name="C1",state="1"} 9.9999999999999995e-07
node_cpuidle_state_exit_latency_seconds{cpu="0",name="C1E",state="2"} 1.0000000000000001e-05
node_cpuidle_state_exit_latency_seconds{cpu="0",name="C6",state="3"} 0.00013300000000000001
node_cpuidle_state_exit_latency_seconds{cpu="1",name="POLL",state="0"} 0
node_cpuidle_state_exit_latency_seconds{cpu="1",name="C6",state="1"} 0.00013300000000000001
node_cpuidle_state_exit_latency_seconds{cpu="2",name="POLL",state="0"} 0
node_cpuidle_state_exit_latency_seconds{cpu="2",name="C2",state="1"} 1.8e-05
# HELP node_cpuidle_state_rejected_total Number of times entering the idle state was requested but rejected by the cpuidle driver.
# TYPE node_cpuidle_state_rejected_total counter
node_cpuidle_state_rejected_total{cpu="0",name="POLL",state="0"} 0
node_cpuidle_state_rejected_total{cpu="0",name="C1",state="1"} 2
node_cpuidle_state_rejected_total{cpu="0",name="C1E",state="2"} 0
node_cpuidle_state_rejected_total{cpu="0",name="C6",state="3"} 0
node_cpuidle_state_rejected_total{cpu="1",name="POLL",state="0"} 0
node_cpuidle_state_rejected_total{cpu="1",name="C6",state="1"} 0
# HELP node_cpuidle_state_target_residency_seconds Minimum time in seconds the CPU has to stay idle for entering the idle state to be worth it.
# TYPE node_cpuidle_state_target_residency_seconds gauge
node_cpuidle_state_target_residency_seconds{cpu="0",name="POLL",state="0"} 0
node_cpuidle_state_target_residency_seconds{cpu="0",name="C1",state="1"} 1.9999999999999999e-06
node_cpuidle_state_target_residency_seconds{cpu="0",name="C1E",state="2"} 2.0000000000000002e-05
node_cpuidle_state_target_residency_seconds{cpu="0",name="C6",state="3"} 0.00059999999999999995
node_cpuidle_state_target_residency_seconds{cpu="1",name="POLL",state="0"} 0
node_cpuidle_state_target_residency_seconds{cpu="1",name="C6",state="1"} 0.00059999999999999995
node_cpuidle_state_target_residency_seconds{cpu="2",name="POLL",state="0"} 0
node_cpuidle_state_target_residency_seconds{cpu="2",name="C2",state="1"} 3.6000000000000001e-05
# HELP node_cpuidle_state_time_seconds_total Total time spent in the idle state, from the sysfs attribute 'time'.
# TYPE node_cpuidle_state_time_seconds_total counter
node_cpuidle_state_time_seconds_total{cpu="0",name="POLL",state="0"} 0.001024
node_cpuidle_state_time_seconds_total{cpu="0",name="C1",state="1"} 75.432198
node_cpuidle_state_time_seconds_total{cpu="0",name="C1E",state="2"} 912.34567800000002
node_cpuidle_state_time_seconds_total{cpu="0",name="C6",state="3"} 18446744.073709
node_cpuidle_state_time_seconds_total{cpu="1",name="POLL",state="0"} 0.0020479999999999999
node_cpuidle_state_time_seconds_total{cpu="1",name="C6",state="1"} 20000
node_cpuidle_state_time_seconds_total{cpu="2",name="POLL",state="0"} 0.0040959999999999998
node_cpuidle_state_time_seconds_total{cpu="2",name="C2",state="1"} 5
`

func TestCPUIdleMetrics(t *testing.T) {
	*sysPath = "fixtures/sys"

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	c, err := NewCPUIdleCollector(logger)
	if err != nil {
		t.Fatal(err)
	}

	collector := testCPUIdleCollector{mc: c}
	if err := testutil.CollectAndCompare(collector, strings.NewReader(cpuIdleFixtureMetrics)); err != nil {
		t.Fatal(err)
	}
}

// TestCPUIdleNoData checks that a system without any cpuidle directory, for
// example because no cpuidle driver is loaded, is reported as ErrNoData and
// not as a failure.
func TestCPUIdleNoData(t *testing.T) {
	*sysPath = "fixtures/proc"
	defer func() { *sysPath = "fixtures/sys" }()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	c, err := NewCPUIdleCollector(logger)
	if err != nil {
		t.Fatal(err)
	}

	ch := make(chan prometheus.Metric, 1)
	if err := c.Update(ch); err != ErrNoData {
		t.Fatalf("expected ErrNoData, got %v", err)
	}
}
