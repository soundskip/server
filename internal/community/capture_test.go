package community

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"soundskip/server/internal/distribution"
	"soundskip/server/internal/v1"
)

func TestSnapshotWaitsForVisiblePublicationAcknowledgement(t *testing.T) {
	s := testStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, a := invited(t, s, true)
	_, b := invited(t, s, true)
	key := strings.Repeat("c", 64)
	document := publicationFixture(key)
	submitTest(t, s, a, "one", document)
	submitTest(t, s, b, "one", document)
	source, root := t.TempDir(), t.TempDir()
	publisher, err := NewPublisher(source)
	if err != nil {
		t.Fatal(err)
	}
	defer publisher.Close()
	trace := &publicationTrace{match: "DELETE FROM ss_jobs", reached: make(chan uint32, 1), resume: make(chan struct{})}
	store := tracedStore(t, s, trace, "")
	published := make(chan error, 1)
	go func() {
		_, err := store.PublishOne(ctx, publisher)
		published <- err
	}()
	var release sync.Once
	defer release.Do(func() { close(trace.resume) })
	select {
	case <-trace.reached:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	visible, err := os.ReadFile(filepath.Join(source, key+".json"))
	if err != nil {
		t.Fatal("publication was not visible before acknowledgement", err)
	}
	if actual, err := v1.Validate(visible); err != nil || actual != key {
		t.Fatal("visible publication was invalid", actual, err)
	}
	lock := filepath.Join(source, ".soundskip-publish.lock")
	owner, err := os.Lstat(lock)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := distribution.PublishContext(ctx, source, root, v1.Validate, 20*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("snapshot bypassed writer's unacknowledged publication", err)
	}
	if current, err := os.Lstat(lock); err != nil || !os.SameFile(owner, current) {
		t.Fatal("snapshot changed active writer's lock", err)
	}
	if _, err := os.Stat(filepath.Join(root, "current.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("busy snapshot activated a pointer", err)
	}
	type result struct {
		pointer distribution.Pointer
		err     error
	}
	captured := make(chan result, 1)
	go func() {
		pointer, err := distribution.PublishContext(ctx, source, root, v1.Validate, 2*time.Second)
		captured <- result{pointer, err}
	}()
	release.Do(func() { close(trace.resume) })
	select {
	case err := <-published:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case got := <-captured:
		if got.err != nil || got.pointer.Revision != 1 {
			t.Fatal("snapshot failed after writer release", got)
		}
		path := filepath.Join(root, "snapshots", got.pointer.Snapshot, "documents", key+".json")
		if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, visible) {
			t.Fatal("snapshot lost acknowledged publication", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
