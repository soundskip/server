//go:build linux || darwin

package distribution

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

func lockPublicationDirectory(root string) (func(), error) {
	directory, err := os.Open(root)
	if err != nil {
		return nil, fmt.Errorf("open publication lock directory: %w", err)
	}
	for {
		err = syscall.Flock(int(directory.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		directory.Close()
		return nil, fmt.Errorf("acquire publication lock: %w", err)
	}
	// Legacy writers do not take the advisory lock; their marker still blocks us.
	legacy := filepath.Join(root, ".lock")
	if _, err := os.Lstat(legacy); !errors.Is(err, os.ErrNotExist) {
		directory.Close()
		if err != nil {
			return nil, fmt.Errorf("inspect legacy publication lock: %w", err)
		}
		return nil, fmt.Errorf("acquire publication lock: legacy %s exists; stop writers and inspect before manual recovery", legacy)
	}
	// Lock the root itself so no removable lock-file inode can split ownership.
	return func() { _ = directory.Close() }, nil
}
