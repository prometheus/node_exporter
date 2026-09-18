package collector

import (
	"context"
	"errors"
	stdlog "log"
	"testing"

	"github.com/alecthomas/kingpin/v2"
	securityaudit "github.com/chaolihf/node_exporter/collector/security_audit"
	kitlog "github.com/go-kit/log"
	"github.com/prometheus/client_golang/prometheus"
)

type fakeEBPFRuntime struct {
	err error
}

// Err returns the configured terminal state for adapter tests.
func (runtime *fakeEBPFRuntime) Err() error {
	return runtime.err
}

// TestEBPFCollectorDefaultsDisabled locks the opt-in safety contract.
func TestEBPFCollectorDefaultsDisabled(t *testing.T) {
	enabled, ok := collectorState["ebpf"]
	if !ok {
		t.Fatal("ebpf collector is not registered")
	}
	if *enabled {
		t.Fatal("ebpf collector is enabled by default")
	}
}

// TestEBPFFlagsRegistered verifies the complete namespaced startup interface is discoverable.
func TestEBPFFlagsRegistered(t *testing.T) {
	names := []string{
		"collector.ebpf",
		"collector.ebpf.pids",
		"collector.ebpf.modules",
		"collector.ebpf.output",
		"collector.ebpf.output-max-size",
		"collector.ebpf.stats-interval",
		"collector.ebpf.file-rw-mode",
		"collector.ebpf.file-rw-aggregate-interval",
	}
	for _, name := range names {
		if kingpin.CommandLine.GetFlag(name) == nil {
			t.Errorf("startup flag %q is not registered", name)
		}
	}
}

// TestDisabledEBPFDoesNotValidateAuxiliaryFlags verifies opt-out avoids all runtime interaction.
func TestDisabledEBPFDoesNotValidateAuxiliaryFlags(t *testing.T) {
	restoreEBPFTestState(t)
	originalStates := make(map[string]bool, len(collectorState))
	for name, state := range collectorState {
		originalStates[name] = *state
		*state = false
	}
	t.Cleanup(func() {
		for name, enabled := range originalStates {
			*collectorState[name] = enabled
		}
	})

	*ebpfPIDs = "not-a-pid"
	*ebpfModules = "unknown"
	*ebpfOutput = ""
	*ebpfOutputMaxSize = "not-a-size"
	*ebpfStatsInterval = "not-a-duration"
	*ebpfFileRWMode = "unknown"
	*ebpfFileRWAggregateInterval = "not-a-duration"
	called := false
	startEBPFRuntime = func(context.Context, securityaudit.Config, *stdlog.Logger) (ebpfRuntime, error) {
		called = true
		return nil, errors.New("must not start")
	}

	created, err := NewNodeCollector(kitlog.NewNopLogger())
	if err != nil {
		t.Fatalf("NewNodeCollector() error with all collectors disabled = %v", err)
	}
	if len(created.Collectors) != 0 {
		t.Fatalf("enabled collectors = %v, want none", created.Collectors)
	}
	if called {
		t.Fatal("disabled eBPF collector validated or started auxiliary configuration")
	}
}

// TestNewEBPFCollectorPassesNamespacedSettings verifies all deferred values reach the deep module.
func TestNewEBPFCollectorPassesNamespacedSettings(t *testing.T) {
	restoreEBPFTestState(t)
	*ebpfPIDs = "42,7"
	*ebpfModules = "proc,network"
	*ebpfOutput = "audit.jsonl"
	*ebpfOutputMaxSize = "512MB"
	*ebpfStatsInterval = "2s"
	*ebpfFileRWMode = "aggregate"
	*ebpfFileRWAggregateInterval = "10s"

	var received securityaudit.Config
	startEBPFRuntime = func(_ context.Context, cfg securityaudit.Config, _ *stdlog.Logger) (ebpfRuntime, error) {
		received = cfg
		return &fakeEBPFRuntime{}, nil
	}
	created, err := newEBPFCollector(kitlog.NewNopLogger())
	if err != nil {
		t.Fatalf("newEBPFCollector() error = %v", err)
	}
	if err := created.Update(make(chan prometheus.Metric)); err != nil {
		t.Fatalf("Update() error = %v", err)
	}
	want := securityaudit.Config{
		PIDs: "42,7", Modules: "proc,network", Output: "audit.jsonl", OutputMaxSize: "512MB", StatsInterval: "2s",
		FileRWMode: "aggregate", FileRWAggregateInterval: "10s",
	}
	if received != want {
		t.Fatalf("config = %#v, want %#v", received, want)
	}
}

// TestNewEBPFCollectorDegradesOnStartupFailure verifies eBPF cannot abort node_exporter startup.
func TestNewEBPFCollectorDegradesOnStartupFailure(t *testing.T) {
	restoreEBPFTestState(t)
	startupErr := errors.New("BTF unavailable")
	startEBPFRuntime = func(context.Context, securityaudit.Config, *stdlog.Logger) (ebpfRuntime, error) {
		return nil, startupErr
	}
	created, err := newEBPFCollector(kitlog.NewNopLogger())
	if err != nil {
		t.Fatalf("newEBPFCollector() propagated optional startup error: %v", err)
	}
	if err := created.Update(make(chan prometheus.Metric)); !errors.Is(err, startupErr) {
		t.Fatalf("Update() error = %v, want %v", err, startupErr)
	}
}

// TestEBPFCollectorReportsRuntimeFailure verifies asynchronous failures reach scrape health.
func TestEBPFCollectorReportsRuntimeFailure(t *testing.T) {
	runtimeErr := errors.New("ring buffer closed")
	collector := &ebpfCollector{runtime: &fakeEBPFRuntime{err: runtimeErr}}
	if err := collector.Update(make(chan prometheus.Metric)); !errors.Is(err, runtimeErr) {
		t.Fatalf("Update() error = %v, want %v", err, runtimeErr)
	}
}

// restoreEBPFTestState isolates global Kingpin values and the internal runtime seam.
func restoreEBPFTestState(t *testing.T) {
	t.Helper()
	originalStart := startEBPFRuntime
	original := securityaudit.Config{
		PIDs: *ebpfPIDs, Modules: *ebpfModules, Output: *ebpfOutput, OutputMaxSize: *ebpfOutputMaxSize, StatsInterval: *ebpfStatsInterval,
		FileRWMode: *ebpfFileRWMode, FileRWAggregateInterval: *ebpfFileRWAggregateInterval,
	}
	t.Cleanup(func() {
		startEBPFRuntime = originalStart
		*ebpfPIDs = original.PIDs
		*ebpfModules = original.Modules
		*ebpfOutput = original.Output
		*ebpfOutputMaxSize = original.OutputMaxSize
		*ebpfStatsInterval = original.StatsInterval
		*ebpfFileRWMode = original.FileRWMode
		*ebpfFileRWAggregateInterval = original.FileRWAggregateInterval
	})
}
