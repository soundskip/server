package distribution

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOnlineCaptureWaitsForWriterRelease(t *testing.T) {
	source, root := t.TempDir(), t.TempDir()
	key := strings.Repeat("a", 64)
	mirrorWrite(t, source, key, "")
	first := mirrorPublish(t, source, root)
	lock := filepath.Join(source, ".soundskip-publish.lock")
	if err := os.Mkdir(lock, 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	type result struct {
		pointer Pointer
		err     error
	}
	done := make(chan result, 1)
	go func() {
		pointer, err := PublishContext(ctx, source, root, mirrorValidator, 2*time.Second)
		done <- result{pointer, err}
	}()
	select {
	case got := <-done:
		t.Fatalf("capture did not wait for writer: %+v", got)
	case <-time.After(30 * time.Millisecond):
	}
	if got, err := readPointer(root); err != nil || got != first {
		t.Fatal("waiting capture changed pointer", got, err)
	}
	// A withdrawal must be captured after the writer releases, not before it.
	if err := os.Remove(filepath.Join(source, key+".json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-done:
		if got.err != nil || got.pointer.Revision != first.Revision+1 {
			t.Fatalf("capture after release: %+v", got)
		}
		manifest, _, err := readManifest(root, got.pointer)
		if err != nil || len(manifest.Entries) != 0 {
			t.Fatal("capture resurrected withdrawn document", manifest, err)
		}
		if again, err := PublishContext(ctx, source, root, mirrorValidator, time.Second); err != nil || again != got.pointer {
			t.Fatal("unchanged online capture advanced revision", again, err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := os.Lstat(lock); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("capture leaked source lock", err)
	}
}

func TestOnlineCaptureTimeoutAndCancellationPreserveOwner(t *testing.T) {
	for _, cancelEarly := range []bool{false, true} {
		t.Run(map[bool]string{false: "timeout", true: "cancel"}[cancelEarly], func(t *testing.T) {
			source, root := t.TempDir(), t.TempDir()
			first := mirrorPublish(t, source, root)
			lock := filepath.Join(source, ".soundskip-publish.lock")
			if err := os.Mkdir(lock, 0700); err != nil {
				t.Fatal(err)
			}
			owner, err := os.Lstat(lock)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				wait := 30 * time.Millisecond
				if cancelEarly {
					wait = time.Minute
				}
				_, err := PublishContext(ctx, source, root, mirrorValidator, wait)
				done <- err
			}()
			if cancelEarly {
				select {
				case err := <-done:
					t.Fatal("capture failed before cancellation", err)
				case <-time.After(30 * time.Millisecond):
				}
				cancel()
			}
			select {
			case err := <-done:
				want := context.DeadlineExceeded
				if cancelEarly {
					want = context.Canceled
				}
				if !errors.Is(err, want) {
					t.Fatalf("capture error = %v, want %v", err, want)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("source lock wait was not bounded/cancellable")
			}
			if current, err := os.Lstat(lock); err != nil || !os.SameFile(owner, current) {
				t.Fatal("changed another writer's source lock", current, err)
			}
			if got, err := readPointer(root); err != nil || got != first {
				t.Fatal("failed capture changed pointer", got, err)
			}
			unlock, err := lockRoot(root)
			if err != nil {
				t.Fatal("wait leaked output root lock", err)
			}
			unlock()
		})
	}
}

func TestOnlineCaptureDoesNotRetryOtherFailures(t *testing.T) {
	for _, kind := range []string{"root", "legacy-root", "source-file", "source-symlink", "validator", "changing-source", "invalid-wait", "cancelled"} {
		t.Run(kind, func(t *testing.T) {
			source, root := t.TempDir(), t.TempDir()
			key := strings.Repeat("a", 64)
			mirrorWrite(t, source, key, "")
			lock := filepath.Join(source, ".soundskip-publish.lock")
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			validate := mirrorValidator
			wait := time.Minute
			calls := 0
			switch kind {
			case "root":
				unlock, err := lockRoot(root)
				if err != nil {
					t.Fatal(err)
				}
				defer unlock()
			case "legacy-root":
				if err := os.WriteFile(filepath.Join(root, ".lock"), []byte("owner"), 0600); err != nil {
					t.Fatal(err)
				}
			case "source-file":
				if err := os.WriteFile(lock, []byte("owner"), 0600); err != nil {
					t.Fatal(err)
				}
			case "source-symlink":
				if err := os.Symlink(t.TempDir(), lock); err != nil {
					t.Skip(err)
				}
			case "validator":
				validate = func([]byte) (string, error) {
					calls++
					return "", os.ErrInvalid
				}
			case "changing-source":
				validate = func(data []byte) (string, error) {
					calls++
					mirrorWrite(t, source, key, "\n")
					return mirrorValidator(data)
				}
			case "invalid-wait":
				wait = 5*time.Minute + time.Nanosecond
			case "cancelled":
				cancel()
			}
			_, err := PublishContext(ctx, source, root, validate, wait)
			if err == nil || errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("non-busy failure was ignored or retried until deadline", err)
			}
			if (kind == "validator" || kind == "changing-source") && calls != 1 {
				t.Fatal("retried validation or changing source", calls)
			}
			if kind == "legacy-root" || kind == "source-file" {
				marker := lock
				if kind == "legacy-root" {
					marker = filepath.Join(root, ".lock")
				}
				if data, err := os.ReadFile(marker); err != nil || string(data) != "owner" {
					t.Fatal("changed legacy/other owner's lock", string(data), err)
				}
			}
			if _, err := os.Stat(filepath.Join(root, "current.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("failed capture activated a pointer", err)
			}
		})
	}
}
