package securityaudit

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestWriteRecordProducesOneJSONLine verifies one event occupies one physical line.
func TestWriteRecordProducesOneJSONLine(t *testing.T) {
	var output bytes.Buffer
	record := processRecord{ReceiveTime: time.Unix(0, 0).UTC(), EventType: "process_exec", Comm: "line\nbreak"}
	if err := writeRecord(&output, record); err != nil {
		t.Fatalf("writeRecord() error = %v", err)
	}
	if strings.Count(output.String(), "\n") != 1 {
		t.Fatalf("output is not one JSON line: %q", output.String())
	}
}

// TestRotatingOutputUsesDatedReadableShard verifies the shard name and read permissions.
func TestRotatingOutputUsesDatedReadableShard(t *testing.T) {
	directory := t.TempDir()
	clock := fixedOutputClock(2026, time.September, 17)
	writer, err := newRotatingOutput(filepath.Join(directory, "audit.jsonl"), 1024, clock)
	if err != nil {
		t.Fatalf("newRotatingOutput() error = %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	path := filepath.Join(directory, "audit-2026-09-17-01.jsonl")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat(%q) error = %v", path, err)
	}
	if got := info.Mode().Perm(); got != 0o644 {
		t.Fatalf("permissions = %o, want 644", got)
	}
	if _, err := os.Stat(filepath.Join(directory, "audit.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("undated output exists or returned unexpected error: %v", err)
	}
}

// TestRotatingOutputUsesEBPFFallbackTemplate verifies the config fallback name keeps date and shard rotation.
func TestRotatingOutputUsesEBPFFallbackTemplate(t *testing.T) {
	directory := t.TempDir()
	clock := fixedOutputClock(2026, time.September, 23)
	writer, err := newRotatingOutput(filepath.Join(directory, "ebpf-collector.log"), 1024, clock)
	if err != nil {
		t.Fatalf("newRotatingOutput() error = %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	path := filepath.Join(directory, "ebpf-collector-2026-09-23-01.log")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat(%q) error = %v", path, err)
	}
	if got := info.Mode().Perm(); got != 0o644 {
		t.Fatalf("permissions = %o, want 644", got)
	}
}

// TestRotatingOutputRotatesBeforeExceedingSize verifies records are never split across shards.
func TestRotatingOutputRotatesBeforeExceedingSize(t *testing.T) {
	directory := t.TempDir()
	clock := fixedOutputClock(2026, time.September, 17)
	writer, err := newRotatingOutput(filepath.Join(directory, "audit.jsonl"), 5, clock)
	if err != nil {
		t.Fatalf("newRotatingOutput() error = %v", err)
	}
	t.Cleanup(func() { _ = writer.Close() })

	if _, err := writer.Write([]byte("12345")); err != nil {
		t.Fatalf("first Write() error = %v", err)
	}
	if _, err := writer.Write([]byte("6")); err != nil {
		t.Fatalf("second Write() error = %v", err)
	}

	assertFileContent(t, filepath.Join(directory, "audit-2026-09-17-01.jsonl"), "12345")
	assertFileContent(t, filepath.Join(directory, "audit-2026-09-17-02.jsonl"), "6")
}

// TestRotatingOutputSwitchesAtLocalDateBoundary verifies a new date restarts the shard sequence.
func TestRotatingOutputSwitchesAtLocalDateBoundary(t *testing.T) {
	directory := t.TempDir()
	current := time.Date(2026, time.September, 17, 23, 59, 0, 0, time.Local)
	clock := func() time.Time { return current }
	writer, err := newRotatingOutput(filepath.Join(directory, "audit.jsonl"), 1024, clock)
	if err != nil {
		t.Fatalf("newRotatingOutput() error = %v", err)
	}
	t.Cleanup(func() { _ = writer.Close() })

	if _, err := writer.Write([]byte("first")); err != nil {
		t.Fatalf("first Write() error = %v", err)
	}
	current = current.Add(2 * time.Minute)
	if _, err := writer.Write([]byte("second")); err != nil {
		t.Fatalf("second Write() error = %v", err)
	}

	assertFileContent(t, filepath.Join(directory, "audit-2026-09-17-01.jsonl"), "first")
	assertFileContent(t, filepath.Join(directory, "audit-2026-09-18-01.jsonl"), "second")
}

// TestRotatingOutputResumesLatestShard verifies restart behavior for non-full and full files.
func TestRotatingOutputResumesLatestShard(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "audit.jsonl")
	clock := fixedOutputClock(2026, time.September, 17)

	first, err := newRotatingOutput(path, 6, clock)
	if err != nil {
		t.Fatalf("first newRotatingOutput() error = %v", err)
	}
	if _, err := first.Write([]byte("abc")); err != nil {
		t.Fatalf("first Write() error = %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("first Close() error = %v", err)
	}

	// Simulate an existing shard created by an earlier version.
	resumedPath := filepath.Join(directory, "audit-2026-09-17-01.jsonl")
	if err := os.Chmod(resumedPath, 0o600); err != nil {
		t.Fatalf("Chmod(%q) error = %v", resumedPath, err)
	}
	second, err := newRotatingOutput(path, 6, clock)
	if err != nil {
		t.Fatalf("second newRotatingOutput() error = %v", err)
	}
	if _, err := second.Write([]byte("def")); err != nil {
		t.Fatalf("second Write() error = %v", err)
	}
	if err := second.Close(); err != nil {
		t.Fatalf("second Close() error = %v", err)
	}
	info, err := os.Stat(resumedPath)
	if err != nil {
		t.Fatalf("Stat(%q) error = %v", resumedPath, err)
	}
	if got := info.Mode().Perm(); got != 0o644 {
		t.Fatalf("resumed shard permissions = %o, want 644", got)
	}

	third, err := newRotatingOutput(path, 6, clock)
	if err != nil {
		t.Fatalf("third newRotatingOutput() error = %v", err)
	}
	defer third.Close()
	if _, err := third.Write([]byte("g")); err != nil {
		t.Fatalf("third Write() error = %v", err)
	}

	assertFileContent(t, filepath.Join(directory, "audit-2026-09-17-01.jsonl"), "abcdef")
	assertFileContent(t, filepath.Join(directory, "audit-2026-09-17-02.jsonl"), "g")
}

// TestRotatingOutputKeepsOversizedRecordIntact verifies one large record is written whole.
func TestRotatingOutputKeepsOversizedRecordIntact(t *testing.T) {
	directory := t.TempDir()
	clock := fixedOutputClock(2026, time.September, 17)
	writer, err := newRotatingOutput(filepath.Join(directory, "audit.jsonl"), 3, clock)
	if err != nil {
		t.Fatalf("newRotatingOutput() error = %v", err)
	}
	defer writer.Close()

	if _, err := writer.Write([]byte("large")); err != nil {
		t.Fatalf("oversized Write() error = %v", err)
	}
	if _, err := writer.Write([]byte("x")); err != nil {
		t.Fatalf("following Write() error = %v", err)
	}

	assertFileContent(t, filepath.Join(directory, "audit-2026-09-17-01.jsonl"), "large")
	assertFileContent(t, filepath.Join(directory, "audit-2026-09-17-02.jsonl"), "x")
}

// TestRotatingOutputSequenceExceedsTwoDigits verifies the shard suffix has no 99-file limit.
func TestRotatingOutputSequenceExceedsTwoDigits(t *testing.T) {
	directory := t.TempDir()
	fullPath := filepath.Join(directory, "audit-2026-09-17-99.jsonl")
	if err := os.WriteFile(fullPath, []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	writer, err := newRotatingOutput(filepath.Join(directory, "audit.jsonl"), 1, fixedOutputClock(2026, time.September, 17))
	if err != nil {
		t.Fatalf("newRotatingOutput() error = %v", err)
	}
	defer writer.Close()
	if writer.index != 100 {
		t.Fatalf("active shard = %d, want 100", writer.index)
	}
	if _, err := os.Stat(filepath.Join(directory, "audit-2026-09-17-100.jsonl")); err != nil {
		t.Fatalf("100th shard was not created: %v", err)
	}
}

// TestOpenOutputPreservesStdoutMode verifies rotation is bypassed for the stdout sentinel.
func TestOpenOutputPreservesStdoutMode(t *testing.T) {
	writer, err := openOutput("-", 1)
	if err != nil {
		t.Fatalf("openOutput() error = %v", err)
	}
	if _, ok := writer.(nopWriteCloser); !ok {
		t.Fatalf("writer type = %T, want nopWriteCloser", writer)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
}

// fixedOutputClock returns a deterministic local-time clock for shard tests.
func fixedOutputClock(year int, month time.Month, day int) func() time.Time {
	instant := time.Date(year, month, day, 12, 0, 0, 0, time.Local)
	return func() time.Time { return instant }
}

// assertFileContent compares one shard's complete contents.
func assertFileContent(t *testing.T, path string, want string) {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%q) error = %v", path, err)
	}
	if got := string(content); got != want {
		t.Fatalf("content of %q = %q, want %q", path, got, want)
	}
}
