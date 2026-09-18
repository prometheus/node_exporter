package collector

import (
	"context"
	"fmt"
	stdlog "log"

	"github.com/alecthomas/kingpin/v2"
	securityaudit "github.com/chaolihf/node_exporter/collector/security_audit"
	kitlog "github.com/go-kit/log"
	"github.com/go-kit/log/level"
	"github.com/prometheus/client_golang/prometheus"
)

var ebpfDefaultConfig = securityaudit.DefaultConfig()

var (
	ebpfPIDs = kingpin.Flag(
		"collector.ebpf.pids",
		"Comma-separated root process IDs (TGIDs); empty means all processes.",
	).Default(ebpfDefaultConfig.PIDs).String()
	ebpfModules = kingpin.Flag(
		"collector.ebpf.modules",
		"Enabled security audit modules: proc,file,network,ops.",
	).Default(ebpfDefaultConfig.Modules).String()
	ebpfOutput = kingpin.Flag(
		"collector.ebpf.output",
		"JSON Lines output path; - means stdout.",
	).Default(ebpfDefaultConfig.Output).String()
	ebpfOutputMaxSize = kingpin.Flag(
		"collector.ebpf.output-max-size",
		"Maximum size of each JSON Lines output shard; units use binary multipliers.",
	).Default(ebpfDefaultConfig.OutputMaxSize).String()
	ebpfStatsInterval = kingpin.Flag(
		"collector.ebpf.stats-interval",
		"Kernel statistics interval; 0 disables periodic output.",
	).Default(ebpfDefaultConfig.StatsInterval).String()
	ebpfFileRWMode = kingpin.Flag(
		"collector.ebpf.file-rw-mode",
		"File read/write output mode: raw or aggregate.",
	).Default(ebpfDefaultConfig.FileRWMode).String()
	ebpfFileRWAggregateInterval = kingpin.Flag(
		"collector.ebpf.file-rw-aggregate-interval",
		"File read/write aggregate window: 1s, 5s, 10s, 30s, or 60s.",
	).Default(ebpfDefaultConfig.FileRWAggregateInterval).String()
)

type ebpfRuntime interface {
	Err() error
}

var startEBPFRuntime = func(ctx context.Context, cfg securityaudit.Config, logger *stdlog.Logger) (ebpfRuntime, error) {
	return securityaudit.Start(ctx, cfg, logger)
}

// ebpfCollector adapts the continuously running security audit module to node_exporter's health contract.
type ebpfCollector struct {
	runtime    ebpfRuntime
	startupErr error
}

func init() {
	registerCollector("ebpf", defaultDisabled, newEBPFCollector)
}

// newEBPFCollector validates and starts eBPF only after the default-disabled collector is enabled.
func newEBPFCollector(logger kitlog.Logger) (Collector, error) {
	cfg := securityaudit.Config{
		PIDs:                    *ebpfPIDs,
		Modules:                 *ebpfModules,
		Output:                  *ebpfOutput,
		OutputMaxSize:           *ebpfOutputMaxSize,
		StatsInterval:           *ebpfStatsInterval,
		FileRWMode:              *ebpfFileRWMode,
		FileRWAggregateInterval: *ebpfFileRWAggregateInterval,
	}
	stdlibLogger := stdlog.New(kitlog.NewStdlibAdapter(logger), "", 0)
	runtime, err := startEBPFRuntime(context.Background(), cfg, stdlibLogger)
	if err != nil {
		// eBPF is optional: preserve OneAgent and all other node_exporter collectors on failure.
		startupErr := fmt.Errorf("start security_audit: %w", err)
		level.Error(logger).Log("msg", "eBPF security audit unavailable", "err", startupErr)
		return &ebpfCollector{startupErr: startupErr}, nil
	}
	if runtime == nil {
		startupErr := fmt.Errorf("start security_audit: runtime is nil")
		level.Error(logger).Log("msg", "eBPF security audit unavailable", "err", startupErr)
		return &ebpfCollector{startupErr: startupErr}, nil
	}
	level.Info(logger).Log("msg", "eBPF security audit started")
	return &ebpfCollector{runtime: runtime}, nil
}

// Update exposes only collector health; security audit events continue to the configured JSONL output.
func (collector *ebpfCollector) Update(_ chan<- prometheus.Metric) error {
	if collector.startupErr != nil {
		return collector.startupErr
	}
	if collector.runtime == nil {
		return fmt.Errorf("security_audit runtime is unavailable")
	}
	if err := collector.runtime.Err(); err != nil {
		return fmt.Errorf("security_audit runtime stopped: %w", err)
	}
	return nil
}
