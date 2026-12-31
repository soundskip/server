package distribution

import (
	"errors"
	"fmt"
	"io"
	"os"
)

func checkSnapshotCapacity(root string) error {
	r, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer r.Close()
	directory, err := r.Open("snapshots")
	if err != nil {
		return err
	}
	defer directory.Close()
	entries, err := directory.ReadDir(MaxRetainedSnapshots + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if len(entries) >= MaxRetainedSnapshots {
		return fmt.Errorf("retained snapshot limit reached; stop writers and prune unreferenced historical generations")
	}
	for _, entry := range entries {
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("snapshot storage contains an unsupported entry")
		}
		if _, _, err := splitSnapshot(entry.Name()); err != nil {
			return err
		}
	}
	return nil
}
