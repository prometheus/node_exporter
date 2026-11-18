//go:build linux && (amd64 || arm64)

package securityaudit

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/cilium/ebpf"
	"github.com/cilium/ebpf/asm"
	"github.com/cilium/ebpf/features"
)

var traceFSRoots = []string{"/sys/kernel/tracing", "/sys/kernel/debug/tracing"}

// checkSSHCapabilities probes every kernel facility owned exclusively by the SSH module.
func checkSSHCapabilities() error {
	checks := []struct {
		name string
		run  func() error
	}{
		{name: "program_type=tracepoint minimum=4.7", run: func() error {
			return features.HaveProgramType(ebpf.TracePoint)
		}},
		{name: "program_type=raw_tracepoint minimum=4.17", run: func() error {
			return features.HaveProgramType(ebpf.RawTracepoint)
		}},
		{name: "map_type=ringbuf minimum=5.8", run: func() error {
			return features.HaveMapType(ebpf.RingBuf)
		}},
		{name: "program_type=kprobe/uprobe", run: func() error { return features.HaveProgramType(ebpf.Kprobe) }},
		{name: "helper=bpf_probe_read_user_str(uprobe)", run: func() error { return features.HaveProgramHelper(ebpf.Kprobe, asm.FnProbeReadUserStr) }},
		{name: "helper=bpf_ringbuf_output(uprobe)", run: func() error { return features.HaveProgramHelper(ebpf.Kprobe, asm.FnRingbufOutput) }},
		{name: "helper=bpf_probe_read_user minimum=5.5", run: func() error {
			return features.HaveProgramHelper(ebpf.TracePoint, asm.FnProbeReadUser)
		}},
		{name: "helper=bpf_ringbuf_output minimum=5.8", run: func() error {
			return features.HaveProgramHelper(ebpf.TracePoint, asm.FnRingbufOutput)
		}},
	}
	for _, check := range checks {
		if err := check.run(); err != nil {
			return fmt.Errorf("ssh capability unavailable: %s: %w", check.name, err)
		}
	}
	root, err := findTraceFS(traceFSRoots)
	if err != nil {
		return err
	}
	events := []string{
		"sched/sched_process_exec",
		"sched/sched_process_fork",
		"sched/sched_process_exit",
	}
	for _, event := range events {
		idPath := filepath.Join(root, "events", event, "id")
		if info, statErr := os.Stat(idPath); statErr != nil || !info.Mode().IsRegular() {
			if statErr == nil {
				statErr = fmt.Errorf("not a regular file")
			}
			return fmt.Errorf("ssh tracepoint unavailable: event=%s path=%s: %w", event, idPath, statErr)
		}
	}
	return nil
}

// findTraceFS selects the first mounted tracefs root containing an events directory.
func findTraceFS(candidates []string) (string, error) {
	var failures []string
	for _, candidate := range candidates {
		info, err := os.Stat(filepath.Join(candidate, "events"))
		if err == nil && info.IsDir() {
			return candidate, nil
		}
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", candidate, err))
		} else {
			failures = append(failures, fmt.Sprintf("%s: events is not a directory", candidate))
		}
	}
	return "", fmt.Errorf("ssh tracefs unavailable: %s", strings.Join(failures, "; "))
}
