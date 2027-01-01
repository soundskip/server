package upload

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestPublishRejectsSkippedParentRevision(t *testing.T) {
	for _, mode := range []string{"empty-remote", "pinned-remote"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			first := fixture(t, root, 1, "", map[string][]byte{testKey: document(testKey)}, []string{})
			store := newMemory()
			if mode == "pinned-remote" {
				if _, err := Publish(context.Background(), store, Options{Root: root}); err != nil {
					t.Fatal(err)
				}
			}
			previous := store.objects["current.json"]
			writes := len(store.writes)
			fixture(t, root, 3, first.Snapshot, map[string][]byte{testKey: document(testKey)}, []string{})
			if _, err := Publish(context.Background(), store, Options{Root: root}); err == nil {
				t.Fatal("accepted revision 3 with parent revision 1")
			}
			if len(store.writes) != writes || store.objects["current.json"].ETag != previous.ETag {
				t.Fatal("invalid parent changed remote state")
			}
		})
	}
}

func TestPublishRejectsImmediateParentFork(t *testing.T) {
	for _, mode := range []string{"history-available", "history-missing"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			first := fixture(t, root, 1, "", map[string][]byte{testKey: document(testKey)}, []string{})
			store := newMemory()
			if _, err := Publish(context.Background(), store, Options{Root: root}); err != nil {
				t.Fatal(err)
			}
			previous := store.objects["current.json"]
			writes := len(store.writes)
			fork := fixture(t, root, 1, "", map[string][]byte{otherKey: document(otherKey)}, []string{})
			fixture(t, root, 2, fork.Snapshot, map[string][]byte{}, []string{otherKey})
			if mode == "history-missing" {
				for key := range store.objects {
					if key != "current.json" {
						delete(store.objects, key)
					}
				}
				for _, snapshot := range []string{first.Snapshot, fork.Snapshot} {
					if err := os.RemoveAll(filepath.Join(root, "snapshots", snapshot)); err != nil {
						t.Fatal(err)
					}
				}
			}
			if _, err := Publish(context.Background(), store, Options{Root: root}); err == nil {
				t.Fatal("accepted immediate successor from a different parent snapshot")
			}
			if len(store.writes) != writes || !bytes.Equal(store.objects["current.json"].Data, previous.Data) {
				t.Fatal("parent fork changed remote state")
			}
		})
	}
}

func TestPublishAllowsSkippedRemoteRevisions(t *testing.T) {
	for _, mode := range []string{"empty-remote", "pinned-remote"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			first := fixture(t, root, 1, "", map[string][]byte{testKey: document(testKey)}, []string{})
			store := newMemory()
			if mode == "pinned-remote" {
				if _, err := Publish(context.Background(), store, Options{Root: root}); err != nil {
					t.Fatal(err)
				}
			}
			second := fixture(t, root, 2, first.Snapshot, map[string][]byte{otherKey: document(otherKey)}, []string{testKey})
			third := fixture(t, root, 3, second.Snapshot, map[string][]byte{}, []string{otherKey})
			for key := range store.objects {
				if key != "current.json" {
					delete(store.objects, key)
				}
			}
			for _, snapshot := range []string{first.Snapshot, second.Snapshot} {
				if err := os.RemoveAll(filepath.Join(root, "snapshots", snapshot)); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := Publish(context.Background(), store, Options{Root: root}); err != nil {
				t.Fatal("rejected complete snapshot after skipped revisions", err)
			}
			if !bytes.Equal(store.objects["current.json"].Data, encoded(t, third)) {
				t.Fatal("did not activate the complete latest snapshot")
			}
		})
	}
}
