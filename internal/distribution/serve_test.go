package distribution

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHandlerRoutesHeadersAndMethodBounds(t *testing.T) {
	source, root := t.TempDir(), t.TempDir()
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	mirrorWrite(t, source, a, "\n")
	pointer := mirrorPublish(t, source, root)
	if err := os.WriteFile(filepath.Join(root, "upstream.json"), []byte(`{"secret":"not exposed"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "snapshots", pointer.Snapshot, "documents", b+".json"), mirrorDoc(b, ""), 0600); err != nil {
		t.Fatal(err)
	}
	handler := NewHandler(root)
	for _, route := range []string{
		"/current.json",
		"/snapshots/" + pointer.Snapshot + "/manifest.json",
		"/snapshots/" + pointer.Snapshot + "/changes.json",
		"/snapshots/" + pointer.Snapshot + "/documents/" + a + ".json",
		"/v1/episodes/" + a + "/segments",
	} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, route, nil))
		if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "application/json" || response.Header().Get("ETag") == "" || response.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("GET %s: %d %v", route, response.Code, response.Header())
		}
		if strings.Contains(route, "/snapshots/") != strings.Contains(response.Header().Get("Cache-Control"), "immutable") {
			t.Errorf("incorrect cache policy on %s", route)
		}
		head := httptest.NewRecorder()
		handler.ServeHTTP(head, httptest.NewRequest(http.MethodHead, route, nil))
		if head.Code != 200 || head.Body.Len() != 0 || head.Header().Get("Content-Length") != response.Header().Get("Content-Length") {
			t.Errorf("HEAD %s: %d %v", route, head.Code, head.Header())
		}
		conditional := httptest.NewRequest(http.MethodGet, route, nil)
		conditional.Header.Set("If-None-Match", response.Header().Get("ETag"))
		cached := httptest.NewRecorder()
		handler.ServeHTTP(cached, conditional)
		if cached.Code != http.StatusNotModified || cached.Body.Len() != 0 {
			t.Errorf("conditional GET %s: %d", route, cached.Code)
		}
	}
	for _, route := range []string{
		"/", "/upstream.json", "/.lock", "/snapshots/", "/current.json?secret=x",
		"/snapshots/" + pointer.Snapshot + "/documents/" + b + ".json",
		"/snapshots/" + pointer.Snapshot + "/documents/../../current.json",
		"/snapshots/" + pointer.Snapshot + "/documents/%2e%2e/current.json",
		"/snapshots/" + pointer.Snapshot + "/documents/" + strings.ToUpper(a) + ".json",
		"/v1/episodes/" + b + "/segments", "//current.json",
	} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, route, nil))
		if response.Code != http.StatusNotFound {
			t.Errorf("GET %s: %d, want 404", route, response.Code)
		}
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/current.json", nil))
	if response.Code != http.StatusMethodNotAllowed || response.Header().Get("Allow") != "GET, HEAD" {
		t.Fatal("accepted mutating request")
	}
}

func TestHandlerRejectsSymlinksAndCorruption(t *testing.T) {
	source, root, outside := t.TempDir(), t.TempDir(), t.TempDir()
	a := strings.Repeat("a", 64)
	mirrorWrite(t, source, a, "")
	pointer := mirrorPublish(t, source, root)
	document := filepath.Join(root, "snapshots", pointer.Snapshot, "documents", a+".json")
	if err := os.Remove(document); err != nil {
		t.Fatal(err)
	}
	mirrorWrite(t, outside, a, "")
	if err := os.Symlink(filepath.Join(outside, a+".json"), document); err != nil {
		t.Skip(err)
	}
	for _, route := range []string{"/v1/episodes/" + a + "/segments", "/snapshots/" + pointer.Snapshot + "/documents/" + a + ".json"} {
		response := httptest.NewRecorder()
		NewHandler(root).ServeHTTP(response, httptest.NewRequest(http.MethodGet, route, nil))
		if response.Code != http.StatusServiceUnavailable {
			t.Errorf("served symlink at %s: %d", route, response.Code)
		}
	}
	if err := os.Remove(document); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(document, []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	NewHandler(root).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/v1/episodes/"+a+"/segments", nil))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatal("served corrupt document")
	}
}

func TestHandlerCapsConcurrentArtifactRequests(t *testing.T) {
	handler := NewHandler(t.TempDir()).(*artifactHandler)
	for i := 0; i < cap(handler.slots); i++ {
		handler.slots <- struct{}{}
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/current.json", nil))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatal("exceeded handler concurrency cap")
	}
}
