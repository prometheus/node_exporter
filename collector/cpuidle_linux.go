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
	"errors"
	"fmt"
	"log/slog"
	"os"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/procfs/sysfs"
)

const cpuidleCollectorSubsystem = "cpuidle"

type cpuidleCollector struct {
	fs     sysfs.FS
	logger *slog.Logger

	timeDesc            *prometheus.Desc
	entriesDesc         *prometheus.Desc
	aboveDesc           *prometheus.Desc
	belowDesc           *prometheus.Desc
	rejectedDesc        *prometheus.Desc
	disabledDesc        *prometheus.Desc
	exitLatencyDesc     *prometheus.Desc
	targetResidencyDesc *prometheus.Desc
}

func init() {
	registerCollector(cpuidleCollectorSubsystem, defaultDisabled, NewCPUIdleCollector)
}

// NewCPUIdleCollector returns a new Collector exposing CPU idle state (C-state)
// statistics from /sys/devices/system/cpu/cpu*/cpuidle/.
func NewCPUIdleCollector(logger *slog.Logger) (Collector, error) {
	fs, err := sysfs.NewFS(*sysPath)
	if err != nil {
		return nil, fmt.Errorf("failed to open sysfs: %w", err)
	}

	// The "name" label is determined by the "cpu" and "state" labels and does
	// not add series. It is exposed so that queries can select states by their
	// symbolic name (e.g. "C6") without joining another metric.
	labels := []string{"cpu", "state", "name"}
	desc := func(name, help string) *prometheus.Desc {
		return prometheus.NewDesc(
			prometheus.BuildFQName(namespace, cpuidleCollectorSubsystem, name),
			help, labels, nil,
		)
	}

	return &cpuidleCollector{
		fs:     fs,
		logger: logger,

		timeDesc: desc("state_time_seconds_total",
			"Total time spent in the idle state, from the sysfs attribute 'time'."),
		entriesDesc: desc("state_entries_total",
			"Number of times the idle state was entered, from the sysfs attribute 'usage'."),
		aboveDesc: desc("state_above_total",
			"Number of times the idle state was entered but the CPU was idle for less than the target residency, so a shallower state would have been a better choice."),
		belowDesc: desc("state_below_total",
			"Number of times the idle state was entered but the CPU was idle long enough that a deeper state would have been a better choice."),
		rejectedDesc: desc("state_rejected_total",
			"Number of times entering the idle state was requested but rejected by the cpuidle driver."),
		disabledDesc: desc("state_disabled",
			"Whether the idle state is disabled for the CPU (1) or enabled (0)."),
		exitLatencyDesc: desc("state_exit_latency_seconds",
			"Exit latency of the idle state in seconds."),
		targetResidencyDesc: desc("state_target_residency_seconds",
			"Minimum time in seconds the CPU has to stay idle for entering the idle state to be worth it."),
	}, nil
}

// Update implements Collector and exposes CPU idle state metrics.
func (c *cpuidleCollector) Update(ch chan<- prometheus.Metric) error {
	states, err := c.fs.SystemCpuidle()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			c.logger.Debug("CPU idle statistics not found", "err", err)
			return ErrNoData
		}
		return fmt.Errorf("failed to read CPU idle statistics: %w", err)
	}

	// The sysfs attributes are in microseconds, convert to seconds.
	const microsecondsPerSecond = 1e6

	for _, s := range states {
		labels := []string{s.CPU, s.State, s.Name}

		counter := func(desc *prometheus.Desc, v *uint64, scale float64) {
			if v != nil {
				ch <- prometheus.MustNewConstMetric(desc, prometheus.CounterValue, float64(*v)/scale, labels...)
			}
		}
		gauge := func(desc *prometheus.Desc, v *uint64, scale float64) {
			if v != nil {
				ch <- prometheus.MustNewConstMetric(desc, prometheus.GaugeValue, float64(*v)/scale, labels...)
			}
		}

		counter(c.timeDesc, s.TimeMicroseconds, microsecondsPerSecond)
		counter(c.entriesDesc, s.Usage, 1)
		counter(c.aboveDesc, s.Above, 1)
		counter(c.belowDesc, s.Below, 1)
		counter(c.rejectedDesc, s.Rejected, 1)
		gauge(c.exitLatencyDesc, s.LatencyMicroseconds, microsecondsPerSecond)
		gauge(c.targetResidencyDesc, s.ResidencyMicroseconds, microsecondsPerSecond)

		if s.Disabled != nil {
			disabled := 0.0
			if *s.Disabled {
				disabled = 1
			}
			ch <- prometheus.MustNewConstMetric(c.disabledDesc, prometheus.GaugeValue, disabled, labels...)
		}
	}

	return nil
}
