package securityaudit

import (
	"context"
	"errors"
	"testing"
)

// TestRunnerReportsOnlyTerminalErrors verifies a healthy runtime has no transient error state.
func TestRunnerReportsOnlyTerminalErrors(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	runner := newRunner(cancel)
	if err := runner.Err(); err != nil {
		t.Fatalf("Err() before completion = %v", err)
	}

	want := errors.New("reader failed")
	runner.finish(want)
	runner.finish(errors.New("later error must not replace the first"))
	if err := runner.Err(); !errors.Is(err, want) {
		t.Fatalf("Err() = %v, want %v", err, want)
	}
	if ctx.Err() != nil {
		t.Fatalf("finish unexpectedly canceled context: %v", ctx.Err())
	}
}

// TestRunnerCloseCancelsAndWaits verifies callers observe cleanup completion before Close returns.
func TestRunnerCloseCancelsAndWaits(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	runner := newRunner(cancel)
	go func() {
		<-ctx.Done()
		runner.finish(nil)
	}()

	if err := runner.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if ctx.Err() == nil {
		t.Fatal("Close() did not cancel the runtime context")
	}
	if err := runner.Close(); err != nil {
		t.Fatalf("second Close() error = %v", err)
	}
}
