package securityaudit

import (
	"flag"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/alecthomas/units"
)

// Config contains the raw eBPF security audit settings supplied by node_exporter.
// Values remain strings so disabled collectors never validate or act on auxiliary flags.
// A nil retention setting uses the default.
type Config struct {
	PIDs                    string
	Output                  string
	OutputMaxSize           string
	OutputRetentionDays     *string
	RingbufSize             string
	StatsInterval           string
	Modules                 string
	FileRWMode              string
	FileRWAggregateInterval string
}

// DefaultOutputRetentionDays is the number of local calendar dates retained by default.
const DefaultOutputRetentionDays = 3

// DefaultConfig returns the compatibility collector's original command-line defaults.
func DefaultConfig() Config {
	return Config{
		PIDs:                    "",
		Output:                  "-",
		OutputMaxSize:           "1GB",
		RingbufSize:             "16MB",
		StatsInterval:           "10s",
		Modules:                 "proc,file,network,ops",
		FileRWMode:              "raw",
		FileRWAggregateInterval: "1s",
	}
}

// runtimeConfig stores validated settings used by one running collector.
type runtimeConfig struct {
	pids                    []uint32
	output                  string
	outputMaxSize           int64
	outputRetentionDays     int
	ringbufSize             uint32
	statsInterval           time.Duration
	modules                 moduleSet
	fileRWMode              string
	fileRWAggregateInterval time.Duration
	sshProfiles             sshProfiles
	sshResolver             *sshProfileResolver
}

// parseConfig validates node_exporter's deferred raw settings before any kernel interaction occurs.
func parseConfig(raw Config) (runtimeConfig, error) {
	args := []string{
		"--pids=" + raw.PIDs,
		"--output=" + raw.Output,
		"--output-max-size=" + raw.OutputMaxSize,
		"--ringbuf-size=" + raw.RingbufSize,
		"--stats-interval=" + raw.StatsInterval,
		"--modules=" + raw.Modules,
		"--file-rw-mode=" + raw.FileRWMode,
		"--file-rw-aggregate-interval=" + raw.FileRWAggregateInterval,
	}
	if raw.OutputRetentionDays != nil {
		args = append(args, "--output-retention-days="+*raw.OutputRetentionDays)
	}
	return parseArgs(args)
}

// parseArgs preserves the standalone collector's validation semantics for migrated tests.
func parseArgs(args []string) (runtimeConfig, error) {
	fs := flag.NewFlagSet("security_audit", flag.ContinueOnError)
	var pidsText string
	var modulesText string
	var outputMaxSizeText string
	var outputRetentionDaysText string
	var ringbufSizeText string
	cfg := runtimeConfig{}
	fs.StringVar(&pidsText, "pids", "", "comma-separated root process IDs (TGIDs); empty means all")
	fs.StringVar(&cfg.output, "output", "-", "JSON Lines output path; - means stdout")
	fs.StringVar(&outputMaxSizeText, "output-max-size", "1GB", "maximum size of each JSON Lines output shard")
	fs.StringVar(&outputRetentionDaysText, "output-retention-days", strconv.Itoa(DefaultOutputRetentionDays),
		"number of local calendar dates of JSON Lines output to retain, including today")
	fs.StringVar(&ringbufSizeText, "ringbuf-size", "16MB", "shared event RingBuffer capacity in bytes; a page-aligned power of two")
	fs.DurationVar(&cfg.statsInterval, "stats-interval", 10*time.Second, "kernel statistics interval; 0 disables periodic output")
	fs.StringVar(&modulesText, "modules", "proc,file,network,ops", "enabled audit modules: proc,file,network,ops,ssh")
	fs.StringVar(&cfg.fileRWMode, "file-rw-mode", "raw", "file read/write output mode: raw or aggregate")
	fs.DurationVar(&cfg.fileRWAggregateInterval, "file-rw-aggregate-interval", time.Second,
		"file read/write aggregate window: 1s, 5s, 10s, 30s, or 60s")
	if err := fs.Parse(args); err != nil {
		return runtimeConfig{}, err
	}
	if fs.NArg() != 0 {
		return runtimeConfig{}, fmt.Errorf("unexpected positional arguments: %s", strings.Join(fs.Args(), " "))
	}

	var err error
	if cfg.pids, err = parsePIDList(pidsText); err != nil {
		return runtimeConfig{}, fmt.Errorf("parse --pids: %w", err)
	}
	if cfg.modules, err = parseModules(modulesText); err != nil {
		return runtimeConfig{}, fmt.Errorf("parse --modules: %w", err)
	}
	if strings.TrimSpace(cfg.output) == "" {
		return runtimeConfig{}, fmt.Errorf("--output cannot be empty")
	}
	outputMaxSize, err := units.ParseBase2Bytes(outputMaxSizeText)
	if err != nil {
		return runtimeConfig{}, fmt.Errorf("parse --output-max-size: %w", err)
	}
	if outputMaxSize <= 0 {
		return runtimeConfig{}, fmt.Errorf("--output-max-size must be greater than zero")
	}
	cfg.outputMaxSize = int64(outputMaxSize)
	retentionDays, err := strconv.ParseInt(outputRetentionDaysText, 10, 32)
	if err != nil || retentionDays <= 0 {
		return runtimeConfig{}, fmt.Errorf("--output-retention-days must be a positive integer")
	}
	cfg.outputRetentionDays = int(retentionDays)
	// Empty values preserve callers and configuration files created before this setting existed.
	if strings.TrimSpace(ringbufSizeText) == "" {
		ringbufSizeText = DefaultConfig().RingbufSize
	}
	ringbufSize, err := units.ParseBase2Bytes(ringbufSizeText)
	if err != nil {
		return runtimeConfig{}, fmt.Errorf("parse --ringbuf-size: %w", err)
	}
	size := int64(ringbufSize)
	pageSize := int64(os.Getpagesize())
	if size < pageSize || size > int64(^uint32(0)) || size&(size-1) != 0 || size%pageSize != 0 {
		return runtimeConfig{}, fmt.Errorf("--ringbuf-size must be a power of two aligned to the system page (%d bytes), between one page and 2GB", pageSize)
	}
	cfg.ringbufSize = uint32(size)
	if cfg.statsInterval < 0 {
		return runtimeConfig{}, fmt.Errorf("--stats-interval cannot be negative")
	}
	if cfg.fileRWMode != "raw" && cfg.fileRWMode != "aggregate" {
		return runtimeConfig{}, fmt.Errorf("--file-rw-mode must be raw or aggregate")
	}
	if !validAggregateInterval(cfg.fileRWAggregateInterval) {
		return runtimeConfig{}, fmt.Errorf("--file-rw-aggregate-interval must be one of 1s, 5s, 10s, 30s, or 60s")
	}
	return cfg, nil
}

// validAggregateInterval keeps the public window set deliberately bounded and predictable.
func validAggregateInterval(interval time.Duration) bool {
	switch interval {
	case time.Second, 5 * time.Second, 10 * time.Second, 30 * time.Second, 60 * time.Second:
		return true
	default:
		return false
	}
}

// aggregateIntervalText preserves the CLI's seconds vocabulary, including 60s instead of 1m0s.
func aggregateIntervalText(interval time.Duration) string {
	return fmt.Sprintf("%ds", int64(interval/time.Second))
}

// parsePIDList converts a comma-separated TGID allowlist into sorted unique values.
func parsePIDList(text string) ([]uint32, error) {
	if strings.TrimSpace(text) == "" {
		return nil, nil
	}

	seen := make(map[uint32]struct{})
	for _, part := range strings.Split(text, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, fmt.Errorf("empty PID item")
		}
		value, err := strconv.ParseUint(part, 10, 32)
		if err != nil || value == 0 {
			return nil, fmt.Errorf("invalid PID %q", part)
		}
		seen[uint32(value)] = struct{}{}
	}

	result := make([]uint32, 0, len(seen))
	for pid := range seen {
		result = append(result, pid)
	}
	sort.Slice(result, func(i, j int) bool { return result[i] < result[j] })
	return result, nil
}
