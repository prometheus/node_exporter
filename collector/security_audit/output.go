package securityaudit

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	outputDateFormat = "2006-01-02"
	outputFileMode   = 0o644
)

// rotatingOutput writes JSONL shards whose names contain the local date and a sequence number.
type rotatingOutput struct {
	mu      sync.Mutex
	path    string
	maxSize int64
	now     func() time.Time
	file    *os.File
	date    string
	index   int
	size    int64
}

// openOutput opens stdout or a date-and-size rotating JSONL destination.
func openOutput(path string, maxSize int64) (io.WriteCloser, error) {
	if path == "-" {
		return nopWriteCloser{Writer: os.Stdout}, nil
	}
	return newRotatingOutput(path, maxSize, time.Now)
}

// newRotatingOutput initializes the current local-date shard and resumes the latest non-full shard.
func newRotatingOutput(path string, maxSize int64, now func() time.Time) (*rotatingOutput, error) {
	if maxSize <= 0 {
		return nil, fmt.Errorf("output max size must be greater than zero")
	}
	if now == nil {
		return nil, fmt.Errorf("output clock cannot be nil")
	}

	output := &rotatingOutput{path: path, maxSize: maxSize, now: now}
	if err := output.switchDate(now().Format(outputDateFormat)); err != nil {
		return nil, err
	}
	return output, nil
}

// Write appends one complete encoded record, rotating before the write when date or size requires it.
func (output *rotatingOutput) Write(data []byte) (int, error) {
	output.mu.Lock()
	defer output.mu.Unlock()

	if len(data) == 0 {
		return 0, nil
	}
	date := output.now().Format(outputDateFormat)
	if output.file == nil || output.date != date {
		if err := output.switchDate(date); err != nil {
			return 0, err
		}
	}
	// Keep an oversized single JSON record intact; rotate before the following record instead.
	if output.size > 0 && int64(len(data)) > output.maxSize-output.size {
		if err := output.switchShard(output.index + 1); err != nil {
			return 0, err
		}
	}

	written, err := output.file.Write(data)
	output.size += int64(written)
	return written, err
}

// Close releases the active shard.
func (output *rotatingOutput) Close() error {
	output.mu.Lock()
	defer output.mu.Unlock()

	if output.file == nil {
		return nil
	}
	return output.closeShard()
}

// closeShard clears the active writer while its mutex is held.
func (output *rotatingOutput) closeShard() error {
	err := output.file.Close()
	output.file = nil
	return err
}

// switchDate selects the highest shard for a date and advances when that shard is already full.
func (output *rotatingOutput) switchDate(date string) error {
	index, err := output.latestShardIndex(date)
	if err != nil {
		return err
	}
	if index == 0 {
		index = 1
	}
	if err := output.switchFile(date, index); err != nil {
		return err
	}
	if output.size >= output.maxSize {
		return output.switchShard(index + 1)
	}
	return nil
}

// switchShard advances to an explicit shard number within the active date.
func (output *rotatingOutput) switchShard(index int) error {
	return output.switchFile(output.date, index)
}

// switchFile opens the requested shard for owner writes and public reads.
func (output *rotatingOutput) switchFile(date string, index int) error {
	if output.file != nil {
		if err := output.file.Close(); err != nil {
			return fmt.Errorf("close output %q: %w", output.file.Name(), err)
		}
		output.file = nil
	}

	path := output.shardPath(date, index)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, outputFileMode)
	if err != nil {
		return fmt.Errorf("open output %q: %w", path, err)
	}
	// Apply the mode after opening so it also covers existing shards and restrictive umasks.
	if err := file.Chmod(outputFileMode); err != nil {
		_ = file.Close()
		return fmt.Errorf("set output permissions for %q: %w", path, err)
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return fmt.Errorf("stat output %q: %w", path, err)
	}

	output.file = file
	output.date = date
	output.index = index
	output.size = info.Size()
	return nil
}

// latestShardIndex finds the greatest positive numeric suffix for the requested date.
func (output *rotatingOutput) latestShardIndex(date string) (int, error) {
	directory := filepath.Dir(output.path)
	entries, err := os.ReadDir(directory)
	if err != nil {
		return 0, fmt.Errorf("read output directory %q: %w", directory, err)
	}

	stem, extension := outputTemplateParts(output.path)
	prefix := stem + "-" + date + "-"
	latest := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, extension) {
			continue
		}
		numberText := strings.TrimSuffix(strings.TrimPrefix(name, prefix), extension)
		index, parseErr := strconv.Atoi(numberText)
		if parseErr == nil && index > latest {
			latest = index
		}
	}
	return latest, nil
}

// shardPath inserts the date and a minimum two-digit shard number before the original extension.
func (output *rotatingOutput) shardPath(date string, index int) string {
	directory := filepath.Dir(output.path)
	stem, extension := outputTemplateParts(output.path)
	return filepath.Join(directory, fmt.Sprintf("%s-%s-%02d%s", stem, date, index, extension))
}

// outputTemplateParts splits the configured basename as used by rotation and retention.
func outputTemplateParts(path string) (stem, extension string) {
	baseName := filepath.Base(path)
	extension = filepath.Ext(baseName)
	return strings.TrimSuffix(baseName, extension), extension
}

// writeRecord appends exactly one JSON object and newline to the audit stream.
func writeRecord(writer io.Writer, record any) error {
	encoder := json.NewEncoder(writer)
	encoder.SetEscapeHTML(false)
	return encoder.Encode(record)
}

type nopWriteCloser struct {
	io.Writer
}

// Close preserves the shared stdout descriptor while satisfying io.WriteCloser.
func (nopWriteCloser) Close() error { return nil }
