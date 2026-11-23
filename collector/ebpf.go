package collector

import (
	"context"
	"encoding/json"
	"fmt"
	stdlog "log"
	"strconv"
	"strings"

	"github.com/alecthomas/kingpin/v2"
	securityaudit "github.com/chaolihf/node_exporter/collector/security_audit"
	kitlog "github.com/go-kit/log"
	"github.com/go-kit/log/level"
	"github.com/prometheus/client_golang/prometheus"
)

var ebpfDefaultConfig = securityaudit.DefaultConfig()

const defaultEBPFFileOutput = "ebpf-collecotr.log"

type ebpfFileConfig struct {
	Enable                  *bool   `json:"enable"`
	PIDs                    *string `json:"pids"`
	Modules                 *string `json:"modules"`
	Output                  *string `json:"output"`
	OutputMaxSize           *string `json:"outputMaxSize"`
	OutputRetentionDays     *int32  `json:"outputRetentionDays"`
	RingbufSize             *string `json:"ringbufSize"`
	StatsInterval           *string `json:"statsInterval"`
	FileRWMode              *string `json:"fileRWMode"`
	FileRWAggregateInterval *string `json:"fileRWAggregateInterval"`
}

type nodeExporterFileConfig struct {
	EBPF json.RawMessage `json:"ebpf"`
}

var ebpfConfigOverride *securityaudit.Config

var (
	ebpfPIDs = kingpin.Flag(
		"collector.ebpf.pids",
		"Comma-separated root process IDs (TGIDs); empty means all processes.",
	).Default(ebpfDefaultConfig.PIDs).String()
	ebpfModules = kingpin.Flag(
		"collector.ebpf.modules",
		"Enabled security audit modules: proc,file,network,ops,ssh. SSH command capture is opt-in.",
	).Default(ebpfDefaultConfig.Modules).String()
	ebpfOutput = kingpin.Flag(
		"collector.ebpf.output",
		"JSON Lines output path; - means stdout.",
	).Default(ebpfDefaultConfig.Output).String()
	ebpfOutputMaxSize = kingpin.Flag(
		"collector.ebpf.output-max-size",
		"Maximum size of each JSON Lines output shard; units use binary multipliers.",
	).Default(ebpfDefaultConfig.OutputMaxSize).String()
	ebpfOutputRetentionDays = kingpin.Flag(
		"collector.ebpf.output-retention-days",
		"Number of local calendar dates of JSON Lines output to retain, including today.",
	).Default(strconv.Itoa(securityaudit.DefaultOutputRetentionDays)).String()
	ebpfRingbufSize = kingpin.Flag(
		"collector.ebpf.ringbuf-size",
		"Shared event RingBuffer capacity; a page-aligned power of two, e.g. 64MB.",
	).Default(ebpfDefaultConfig.RingbufSize).String()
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

// ConfigureEBPFConfig reads the optional eBPF section from config.json and applies it before collectors start.
func ConfigureEBPFConfig(content []byte) error {
	fileConfig := nodeExporterFileConfig{}
	if err := json.Unmarshal(content, &fileConfig); err != nil {
		return fmt.Errorf("parse eBPF config: %w", err)
	}
	if len(fileConfig.EBPF) == 0 || string(fileConfig.EBPF) == "null" {
		return nil
	}
	activation := struct {
		Enable *bool `json:"enable"`
	}{}
	if err := json.Unmarshal(fileConfig.EBPF, &activation); err != nil {
		return fmt.Errorf("parse eBPF enable setting: %w", err)
	}
	if activation.Enable == nil || !*activation.Enable {
		return nil
	}
	configured := ebpfFileConfig{}
	if err := json.Unmarshal(fileConfig.EBPF, &configured); err != nil {
		return fmt.Errorf("parse enabled eBPF config: %w", err)
	}

	// Config-file mode is a complete configuration source: omitted fields use built-in defaults, not CLI values.
	cfg := securityaudit.DefaultConfig()
	cfg.Output = defaultEBPFFileOutput
	if configured.PIDs != nil {
		cfg.PIDs = *configured.PIDs
	}
	if configured.Modules != nil {
		cfg.Modules = *configured.Modules
	}
	if configured.Output != nil && strings.TrimSpace(*configured.Output) != "" {
		cfg.Output = *configured.Output
	}
	if configured.OutputMaxSize != nil {
		cfg.OutputMaxSize = *configured.OutputMaxSize
	}
	if configured.OutputRetentionDays != nil {
		if *configured.OutputRetentionDays <= 0 {
			return fmt.Errorf("ebpf.outputRetentionDays must be a positive integer")
		}
		retentionDays := strconv.FormatInt(int64(*configured.OutputRetentionDays), 10)
		cfg.OutputRetentionDays = &retentionDays
	}
	if configured.RingbufSize != nil {
		cfg.RingbufSize = *configured.RingbufSize
	}
	if configured.StatsInterval != nil {
		cfg.StatsInterval = *configured.StatsInterval
	}
	if configured.FileRWMode != nil {
		cfg.FileRWMode = *configured.FileRWMode
	}
	if configured.FileRWAggregateInterval != nil {
		cfg.FileRWAggregateInterval = *configured.FileRWAggregateInterval
	}

	enabled, ok := collectorState["ebpf"]
	if !ok || enabled == nil {
		return fmt.Errorf("eBPF collector is not registered")
	}
	ebpfConfigOverride = &cfg
	*enabled = true
	return nil
}

// newEBPFCollector validates and starts eBPF only after the default-disabled collector is enabled.
func newEBPFCollector(logger kitlog.Logger) (Collector, error) {
	retentionDays := *ebpfOutputRetentionDays
	cfg := securityaudit.Config{
		PIDs:                    *ebpfPIDs,
		Modules:                 *ebpfModules,
		Output:                  *ebpfOutput,
		OutputMaxSize:           *ebpfOutputMaxSize,
		OutputRetentionDays:     &retentionDays,
		RingbufSize:             *ebpfRingbufSize,
		StatsInterval:           *ebpfStatsInterval,
		FileRWMode:              *ebpfFileRWMode,
		FileRWAggregateInterval: *ebpfFileRWAggregateInterval,
	}
	if ebpfConfigOverride != nil {
		cfg = *ebpfConfigOverride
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
