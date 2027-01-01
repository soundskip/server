package distribution

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestMirrorRejectsImmediateParentForkAndMissingDeletion(t *testing.T) {
	for _, mode := range []string{"parentFork", "parentForkMissingDeletion", "parentForkMissingLocalManifest", "missingDeletion"} {
		t.Run(mode, func(t *testing.T) {
			source, origin, mirror := t.TempDir(), t.TempDir(), t.TempDir()
			key := strings.Repeat("a", 64)
			mirrorWrite(t, source, key, "")
			first := mirrorPublish(t, source, origin)
			var override atomic.Value
			var documents atomic.Int32
			handler := NewHandler(origin)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, "/documents/") {
					documents.Add(1)
				}
				if files, ok := override.Load().(map[string][]byte); ok {
					if data, ok := files[r.URL.Path]; ok {
						w.Write(data)
						return
					}
				}
				handler.ServeHTTP(w, r)
			}))
			defer upstream.Close()
			mirrorSync(t, upstream.URL, mirror)
			documents.Store(0)
			if mode == "parentForkMissingLocalManifest" {
				if err := os.Remove(filepath.Join(mirror, "snapshots", first.Snapshot, "manifest.json")); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Remove(filepath.Join(source, key+".json")); err != nil {
				t.Fatal(err)
			}
			second := mirrorPublish(t, source, origin)
			override.Store(forgedArtifacts(t, origin, second, func(m *Manifest, c *Changes) {
				if mode != "missingDeletion" {
					m.Parent = "1-" + strings.Repeat("b", 64)
					c.Parent = m.Parent
				}
				if mode != "parentFork" {
					c.Deletes = []string{}
				}
			}))
			if _, err := MirrorOnce(context.Background(), MirrorOptions{Upstream: upstream.URL, Root: mirror, Validate: mirrorValidator, Attempts: 1}); err == nil {
				t.Fatal("accepted conflicting history or an incomplete direct-parent delta")
			}
			if got, err := readPointer(mirror); err != nil || got != first {
				t.Fatalf("rejected metadata changed active pointer: %#v %v", got, err)
			}
			if documents.Load() != 0 {
				t.Fatal("requested documents before rejecting conflicting metadata")
			}
		})
	}
}

func TestMirrorRecoversWhenImmediateParentFilesUnavailable(t *testing.T) {
	source, origin, mirror := t.TempDir(), t.TempDir(), t.TempDir()
	key := strings.Repeat("a", 64)
	mirrorWrite(t, source, key, "")
	first := mirrorPublish(t, source, origin)
	upstream := httptest.NewServer(NewHandler(origin))
	defer upstream.Close()
	mirrorSync(t, upstream.URL, mirror)
	if err := os.RemoveAll(filepath.Join(mirror, "snapshots", first.Snapshot)); err != nil {
		t.Fatal(err)
	}
	mirrorWrite(t, source, key, "\n")
	second := mirrorPublish(t, source, origin)
	if got := mirrorSync(t, upstream.URL, mirror); got != second {
		t.Fatal("did not recover from unavailable local generation")
	}
}
