package securityaudit

import (
	"os"
	"reflect"
	"strconv"
	"testing"
	"time"
)

// TestParseConfig verifies defaults and deterministic PID de-duplication.
func TestParseConfig(t *testing.T) {
	cfg, err := parseArgs([]string{"--pids=42,7,42", "--output=audit.jsonl", "--stats-interval=2s",
		"--output-max-size=512MB", "--modules=file,proc,file", "--file-rw-mode=aggregate", "--file-rw-aggregate-interval=10s"})
	if err != nil {
		t.Fatalf("parseConfig() error = %v", err)
	}
	if !reflect.DeepEqual(cfg.pids, []uint32{7, 42}) {
		t.Fatalf("pids = %v, want [7 42]", cfg.pids)
	}
	if cfg.output != "audit.jsonl" || cfg.outputMaxSize != 512*1024*1024 || cfg.statsInterval != 2*time.Second || cfg.fileRWMode != "aggregate" ||
		cfg.fileRWAggregateInterval != 10*time.Second {
		t.Fatalf("unexpected config: %+v", cfg)
	}
	if got := cfg.modules.names(); !reflect.DeepEqual(got, []string{"proc", "file"}) {
		t.Fatalf("modules = %v, want [proc file]", got)
	}
}

// TestParseConfigDefaults verifies compatibility defaults keep sensitive SSH capture opt-in.
func TestParseConfigDefaults(t *testing.T) {
	cfg, err := parseArgs(nil)
	if err != nil {
		t.Fatalf("parseConfig() error = %v", err)
	}
	if cfg.modules != defaultModules || cfg.outputMaxSize != 1024*1024*1024 || cfg.fileRWMode != "raw" || cfg.fileRWAggregateInterval != time.Second {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	if cfg.modules.enabled(moduleSSH) {
		t.Fatal("SSH module must remain explicit opt-in")
	}
	if cfg.ringbufSize != 16<<20 {
		t.Fatalf("ringbufSize = %d, want %d", cfg.ringbufSize, 16<<20)
	}
	if cfg.outputRetentionDays != 3 {
		t.Fatalf("outputRetentionDays = %d, want 3", cfg.outputRetentionDays)
	}
}

// TestParseConfigRingbufSize checks units, legacy defaults and the kernel map size constraints.
func TestParseConfigRingbufSize(t *testing.T) {
	for input, want := range map[string]uint32{
		"": 16 << 20, "  ": 16 << 20,
		"16MB": 16 << 20, "64MB": 64 << 20, "128MiB": 128 << 20, "2GB": 1 << 31,
		strconv.Itoa(os.Getpagesize()) + "B": uint32(os.Getpagesize()),
	} {
		cfg, err := parseArgs([]string{"--ringbuf-size=" + input})
		if err != nil || cfg.ringbufSize != want {
			t.Fatalf("ringbufSize(%q) = %d, want %d, error=%v", input, cfg.ringbufSize, want, err)
		}
	}
	for _, input := range []string{"0B", "-1MB", "3MB", "4GB", "8GB", "invalid", strconv.Itoa(os.Getpagesize()/2) + "B"} {
		if _, err := parseArgs([]string{"--ringbuf-size=" + input}); err == nil {
			t.Fatalf("invalid ringbuf size %q accepted", input)
		}
	}
	legacy := DefaultConfig()
	legacy.RingbufSize = ""
	if cfg, err := parseConfig(legacy); err != nil || cfg.ringbufSize != 16<<20 {
		t.Fatalf("legacy Config ringbufSize = %d, error=%v", cfg.ringbufSize, err)
	}
}

// TestParseConfigAcceptsSSH verifies the sensitive terminal reader can be selected independently.
func TestParseConfigAcceptsSSH(t *testing.T) {
	cfg, err := parseArgs([]string{"--modules=ssh"})
	if err != nil {
		t.Fatalf("parseConfig() error = %v", err)
	}
	if cfg.modules != moduleSSH {
		t.Fatalf("modules = %v, want ssh only", cfg.modules.names())
	}
}

// TestParseConfigAcceptsOutputSizes verifies human-readable binary size values.
func TestParseConfigAcceptsOutputSizes(t *testing.T) {
	for input, want := range map[string]int64{
		"512MB": 512 * 1024 * 1024,
		"1GB":   1024 * 1024 * 1024,
		"2GiB":  2 * 1024 * 1024 * 1024,
	} {
		cfg, err := parseArgs([]string{"--output-max-size=" + input})
		if err != nil {
			t.Errorf("size %s rejected: %v", input, err)
			continue
		}
		if cfg.outputMaxSize != want {
			t.Errorf("size %s parsed as %d, want %d", input, cfg.outputMaxSize, want)
		}
	}
}

// TestParseConfigAcceptsAggregateIntervals verifies the deliberately small public interval set.
func TestParseConfigAcceptsAggregateIntervals(t *testing.T) {
	for _, interval := range []string{"1s", "5s", "10s", "30s", "60s"} {
		cfg, err := parseArgs([]string{"--file-rw-aggregate-interval=" + interval})
		if err != nil {
			t.Errorf("interval %s rejected: %v", interval, err)
			continue
		}
		want, _ := time.ParseDuration(interval)
		if cfg.fileRWAggregateInterval != want {
			t.Errorf("interval = %s, want %s", cfg.fileRWAggregateInterval, want)
		}
	}
	if got := aggregateIntervalText(60 * time.Second); got != "60s" {
		t.Fatalf("aggregateIntervalText(60s) = %q", got)
	}
}

// TestParseConfigRejectsInvalidValues verifies failures occur before kernel access.
func TestParseConfigRejectsInvalidValues(t *testing.T) {
	for _, args := range [][]string{
		{"--pids=0"},
		{"--pids=1,,2"},
		{"--output="},
		{"--output-max-size=0B"},
		{"--output-max-size=-1GB"},
		{"--output-max-size=invalid"},
		{"--output-retention-days="},
		{"--output-retention-days=0"},
		{"--output-retention-days=-1"},
		{"--output-retention-days=1.5"},
		{"--output-retention-days=2147483648"},
		{"--stats-interval=-1s"},
		{"--modules="},
		{"--modules=proc,unknown"},
		{"--modules=Proc"},
		{"--file-rw-mode=invalid"},
		{"--file-rw-aggregate-interval=500ms"},
		{"--file-rw-aggregate-interval=2s"},
		{"--file-rw-aggregate-interval=61s"},
		{"--file-event-mode=aggregate"},
		{"--file-rw-aggerate-intervals=10s"},
		{"unexpected"},
	} {
		if _, err := parseArgs(args); err == nil {
			t.Fatalf("parseConfig(%v) succeeded, want error", args)
		}
	}
}

// TestParseConfigUsesRawModuleSettings verifies the node_exporter seam preserves every setting.
func TestParseConfigUsesRawModuleSettings(t *testing.T) {
	retentionDays := "7"
	raw := Config{
		PIDs:                    "42,7,42",
		Output:                  "audit.jsonl",
		OutputMaxSize:           "512MB",
		OutputRetentionDays:     &retentionDays,
		StatsInterval:           "2s",
		Modules:                 "file,proc,file",
		FileRWMode:              "aggregate",
		FileRWAggregateInterval: "10s",
	}
	cfg, err := parseConfig(raw)
	if err != nil {
		t.Fatalf("parseConfig() error = %v", err)
	}
	if !reflect.DeepEqual(cfg.pids, []uint32{7, 42}) || cfg.output != "audit.jsonl" ||
		cfg.outputMaxSize != 512*1024*1024 || cfg.outputRetentionDays != 7 || cfg.statsInterval != 2*time.Second || cfg.fileRWMode != "aggregate" ||
		cfg.fileRWAggregateInterval != 10*time.Second {
		t.Fatalf("parseConfig() = %#v", cfg)
	}
	if got := cfg.modules.names(); !reflect.DeepEqual(got, []string{"proc", "file"}) {
		t.Fatalf("modules = %v, want [proc file]", got)
	}
}
