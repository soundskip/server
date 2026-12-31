package distribution

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func mirrorValidator(data []byte) (string, error) {
	var document struct {
		Version    int             `json:"version"`
		EpisodeKey string          `json:"episodeKey"`
		Segments   json.RawMessage `json:"segments"`
	}
	if err := json.Unmarshal(data, &document); err != nil || document.Version != 1 || !keyOK(document.EpisodeKey) || string(document.Segments) != "[]" {
		return "", fmt.Errorf("invalid synthetic annotation")
	}
	return document.EpisodeKey, nil
}

func mirrorDoc(key, padding string) []byte {
	return []byte(fmt.Sprintf(`{"version":1,"episodeKey":%q,"segments":[]}%s`, key, padding))
}

func mirrorWrite(t *testing.T, root, key, padding string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, key+".json"), mirrorDoc(key, padding), 0600); err != nil {
		t.Fatal(err)
	}
}

func mirrorPublish(t *testing.T, source, root string) Pointer {
	t.Helper()
	p, err := Publish(source, root, mirrorValidator)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func mirrorSync(t *testing.T, upstream, root string) Pointer {
	t.Helper()
	p, err := MirrorOnce(context.Background(), MirrorOptions{Upstream: upstream, Root: root, Validate: mirrorValidator, RetryDelay: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestMirrorIncrementalTombstoneAndRemirror(t *testing.T) {
	source, origin, mirror, replica := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	a, b, c := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	mirrorWrite(t, source, a, "")
	mirrorWrite(t, source, b, "")
	first := mirrorPublish(t, source, origin)
	var mu sync.Mutex
	requests := make(map[string]int)
	handler := NewHandler(origin)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests[r.URL.Path]++
		mu.Unlock()
		handler.ServeHTTP(w, r)
	}))
	defer upstream.Close()
	if got := mirrorSync(t, upstream.URL, mirror); got != first {
		t.Fatalf("first pointer = %#v, want %#v", got, first)
	}
	mirrorWrite(t, source, b, "\n")
	mirrorWrite(t, source, c, "")
	if err := os.Remove(filepath.Join(source, a+".json")); err != nil {
		t.Fatal(err)
	}
	second := mirrorPublish(t, source, origin)
	if got := mirrorSync(t, upstream.URL, mirror); got != second {
		t.Fatalf("second pointer = %#v, want %#v", got, second)
	}
	mu.Lock()
	if requests["/snapshots/"+second.Snapshot+"/documents/"+a+".json"] != 0 {
		t.Error("downloaded deleted document")
	}
	mu.Unlock()
	rehost := httptest.NewServer(NewHandler(mirror))
	defer rehost.Close()
	if got := mirrorSync(t, rehost.URL, replica); got != second {
		t.Fatalf("replica pointer = %#v, want %#v", got, second)
	}
	for _, root := range []string{mirror, replica} {
		server := httptest.NewServer(NewHandler(root))
		for _, test := range []struct {
			key    string
			status int
			body   []byte
		}{{a, 404, nil}, {b, 200, mirrorDoc(b, "\n")}, {c, 200, mirrorDoc(c, "")}} {
			response, err := http.Get(server.URL + "/v1/episodes/" + test.key + "/segments")
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(response.Body)
			response.Body.Close()
			if response.StatusCode != test.status || (test.status == 200 && !bytes.Equal(body, test.body)) {
				t.Errorf("playback %s: status %d, body %q", test.key, response.StatusCode, body)
			}
		}
		server.Close()
	}
}

func TestMirrorReusesUnchangedAndFallsBackAfterSkippedRevision(t *testing.T) {
	source, origin, mirror := t.TempDir(), t.TempDir(), t.TempDir()
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	mirrorWrite(t, source, a, "")
	mirrorWrite(t, source, b, "")
	mirrorPublish(t, source, origin)
	var documentRequests atomic.Int32
	handler := NewHandler(origin)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/documents/") {
			documentRequests.Add(1)
		}
		handler.ServeHTTP(w, r)
	}))
	defer upstream.Close()
	mirrorSync(t, upstream.URL, mirror)
	documentRequests.Store(0)
	mirrorWrite(t, source, a, "\n")
	mirrorPublish(t, source, origin)
	mirrorSync(t, upstream.URL, mirror)
	if got := documentRequests.Load(); got != 1 {
		t.Fatalf("incremental downloaded %d documents, want 1", got)
	}
	mirrorWrite(t, source, a, "\n\n")
	missed := mirrorPublish(t, source, origin)
	mirrorWrite(t, source, a, "\n\n\n")
	latest := mirrorPublish(t, source, origin)
	if err := os.RemoveAll(filepath.Join(origin, "snapshots", missed.Snapshot)); err != nil {
		t.Fatal(err)
	}
	documentRequests.Store(0)
	if got := mirrorSync(t, upstream.URL, mirror); got != latest {
		t.Fatal("missed current pointer")
	}
	if got := documentRequests.Load(); got != 2 {
		t.Fatalf("full fallback downloaded %d documents, want 2", got)
	}
}

func TestMirrorRetriesVisibilityAndPreservesActiveOnFailure(t *testing.T) {
	source, origin, mirror := t.TempDir(), t.TempDir(), t.TempDir()
	a := strings.Repeat("a", 64)
	mirrorWrite(t, source, a, "")
	first := mirrorPublish(t, source, origin)
	var fail atomic.Bool
	var requests atomic.Int32
	handler := NewHandler(origin)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/documents/") && fail.Load() {
			requests.Add(1)
			http.NotFound(w, r)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer upstream.Close()
	mirrorSync(t, upstream.URL, mirror)
	mirrorWrite(t, source, a, "\n")
	second := mirrorPublish(t, source, origin)
	fail.Store(true)
	_, err := MirrorOnce(context.Background(), MirrorOptions{Upstream: upstream.URL, Root: mirror, Validate: mirrorValidator, Attempts: 3, RetryDelay: time.Millisecond})
	if err == nil || requests.Load() != 3 {
		t.Fatalf("missing artifact: err %v requests %d", err, requests.Load())
	}
	if got, err := readPointer(mirror); err != nil || got != first {
		t.Fatalf("failed sync changed pointer: %#v %v", got, err)
	}
	matches, err := filepath.Glob(filepath.Join(mirror, ".stage-*"))
	if err != nil || len(matches) != 0 {
		t.Fatalf("staging leaked: %v %v", matches, err)
	}
	fail.Store(false)
	if got := mirrorSync(t, upstream.URL, mirror); got != second {
		t.Fatal("retry did not activate second snapshot")
	}
}

func TestMirrorOriginBindingRollbackAndConflict(t *testing.T) {
	source, origin, mirror := t.TempDir(), t.TempDir(), t.TempDir()
	a := strings.Repeat("a", 64)
	mirrorWrite(t, source, a, "")
	first := mirrorPublish(t, source, origin)
	oldPointer, err := os.ReadFile(filepath.Join(origin, "current.json"))
	if err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(origin)
	var override atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/current.json" {
			if data, ok := override.Load().([]byte); ok {
				w.Write(data)
				return
			}
		}
		handler.ServeHTTP(w, r)
	}))
	defer upstream.Close()
	mirrorSync(t, upstream.URL, mirror)
	other := httptest.NewServer(handler)
	defer other.Close()
	if _, err := MirrorOnce(context.Background(), MirrorOptions{Upstream: other.URL, Root: mirror, Validate: mirrorValidator}); err == nil {
		t.Fatal("accepted a different origin using the same cursor")
	}
	mirrorWrite(t, source, a, "\n")
	second := mirrorPublish(t, source, origin)
	mirrorSync(t, upstream.URL, mirror)
	override.Store(oldPointer)
	if _, err := MirrorOnce(context.Background(), MirrorOptions{Upstream: upstream.URL, Root: mirror, Validate: mirrorValidator}); err == nil {
		t.Fatal("accepted rollback")
	}
	conflict := first
	conflict.Revision = second.Revision
	conflict.Snapshot = fmt.Sprintf("%d-%s", conflict.Revision, conflict.ManifestSHA256)
	conflictingBytes, _ := json.Marshal(conflict)
	override.Store(conflictingBytes)
	if _, err := MirrorOnce(context.Background(), MirrorOptions{Upstream: upstream.URL, Root: mirror, Validate: mirrorValidator}); err == nil {
		t.Fatal("accepted conflicting revision")
	}
	if got, _ := readPointer(mirror); got != second {
		t.Fatal("unsafe cursor changed active pointer")
	}
}

func TestMirrorMalformedUpstreamIsBounded(t *testing.T) {
	for name, body := range map[string]string{
		"duplicate":    `{"format":"soundskip-distribution-v1","format":"soundskip-distribution-v1"}`,
		"trailing":     `{} {}`,
		"unknown":      `{"surprise":true}`,
		"path":         `{"format":"soundskip-distribution-v1","revision":1,"snapshot":"../../outside","manifestSha256":"` + strings.Repeat("a", 64) + `","manifestSize":1}`,
		"hugeRevision": `{"format":"soundskip-distribution-v1","revision":9007199254740992,"snapshot":"9007199254740992-` + strings.Repeat("a", 64) + `","manifestSha256":"` + strings.Repeat("a", 64) + `","manifestSize":1}`,
	} {
		t.Run(name, func(t *testing.T) {
			var requests atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				io.WriteString(w, body)
			}))
			defer upstream.Close()
			root := t.TempDir()
			if _, err := MirrorOnce(context.Background(), MirrorOptions{Upstream: upstream.URL, Root: root, Validate: mirrorValidator, RetryDelay: time.Millisecond}); err == nil {
				t.Fatal("accepted malicious metadata")
			}
			if requests.Load() != 1 {
				t.Fatalf("made %d requests for invalid pointer", requests.Load())
			}
			if _, err := os.Stat(filepath.Join(root, "current.json")); !os.IsNotExist(err) {
				t.Fatalf("activated malformed pointer: %v", err)
			}
		})
	}
}

func TestMirrorRejectsRedirectAndOversize(t *testing.T) {
	var targetRequests atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetRequests.Add(1)
	}))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer redirect.Close()
	if _, err := MirrorOnce(context.Background(), MirrorOptions{Upstream: redirect.URL, Root: t.TempDir(), Validate: mirrorValidator}); err == nil || targetRequests.Load() != 0 {
		t.Fatal("followed upstream redirect")
	}
	oversize := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1073741824")
	}))
	defer oversize.Close()
	if _, err := MirrorOnce(context.Background(), MirrorOptions{Upstream: oversize.URL, Root: t.TempDir(), Validate: mirrorValidator}); err == nil {
		t.Fatal("accepted oversized pointer")
	}
}

func TestMirrorRetriesTransientArtifactVisibility(t *testing.T) {
	source, origin, mirror := t.TempDir(), t.TempDir(), t.TempDir()
	a := strings.Repeat("a", 64)
	mirrorWrite(t, source, a, "")
	want := mirrorPublish(t, source, origin)
	var count atomic.Int32
	handler := NewHandler(origin)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/documents/") && count.Add(1) < 3 {
			http.NotFound(w, r)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer upstream.Close()
	if got := mirrorSync(t, upstream.URL, mirror); got != want || count.Load() != 3 {
		t.Fatalf("transient visibility: pointer %#v requests %d", got, count.Load())
	}
}

func TestMirrorLocalFileSafetyAndCancellation(t *testing.T) {
	outside, root := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "upstream.json"), []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "upstream.json"), filepath.Join(root, "upstream.json")); err != nil {
		t.Skip(err)
	}
	if _, err := MirrorOnce(context.Background(), MirrorOptions{Upstream: "http://127.0.0.1:1", Root: root, Validate: mirrorValidator}); err == nil {
		t.Fatal("accepted binding symlink")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := MirrorOnce(ctx, MirrorOptions{Upstream: "http://127.0.0.1:1", Root: t.TempDir(), Validate: mirrorValidator}); err == nil {
		t.Fatal("ignored cancellation")
	}
	for _, upstream := range []string{"file:///tmp/root", "https://user:pass@example.com", "http://example.com/a/../b", "http://example.com?token=secret", "http://example.com/a%2fb", "http://example.com/#x"} {
		if _, err := canonicalUpstream(upstream); err == nil {
			t.Errorf("accepted unsafe URL %q", upstream)
		}
	}
}
