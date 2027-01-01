package upload

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Captured from soundskip-sync publish with synthetic documents, then one removal.
func TestSyncPublisherFixture(t *testing.T) {
	root := t.TempDir()
	if err := os.CopyFS(root, os.DirFS("testdata/sync-withdrawal")); err != nil {
		t.Fatal(err)
	}
	current, err := os.ReadFile(filepath.Join(root, "current.json"))
	if err != nil {
		t.Fatal(err)
	}
	p2, err := parsePointer(current)
	if err != nil {
		t.Fatal(err)
	}
	snapshots, err := os.ReadDir(filepath.Join(root, "snapshots"))
	if err != nil {
		t.Fatal(err)
	}
	var p1 Pointer
	for _, snapshot := range snapshots {
		if !strings.HasPrefix(snapshot.Name(), "1-") {
			continue
		}
		manifestBytes, err := os.ReadFile(filepath.Join(root, "snapshots", snapshot.Name(), "manifest.json"))
		if err != nil {
			t.Fatal(err)
		}
		p1 = Pointer{Format, 1, snapshot.Name(), digest(manifestBytes), int64(len(manifestBytes))}
	}
	if p1.Snapshot == "" {
		t.Fatal("missing initial fixture")
	}
	if err := os.WriteFile(filepath.Join(root, "current.json"), encoded(t, p1), 0600); err != nil {
		t.Fatal(err)
	}
	store := newMemory()
	opts := Options{Root: root}
	if _, err := Publish(context.Background(), store, opts); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "current.json"), current, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Publish(context.Background(), store, opts); err != nil {
		t.Fatal(err)
	}
	base := "snapshots/" + p2.Snapshot + "/"
	cb := store.objects[base+"changes.json"].Data
	var ch changes
	if err := strictJSON(cb, &ch); err != nil || len(ch.Upserts) != 0 || len(ch.Deletes) != 1 || ch.Deletes[0] != testKey {
		t.Fatal(ch, err)
	}
	original, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(base+"changes.json")))
	if err != nil || !bytes.Equal(cb, original) {
		t.Fatal("changed sync artifact", err)
	}
	if !bytes.Equal(store.objects["current.json"].Data, current) {
		t.Fatal("changed sync pointer")
	}
}
