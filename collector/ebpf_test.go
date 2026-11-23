package collector

import (
	"context"
	"errors"
	stdlog "log"
	"reflect"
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
		"collector.ebpf.output-retention-days",
		"collector.ebpf.ringbuf-size",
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
	*ebpfOutputRetentionDays = "not-a-day-count"
	*ebpfRingbufSize = "not-a-size"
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
	*ebpfOutputRetentionDays = "7"
	*ebpfRingbufSize = "64MB"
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
	retentionDays := "7"
	want := securityaudit.Config{
		PIDs: "42,7", Modules: "proc,network", Output: "audit.jsonl", OutputMaxSize: "512MB", StatsInterval: "2s",
		RingbufSize: "64MB", OutputRetentionDays: &retentionDays,
		FileRWMode: "aggregate", FileRWAggregateInterval: "10s",
	}
	if !reflect.DeepEqual(received, want) {
		t.Fatalf("config = %#v, want %#v", received, want)
	}
}

// TestConfigureEBPFConfigOverridesCLI verifies an enabled file section is the complete configuration source.
func TestConfigureEBPFConfigOverridesCLI(t *testing.T) {
	restoreEBPFTestState(t)
	*collectorState["ebpf"] = false
	*ebpfPIDs = "999"
	*ebpfModules = "ops"
	*ebpfOutput = "cli.jsonl"
	*ebpfOutputRetentionDays = "30"
	*ebpfRingbufSize = "128MB"

	content := []byte(`{
		"ebpf": {
			"enable": true,
			"pids": "42,7",
			"modules": "proc,network",
			"output": "config.log",
			"outputMaxSize": "512MB",
			"outputRetentionDays": 7,
			"ringbufSize": "64MB",
			"statsInterval": "2s",
			"fileRWMode": "aggregate",
			"fileRWAggregateInterval": "10s"
		}
	}`)
	if err := ConfigureEBPFConfig(content); err != nil {
		t.Fatalf("ConfigureEBPFConfig() error = %v", err)
	}
	if !*collectorState["ebpf"] {
		t.Fatal("config.json did not enable the eBPF collector")
	}

	var received securityaudit.Config
	startEBPFRuntime = func(_ context.Context, cfg securityaudit.Config, _ *stdlog.Logger) (ebpfRuntime, error) {
		received = cfg
		return &fakeEBPFRuntime{}, nil
	}
	if _, err := newEBPFCollector(kitlog.NewNopLogger()); err != nil {
		t.Fatalf("newEBPFCollector() error = %v", err)
	}
	retentionDays := "7"
	want := securityaudit.Config{
		PIDs: "42,7", Modules: "proc,network", Output: "config.log", OutputMaxSize: "512MB", StatsInterval: "2s",
		RingbufSize: "64MB", OutputRetentionDays: &retentionDays,
		FileRWMode: "aggregate", FileRWAggregateInterval: "10s",
	}
	if !reflect.DeepEqual(received, want) {
		t.Fatalf("config = %#v, want %#v", received, want)
	}
}

// TestConfigureEBPFConfigUsesDefaults verifies omitted fields do not inherit CLI auxiliary values.
func TestConfigureEBPFConfigUsesDefaults(t *testing.T) {
	restoreEBPFTestState(t)
	*ebpfPIDs = "999"
	*ebpfModules = "ssh"
	*ebpfOutputMaxSize = "2GB"
	*ebpfOutputRetentionDays = "30"
	*ebpfRingbufSize = "128MB"

	for name, content := range map[string][]byte{
		"missing": []byte(`{"ebpf":{"enable":true}}`),
		"null":    []byte(`{"ebpf":{"enable":true,"output":null,"outputRetentionDays":null}}`),
		"blank":   []byte(`{"ebpf":{"enable":true,"output":"  "}}`),
	} {
		t.Run(name, func(t *testing.T) {
			if err := ConfigureEBPFConfig(content); err != nil {
				t.Fatalf("ConfigureEBPFConfig() error = %v", err)
			}
			want := securityaudit.DefaultConfig()
			want.Output = defaultEBPFFileOutput
			if ebpfConfigOverride == nil || *ebpfConfigOverride != want {
				t.Fatalf("config override = %#v, want %#v", ebpfConfigOverride, want)
			}
		})
	}

	if err := ConfigureEBPFConfig([]byte(`{"ebpf":{"enable":true,"output":"-"}}`)); err != nil {
		t.Fatalf("ConfigureEBPFConfig(stdout) error = %v", err)
	}
	if ebpfConfigOverride == nil || ebpfConfigOverride.Output != "-" {
		t.Fatalf("explicit stdout output = %#v, want -", ebpfConfigOverride)
	}
}

// TestConfigureEBPFConfigDisabledPreservesCLI verifies a disabled or absent section does not override startup flags.
func TestConfigureEBPFConfigDisabledPreservesCLI(t *testing.T) {
	restoreEBPFTestState(t)
	*collectorState["ebpf"] = true
	ebpfConfigOverride = nil

	for _, content := range [][]byte{
		[]byte(`{"process":{"enable":1}}`),
		[]byte(`{"ebpf":{"enable":false,"output":42}}`),
		[]byte(`{"ebpf":{"enable":false,"ringbufSize":42}}`),
		[]byte(`{"ebpf":{"enable":false,"outputRetentionDays":"invalid"}}`),
	} {
		if err := ConfigureEBPFConfig(content); err != nil {
			t.Fatalf("ConfigureEBPFConfig() error = %v", err)
		}
		if !*collectorState["ebpf"] || ebpfConfigOverride != nil {
			t.Fatalf("disabled config changed CLI state: enabled=%v override=%#v", *collectorState["ebpf"], ebpfConfigOverride)
		}
	}
}

// TestConfigureEBPFConfigRejectsWrongTypes verifies malformed eBPF fields do not replace CLI state.
func TestConfigureEBPFConfigRejectsInvalidFields(t *testing.T) {
	restoreEBPFTestState(t)
	*collectorState["ebpf"] = false
	ebpfConfigOverride = nil

	for _, content := range []string{
		`{"ebpf":{"enable":true,"output":42}}`,
		`{"ebpf":{"enable":true,"ringbufSize":42}}`,
		`{"ebpf":{"enable":true,"outputRetentionDays":"3"}}`,
		`{"ebpf":{"enable":true,"outputRetentionDays":1.5}}`,
		`{"ebpf":{"enable":true,"outputRetentionDays":0}}`,
		`{"ebpf":{"enable":true,"outputRetentionDays":-1}}`,
		`{"ebpf":{"enable":true,"outputRetentionDays":2147483648}}`,
	} {
		if err := ConfigureEBPFConfig([]byte(content)); err == nil {
			t.Fatalf("ConfigureEBPFConfig() accepted invalid configuration %s", content)
		}
	}
	if *collectorState["ebpf"] || ebpfConfigOverride != nil {
		t.Fatalf("invalid config changed state: enabled=%v override=%#v", *collectorState["ebpf"], ebpfConfigOverride)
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
	originalOverride := ebpfConfigOverride
	originalEnabled := *collectorState["ebpf"]
	originalRetentionDays := *ebpfOutputRetentionDays
	original := securityaudit.Config{
		PIDs: *ebpfPIDs, Modules: *ebpfModules, Output: *ebpfOutput, OutputMaxSize: *ebpfOutputMaxSize, StatsInterval: *ebpfStatsInterval,
		RingbufSize: *ebpfRingbufSize,
		FileRWMode:  *ebpfFileRWMode, FileRWAggregateInterval: *ebpfFileRWAggregateInterval,
	}
	t.Cleanup(func() {
		startEBPFRuntime = originalStart
		ebpfConfigOverride = originalOverride
		*collectorState["ebpf"] = originalEnabled
		*ebpfPIDs = original.PIDs
		*ebpfModules = original.Modules
		*ebpfOutput = original.Output
		*ebpfOutputMaxSize = original.OutputMaxSize
		*ebpfOutputRetentionDays = originalRetentionDays
		*ebpfRingbufSize = original.RingbufSize
		*ebpfStatsInterval = original.StatsInterval
		*ebpfFileRWMode = original.FileRWMode
		*ebpfFileRWAggregateInterval = original.FileRWAggregateInterval
	})
}
