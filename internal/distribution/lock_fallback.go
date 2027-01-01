//go:build !linux && !darwin

package distribution

import (
	"fmt"
	"os"
	"path/filepath"
)

func lockPublicationDirectory(root string) (func(), error) {
	lock := filepath.Join(root, ".lock")
	if err := os.Mkdir(lock, 0700); err != nil {
		return nil, fmt.Errorf("acquire publication lock (inspect stale locks after crashes): %w", err)
	}
	return func() { _ = os.Remove(lock) }, nil
}
