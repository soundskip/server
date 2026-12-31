package distribution

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func forgedArtifacts(t *testing.T, origin string, pointer Pointer, mutate func(*Manifest, *Changes)) map[string][]byte {
	t.Helper()
	manifest, _, err := readManifest(origin, pointer)
	if err != nil {
		t.Fatal(err)
	}
	changesBytes, err := os.ReadFile(filepath.Join(origin, "snapshots", pointer.Snapshot, "changes.json"))
	if err != nil {
		t.Fatal(err)
	}
	var changes Changes
	if err := json.Unmarshal(changesBytes, &changes); err != nil {
		t.Fatal(err)
	}
	mutate(&manifest, &changes)
	changesBytes, _ = json.Marshal(changes)
	manifest.ChangesSHA256, manifest.ChangesSize = digest(changesBytes), int64(len(changesBytes))
	manifestBytes, _ := json.Marshal(manifest)
	pointer.ManifestSHA256, pointer.ManifestSize = digest(manifestBytes), int64(len(manifestBytes))
	pointer.Snapshot = fmt.Sprintf("%d-%s", pointer.Revision, pointer.ManifestSHA256)
	pointerBytes, _ := json.Marshal(pointer)
	prefix := "/snapshots/" + pointer.Snapshot + "/"
	return map[string][]byte{"/current.json": pointerBytes, prefix + "manifest.json": manifestBytes, prefix + "changes.json": changesBytes}
}

func TestMirrorRejectsForgedMetadataBeforeDocumentRequests(t *testing.T) {
	source, origin := t.TempDir(), t.TempDir()
	a := strings.Repeat("a", 64)
	mirrorWrite(t, source, a, "")
	pointer := mirrorPublish(t, source, origin)
	for name, mutate := range map[string]func(*Manifest, *Changes){
		"nullInventory":        func(m *Manifest, c *Changes) { m.Entries = nil },
		"duplicateInventory":   func(m *Manifest, c *Changes) { m.Entries = append(m.Entries, m.Entries[0]) },
		"hugeDocument":         func(m *Manifest, c *Changes) { m.Entries[0].Size = MaxDocumentBytes + 1 },
		"parentTraversal":      func(m *Manifest, c *Changes) { m.Parent = "../../private" },
		"nullUpserts":          func(m *Manifest, c *Changes) { c.Upserts = nil },
		"missingInitialUpsert": func(m *Manifest, c *Changes) { c.Upserts = []Entry{} },
		"upsertMismatch":       func(m *Manifest, c *Changes) { c.Upserts[0].SHA256 = strings.Repeat("b", 64) },
		"liveTombstone":        func(m *Manifest, c *Changes) { c.Deletes = []string{a} },
		"totalSnapshotBytes": func(m *Manifest, c *Changes) {
			m.Entries = make([]Entry, MaxSnapshotBytes/MaxDocumentBytes+1)
			for i := range m.Entries {
				m.Entries[i] = Entry{EpisodeKey: fmt.Sprintf("%064x", i), SHA256: a, Size: MaxDocumentBytes}
			}
		},
		"tooManyEntries": func(m *Manifest, c *Changes) {
			m.Entries = make([]Entry, MaxEntries+1)
			for i := range m.Entries {
				m.Entries[i] = Entry{EpisodeKey: fmt.Sprintf("%064x", i), SHA256: a, Size: 1}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			artifacts := forgedArtifacts(t, origin, pointer, mutate)
			var documents atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, "/documents/") {
					documents.Add(1)
				}
				if data, ok := artifacts[r.URL.Path]; ok {
					w.Write(data)
				} else {
					http.NotFound(w, r)
				}
			}))
			defer upstream.Close()
			root := t.TempDir()
			if _, err := MirrorOnce(context.Background(), MirrorOptions{Upstream: upstream.URL, Root: root, Validate: mirrorValidator, Attempts: 1}); err == nil {
				t.Fatal("accepted forged metadata")
			}
			if documents.Load() != 0 {
				t.Fatal("downloaded documents before checking metadata")
			}
			if _, err := readPointer(root); !os.IsNotExist(err) {
				t.Fatalf("activated forged state: %v", err)
			}
		})
	}
}

func TestMirrorRejectsFalseDirectParentTombstone(t *testing.T) {
	source, origin, mirror := t.TempDir(), t.TempDir(), t.TempDir()
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	mirrorWrite(t, source, a, "")
	first := mirrorPublish(t, source, origin)
	var forged atomic.Value
	handler := NewHandler(origin)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if artifacts, ok := forged.Load().(map[string][]byte); ok {
			if data, ok := artifacts[r.URL.Path]; ok {
				w.Write(data)
				return
			}
		}
		handler.ServeHTTP(w, r)
	}))
	defer upstream.Close()
	mirrorSync(t, upstream.URL, mirror)
	mirrorWrite(t, source, a, "\n")
	second := mirrorPublish(t, source, origin)
	forged.Store(forgedArtifacts(t, origin, second, func(m *Manifest, c *Changes) { c.Deletes = []string{b} }))
	if _, err := MirrorOnce(context.Background(), MirrorOptions{Upstream: upstream.URL, Root: mirror, Validate: mirrorValidator, Attempts: 1}); err == nil {
		t.Fatal("accepted a deletion absent from the direct parent")
	}
	if got, _ := readPointer(mirror); got != first {
		t.Fatal("incorrect changes activated")
	}
}

func TestMirrorCorruptTruncatedAndEncodedBodies(t *testing.T) {
	source, origin := t.TempDir(), t.TempDir()
	a := strings.Repeat("a", 64)
	mirrorWrite(t, source, a, "")
	mirrorPublish(t, source, origin)
	handler := NewHandler(origin)
	for _, mode := range []string{"corrupt", "truncated", "encoded"} {
		t.Run(mode, func(t *testing.T) {
			var requests atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, "/documents/") {
					requests.Add(1)
					switch mode {
					case "corrupt":
						data := mirrorDoc(a, "")
						data[len(data)-1] = 'x'
						w.Write(data)
					case "truncated":
						io.WriteString(w, "{")
					case "encoded":
						w.Header().Set("Content-Encoding", "gzip")
						w.Write(mirrorDoc(a, ""))
					}
					return
				}
				handler.ServeHTTP(w, r)
			}))
			defer upstream.Close()
			root := t.TempDir()
			if _, err := MirrorOnce(context.Background(), MirrorOptions{Upstream: upstream.URL, Root: root, Validate: mirrorValidator, Attempts: 3, RetryDelay: time.Millisecond}); err == nil {
				t.Fatal("accepted unsafe response")
			}
			want := int32(3)
			if mode == "encoded" {
				want = 1
			}
			if requests.Load() != want {
				t.Fatalf("made %d requests, want %d", requests.Load(), want)
			}
			if _, err := readPointer(root); !os.IsNotExist(err) {
				t.Fatal("activated corrupt bytes")
			}
		})
	}
}

func TestMirrorRejectsChunkedOversizeAndHonorsDeadline(t *testing.T) {
	large := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.(http.Flusher).Flush()
		chunk := strings.Repeat(" ", 32<<10)
		for i := 0; i < MaxMetadataBytes/len(chunk)+1; i++ {
			if _, err := io.WriteString(w, chunk); err != nil {
				return
			}
		}
	}))
	defer large.Close()
	if _, err := MirrorOnce(context.Background(), MirrorOptions{Upstream: large.URL, Root: t.TempDir(), Validate: mirrorValidator, Attempts: 1}); err == nil {
		t.Fatal("accepted oversized chunked metadata")
	}
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer slow.Close()
	start := time.Now()
	if _, err := MirrorOnce(context.Background(), MirrorOptions{Upstream: slow.URL, Root: t.TempDir(), Validate: mirrorValidator, Timeout: 20 * time.Millisecond}); err == nil {
		t.Fatal("ignored total deadline")
	}
	if time.Since(start) > time.Second {
		t.Fatal("deadline failed to bound an unresponsive upstream")
	}
}

func TestStrictJSONRejectsCaseVariantsMissingAndDuplicateNestedFields(t *testing.T) {
	for _, data := range []string{
		`{"Format":"soundskip-distribution-v1","revision":1,"snapshot":"x","manifestSha256":"x","manifestSize":1}`,
		`{"format":"soundskip-distribution-v1","revision":1,"snapshot":"x","manifestSha256":"x"}`,
		`{"format":"soundskip-distribution-v1","revision":1,"parent":"","entries":[{"episodeKey":"a","episodeKey":"b","sha256":"x","size":1}],"changesSha256":"x","changesSize":1}`,
		`{"format":null,"revision":1,"snapshot":"x","manifestSha256":"x","manifestSize":1}`,
	} {
		if strings.Contains(data, "entries") {
			var manifest Manifest
			if strictJSON([]byte(data), &manifest) == nil {
				t.Fatalf("accepted %s", data)
			}
		} else {
			var pointer Pointer
			if strictJSON([]byte(data), &pointer) == nil {
				t.Fatalf("accepted %s", data)
			}
		}
	}
}
