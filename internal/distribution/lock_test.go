package distribution

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRootLockExcludesWritersAndReleases(t *testing.T) {
	root, source := t.TempDir(), t.TempDir()
	unlock, err := lockRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()
	if other, err := lockRoot(root + string(filepath.Separator) + "."); err == nil {
		other()
		t.Fatal("another owner acquired the root lock")
	}
	if _, err := Publish(source, root, mirrorValidator); err == nil || !strings.Contains(err.Error(), "publication lock") {
		t.Fatalf("publisher ignored root lock: %v", err)
	}
	if _, err := MirrorOnce(context.Background(), MirrorOptions{
		Root: root, Upstream: "http://127.0.0.1:1", Validate: mirrorValidator, Timeout: time.Second,
	}); err == nil || !strings.Contains(err.Error(), "publication lock") {
		t.Fatalf("mirror ignored root lock: %v", err)
	}
	unlock()
	unlock, err = lockRoot(root)
	if err != nil {
		t.Fatalf("released lock could not be reacquired: %v", err)
	}
}

func TestRootLockPreservesLegacyMarkers(t *testing.T) {
	for _, kind := range []string{"directory", "file", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			marker := filepath.Join(root, ".lock")
			var err error
			switch kind {
			case "directory":
				err = os.Mkdir(marker, 0700)
			case "file":
				err = os.WriteFile(marker, []byte("owned"), 0600)
			case "symlink":
				err = os.Symlink(filepath.Join(root, "absent"), marker)
			}
			if err != nil {
				t.Fatal(err)
			}
			before, err := os.Lstat(marker)
			if err != nil {
				t.Fatal(err)
			}
			if unlock, err := lockRoot(root); err == nil {
				unlock()
				t.Fatal("ignored a legacy lock marker")
			}
			after, err := os.Lstat(marker)
			if err != nil || !os.SameFile(before, after) || before.Mode() != after.Mode() {
				t.Fatalf("changed another owner's marker: %v", err)
			}
			if kind == "file" {
				data, err := os.ReadFile(marker)
				if err != nil || string(data) != "owned" {
					t.Fatalf("changed legacy marker contents: %q %v", data, err)
				}
			}
			if err := os.Remove(marker); err != nil {
				t.Fatal(err)
			}
			unlock, err := lockRoot(root)
			if err != nil {
				t.Fatalf("legacy rejection leaked root ownership: %v", err)
			}
			unlock()
		})
	}
}
