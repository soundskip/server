package distribution

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"
)

func acquireSourceLock(ctx context.Context, path string, wait time.Duration) error {
	const interval = 100 * time.Millisecond
	if wait > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, wait)
		defer cancel()
	}
	attempts := 1 + int((wait+interval-1)/interval)
	var busy error
	for attempt := 0; attempt < attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("acquire source publication lock: %w", errors.Join(err, busy))
		}
		err := os.Mkdir(path, 0700)
		if err == nil {
			return nil
		}
		if !errors.Is(err, os.ErrExist) || wait == 0 {
			return fmt.Errorf("acquire source publication lock: %w", err)
		}
		// Only a cooperating writer's directory is retryable; never clear its lock.
		info, inspectErr := os.Lstat(path)
		if inspectErr != nil && !errors.Is(inspectErr, os.ErrNotExist) {
			return fmt.Errorf("inspect source publication lock: %w", inspectErr)
		}
		if inspectErr == nil && !info.IsDir() {
			return fmt.Errorf("source publication lock is not a directory: %w", err)
		}
		busy = err
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("wait for source publication lock: %w", errors.Join(ctx.Err(), busy))
		case <-timer.C:
		}
	}
	return fmt.Errorf("wait for source publication lock: %w", errors.Join(context.DeadlineExceeded, busy))
}
