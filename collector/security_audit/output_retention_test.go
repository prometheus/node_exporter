//go:build linux || darwin

package securityaudit

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestOutputRetentionRemovesOnlyExpiredShards runs the embedded script against mixed files.
func TestOutputRetentionRemovesOnlyExpiredShards(t *testing.T) {
	directory := t.TempDir()
	const stem = "security audit [test]"
	clock := func() time.Time {
		return time.Date(2026, time.March, 1, 0, 30, 0, 0, time.FixedZone("UTC+8", 8*60*60))
	}
	writer, err := newRotatingOutput(filepath.Join(directory, stem+".jsonl"), 1024, clock)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()

	expired := []string{stem + "-2026-02-26-01.jsonl", stem + "-2026-02-26-100.jsonl"}
	// Include enough expired shards to cross a script batch boundary.
	for index := 1; index <= outputRetentionBatch; index++ {
		expired = append(expired, fmt.Sprintf("%s-2026-01-31-%02d.jsonl", stem, index))
	}
	retained := []string{
		stem + "-2026-02-27-01.jsonl",
		stem + "-2026-02-28-01.jsonl",
		stem + "-2026-03-02-01.jsonl",
		stem + "-2026-01-32-01.jsonl",
		stem + "-2026-02-26-00.jsonl",
		stem + "-2026-02-26-001.jsonl",
		stem + "-2026-02-26-01.log",
		stem + ".jsonl",
		"other-2026-02-26-01.jsonl",
	}
	for _, name := range append(expired, retained...) {
		if err := os.WriteFile(filepath.Join(directory, name), []byte("test\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The name, rather than modification time, puts this shard on the retained boundary.
	oldTime := clock().AddDate(0, -1, 0)
	if err := os.Chtimes(filepath.Join(directory, retained[0]), oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	symlink := stem + "-2026-02-26-02.jsonl"
	if err := os.Symlink(filepath.Join(directory, retained[0]), filepath.Join(directory, symlink)); err != nil {
		t.Fatal(err)
	}
	subdir := stem + "-2026-02-26-03.jsonl"
	if err := os.Mkdir(filepath.Join(directory, subdir), 0o700); err != nil {
		t.Fatal(err)
	}
	retained = append(retained, symlink, subdir, stem+"-2026-03-01-01.jsonl")

	if err := writer.cleanExpiredShards(context.Background(), 3); err != nil {
		t.Fatal(err)
	}
	for _, name := range expired {
		if _, err := os.Lstat(filepath.Join(directory, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expired shard %q still exists or had unexpected error: %v", name, err)
		}
	}
	for _, name := range retained {
		if _, err := os.Lstat(filepath.Join(directory, name)); err != nil {
			t.Errorf("retained path %q missing: %v", name, err)
		}
	}
}

// TestOutputRetentionClosesExpiredActiveShard verifies cleanup can run after a quiet period.
func TestOutputRetentionClosesExpiredActiveShard(t *testing.T) {
	directory := t.TempDir()
	current := time.Date(2026, time.February, 26, 12, 0, 0, 0, time.Local)
	writer, err := newRotatingOutput(filepath.Join(directory, "audit"), 1024, func() time.Time { return current })
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()

	if _, err := writer.Write([]byte("old\n")); err != nil {
		t.Fatal(err)
	}
	current = current.AddDate(0, 0, 3)
	if err := writer.cleanExpiredShards(context.Background(), 3); err != nil {
		t.Fatal(err)
	}
	if writer.file != nil {
		t.Fatal("expired active shard was left open")
	}
	if _, err := os.Stat(filepath.Join(directory, "audit-2026-02-26-01")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expired active shard still exists or had unexpected error: %v", err)
	}
	if _, err := writer.Write([]byte("new\n")); err != nil {
		t.Fatal(err)
	}
	assertFileContent(t, filepath.Join(directory, "audit-2026-03-01-01"), "new\n")
}

// TestOutputRetentionSkipsStdout verifies stdout has no background cleanup worker.
func TestOutputRetentionSkipsStdout(t *testing.T) {
	writer, err := openOutput("-", 1024)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if stop := startOutputRetention(context.Background(), writer, 3, nil); stop != nil {
		stop()
		t.Fatal("stdout started a cleanup worker")
	}
}

// TestOutputRetentionRetriesScriptFailure checks that a failed sweep logs and later retries.
func TestOutputRetentionRetriesScriptFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires a user for whom a read-only directory prevents file deletion")
	}
	directory := t.TempDir()
	writer, err := newRotatingOutput(filepath.Join(directory, "audit.jsonl"), 1024, fixedOutputClock(2026, time.March, 1))
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	expired := filepath.Join(directory, "audit-2026-02-26-01.jsonl")
	if err := os.WriteFile(expired, []byte("old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(directory, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(directory, 0o700) })

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	ticks := make(chan time.Time)
	messages := make(retentionTestLog, 4)
	go func() {
		defer close(done)
		writer.runRetention(ctx, 3, log.New(messages, "", 0), ticks)
	}()
	defer func() {
		cancel()
		<-done
	}()

	timeout := time.After(5 * time.Second)
	select {
	case message := <-messages:
		if !strings.Contains(message, "log cleanup failed") || !strings.Contains(message, "run cleanup script") {
			t.Fatalf("unexpected cleanup error: %s", message)
		}
	case <-timeout:
		t.Fatal("initial script failure was not logged")
	}
	if _, err := writer.Write([]byte("still running\n")); err != nil {
		t.Fatal(err)
	}
	assertFileContent(t, filepath.Join(directory, "audit-2026-03-01-01.jsonl"), "still running\n")
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	// The unbuffered tick for the following cycle confirms the retry has completed.
	for range 2 {
		select {
		case ticks <- time.Now():
		case <-timeout:
			t.Fatal("cleanup worker did not retry")
		}
	}
	if _, err := os.Stat(expired); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("retry did not remove expired shard: %v", err)
	}
}

type retentionTestLog chan string

// Write publishes cleanup messages to the test goroutine.
func (messages retentionTestLog) Write(data []byte) (int, error) {
	messages <- string(data)
	return len(data), nil
}
