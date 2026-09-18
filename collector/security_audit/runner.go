package securityaudit

import (
	"context"
	"sync"
)

// Runner owns one activated security audit runtime and its background event loop.
type Runner struct {
	cancel context.CancelFunc
	done   chan struct{}

	mutex sync.RWMutex
	err   error
	once  sync.Once
}

// newRunner creates the lifecycle state shared by supported and unsupported implementations.
func newRunner(cancel context.CancelFunc) *Runner {
	return &Runner{cancel: cancel, done: make(chan struct{})}
}

// finish records the terminal runtime error and releases waiters exactly once.
func (runner *Runner) finish(err error) {
	runner.once.Do(func() {
		runner.mutex.Lock()
		runner.err = err
		runner.mutex.Unlock()
		close(runner.done)
	})
}

// Err returns a terminal background error, or nil while the runtime is healthy.
func (runner *Runner) Err() error {
	select {
	case <-runner.done:
		runner.mutex.RLock()
		defer runner.mutex.RUnlock()
		return runner.err
	default:
		return nil
	}
}

// Close requests a graceful stop, waits for resource cleanup, and returns the terminal error.
func (runner *Runner) Close() error {
	if runner == nil {
		return nil
	}
	runner.cancel()
	<-runner.done
	return runner.Err()
}
