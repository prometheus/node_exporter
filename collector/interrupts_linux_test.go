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

//go:build !nointerrupts

package collector

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

func TestInterrupts(t *testing.T) {
	file, err := os.Open("fixtures/proc/interrupts")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	interrupts, err := parseInterrupts(file)
	if err != nil {
		t.Fatal(err)
	}

	if want, got := "5031", interrupts["NMI"].values[1]; want != got {
		t.Errorf("want interrupts value %s, got %s", want, got)
	}

	if want, got := "4968", interrupts["NMI"].values[3]; want != got {
		t.Errorf("want interrupts value %s, got %s", want, got)
	}

	if want, got := "IR-IO-APIC-edge", interrupts["12"].info; want != got {
		t.Errorf("want interrupts info %s, got %s", want, got)
	}

	if want, got := "i8042", interrupts["12"].devices; want != got {
		t.Errorf("want interrupts devices %s, got %s", want, got)
	}
}

// https://github.com/prometheus/node_exporter/issues/2557
// On aarch64 the interrupts file can have zero spaces between the label of
// the row and the first value if the value is large
func TestInterruptsArm(t *testing.T) {
	file, err := os.Open("fixtures/proc/interrupts_aarch64")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	interrupts, err := parseInterrupts(file)
	if err != nil {
		t.Fatal(err)
	}

	if _, ok := interrupts["IPI0"]; !ok {
		t.Errorf("IPI0 label not found in interrupts")
	}
}

// /proc/interrupts only has columns for the online CPUs, so the CPU numbers
// have to be taken from the header.
func TestInterruptsOfflineCPU(t *testing.T) {
	file, err := os.Open("fixtures/proc/interrupts_offline_cpu")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	interrupts, err := parseInterrupts(file)
	if err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"1", "NMI"} {
		intr, ok := interrupts[name]
		if !ok {
			t.Fatalf("interrupt %s not found", name)
		}
		if want, got := []string{"0", "2", "3"}, intr.cpus; !slices.Equal(want, got) {
			t.Errorf("want interrupt %s cpus %v, got %v", name, want, got)
		}
	}

	if want, got := "6211", interrupts["NMI"].values[1]; want != got {
		t.Errorf("want interrupts value %s, got %s", want, got)
	}
}

func TestInterruptsOfflineCPUUpdate(t *testing.T) {
	data, err := os.ReadFile("fixtures/proc/interrupts_offline_cpu")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "interrupts"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	oldProcPath := *procPath
	*procPath = dir
	defer func() { *procPath = oldProcPath }()

	c := &interruptsCollector{
		desc: typedDesc{prometheus.NewDesc(
			namespace+"_interrupts_total",
			"Interrupt details.",
			interruptLabelNames, nil,
		), prometheus.CounterValue},
		logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		nameFilter:   newDeviceFilter("", ""),
		includeZeros: true,
	}

	ch := make(chan prometheus.Metric)
	errCh := make(chan error, 1)
	go func() {
		errCh <- c.Update(ch)
		close(ch)
	}()

	var nmiCPUs []string
	for m := range ch {
		var pb dto.Metric
		if err := m.Write(&pb); err != nil {
			t.Fatal(err)
		}
		labels := map[string]string{}
		for _, l := range pb.GetLabel() {
			labels[l.GetName()] = l.GetValue()
		}
		if labels["type"] == "NMI" {
			nmiCPUs = append(nmiCPUs, labels["cpu"])
		}
	}
	if err := <-errCh; err != nil {
		t.Fatal(err)
	}

	slices.Sort(nmiCPUs)
	if want := []string{"0", "2", "3"}; !slices.Equal(want, nmiCPUs) {
		t.Errorf("want NMI cpu labels %v, got %v", want, nmiCPUs)
	}
}
