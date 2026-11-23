package securityaudit

import (
	"context"
	_ "embed"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	outputRetentionInterval = time.Hour
	outputRetentionBatch    = 128
	outputRemovalTimeout    = 2 * time.Second
)

//go:embed scripts/cleanup_audit_logs.sh
var cleanupAuditLogsScript string

// startOutputRetention starts and owns a cleaner for file output until the collector stops.
func startOutputRetention(parent context.Context, writer io.WriteCloser, days int, logger *log.Logger) (stop func()) {
	output, ok := writer.(*rotatingOutput)
	if !ok {
		return nil
	}

	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(outputRetentionInterval)
		defer ticker.Stop()
		output.runRetention(ctx, days, logger, ticker.C)
	}()
	return func() {
		cancel()
		<-done
	}
}

// runRetention cleans on startup and each tick, independently of the event stream.
func (output *rotatingOutput) runRetention(ctx context.Context, days int, logger *log.Logger, ticks <-chan time.Time) {
	for ctx.Err() == nil {
		if err := output.cleanExpiredShards(ctx, days); err != nil && ctx.Err() == nil {
			logger.Printf("security_audit log cleanup failed: output=%q error=%v", output.path, err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticks:
		}
	}
}

// cleanExpiredShards finds exact shards of this template older than the retained calendar dates.
func (output *rotatingOutput) cleanExpiredShards(ctx context.Context, days int) error {
	year, month, day := output.now().Date()
	// Compare calendar dates in a common zone so DST does not change the retention window.
	cutoff := time.Date(year, month, day+1-days, 0, 0, 0, 0, time.UTC)
	directory, err := filepath.Abs(filepath.Dir(output.path))
	if err != nil {
		return fmt.Errorf("resolve output directory: %w", err)
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		return fmt.Errorf("read output directory: %w", err)
	}
	stem, extension := outputTemplateParts(output.path)
	var expired []string
	for _, entry := range entries {
		if entry.Type().IsRegular() && isExpiredOutputShard(entry.Name(), stem+"-", extension, cutoff) {
			expired = append(expired, filepath.Join(directory, entry.Name()))
		}
	}

	// Attempt later batches even when a file in an earlier batch cannot be removed.
	var firstErr error
	for batch := range slices.Chunk(expired, outputRetentionBatch) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := output.removeExpiredShardBatch(ctx, batch); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// isExpiredOutputShard accepts only dates and numeric suffixes produced by the rotating writer.
func isExpiredOutputShard(name, prefix, extension string, cutoff time.Time) bool {
	suffix, ok := strings.CutPrefix(name, prefix)
	if !ok {
		return false
	}
	suffix, ok = strings.CutSuffix(suffix, extension)
	dateLength := len(outputDateFormat)
	if !ok || len(suffix) <= dateLength || suffix[dateLength] != '-' {
		return false
	}
	date, err := time.Parse(outputDateFormat, suffix[:dateLength])
	if err != nil || !date.Before(cutoff) {
		return false
	}
	number := suffix[dateLength+1:]
	index, err := strconv.Atoi(number)
	return err == nil && index > 0 && fmt.Sprintf("%02d", index) == number
}

// removeExpiredShardBatch coordinates script deletion with the active writer.
func (output *rotatingOutput) removeExpiredShardBatch(ctx context.Context, paths []string) error {
	output.mu.Lock()
	defer output.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return err
	}
	if output.file != nil {
		activeName := filepath.Base(output.file.Name())
		for _, path := range paths {
			if filepath.Base(path) == activeName {
				// An idle writer may still hold an old shard. Its next write will open today's shard.
				if err := output.closeShard(); err != nil {
					return fmt.Errorf("close expired output %q: %w", path, err)
				}
				break
			}
		}
	}

	ctx, cancel := context.WithTimeout(ctx, outputRemovalTimeout)
	defer cancel()
	args := append([]string{"-c", cleanupAuditLogsScript, "cleanup_audit_logs"}, paths...)
	if stderr, err := exec.CommandContext(ctx, "/bin/sh", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("run cleanup script: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	return nil
}
