package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func put(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestHTTP(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "arbitrary-filename.json", demo(t))
	put(t, dir, "private.txt", []byte("not an annotation"))
	put(t, dir, "empty.json", []byte(`{"version":0,"episodeKey":"empty","segments":[]}`))
	h, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	defer srv.Close()
	for _, tc := range []struct {
		method string
		path   string
		status int
	}{
		{"GET", "/v0/episodes/demo/segments", 200},
		{"GET", "/v0/episodes/demo/segments?untrusted=/etc/passwd", 200},
		{"GET", "/v0/episodes/empty/segments", 200},
		{"GET", "/v0/episodes/unknown/segments", 404},
		{"GET", "/v0/episodes/arbitrary-filename/segments", 404},
		{"GET", "/v0/episodes/private/segments", 404},
		{"GET", "/v0/episodes/0/segments", 404},
		{"GET", "/v0/episodes/" + strings.Repeat("a", 64) + "/segments", 404},
		{"GET", "/v0/episodes/" + strings.Repeat("a", 65) + "/segments", 400},
		{"GET", "/v0/episodes/Demo/segments", 400},
		{"GET", "/v0/episodes/-demo/segments", 400},
		{"GET", "/v0/episodes//segments", 400},
		{"GET", "/v0/episodes/../segments", 400},
		{"GET", "/v0/episodes/../../etc/passwd/segments", 400},
		{"GET", "/v0/episodes/%2e%2e/segments", 400},
		{"GET", "/v0/episodes/demo%2fother/segments", 400},
		{"GET", "/v0/episodes/%64emo/segments", 400},
		{"GET", "/v0/episodes/demo.json/segments", 400},
		{"GET", "/v0/episodes/demo/segments/", 404},
		{"GET", "/v1/episodes/demo/segments", 404},
		{"GET", "/examples/demo.json", 404},
		{"GET", "/etc/passwd", 404},
		{"GET", "/", 404},
		{"POST", "/v0/episodes/demo/segments", 405},
		{"PUT", "/v0/episodes/demo/segments", 405},
		{"DELETE", "/v0/episodes/demo/segments", 405},
		{"PATCH", "/v0/episodes/demo/segments", 405},
		{"OPTIONS", "/v0/episodes/demo/segments", 405},
		{"HEAD", "/v0/episodes/demo/segments", 405},
		{"POST", "/v0/episodes/missing/segments", 405},
		{"POST", "/upload", 404},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			req, err := http.NewRequest(tc.method, srv.URL+tc.path, strings.NewReader("must not be stored"))
			if err != nil {
				t.Fatal(err)
			}
			res, err := srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			body, err := io.ReadAll(res.Body)
			if err != nil {
				t.Fatal(err)
			}
			if res.StatusCode != tc.status {
				t.Fatalf("status = %d, want %d; body %s", res.StatusCode, tc.status, body)
			}
			if res.Header.Get("X-Content-Type-Options") != "nosniff" {
				t.Error("missing nosniff header")
			}
			if tc.status == 405 && res.Header.Get("Allow") != "GET" {
				t.Error("405 response must allow GET")
			}
			if tc.status != 200 {
				if bytes.Contains(body, demo(t)) || bytes.Contains(body, []byte(dir)) {
					t.Error("error response leaked annotation or local directory")
				}
				return
			}
			if res.Header.Get("Content-Type") != "application/json" {
				t.Fatalf("content type = %q", res.Header.Get("Content-Type"))
			}
			doc, err := parseDocument(body)
			if err != nil {
				t.Fatalf("invalid response: %v", err)
			}
			if strings.Contains(tc.path, "/empty/") {
				if doc.EpisodeKey != "empty" || len(doc.Segments) != 0 || !bytes.Contains(body, []byte(`"segments":[]`)) {
					t.Fatalf("wrong empty response: %s", body)
				}
			} else {
				var got, want any
				if err := json.Unmarshal(body, &got); err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(demo(t), &want); err != nil {
					t.Fatal(err)
				}
				gotJSON, _ := json.Marshal(got)
				wantJSON, _ := json.Marshal(want)
				if !bytes.Equal(gotJSON, wantJSON) {
					t.Fatalf("response = %s, want %s", gotJSON, wantJSON)
				}
			}
		})
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 3 {
		t.Fatalf("requests changed directory: %v, %v", entries, err)
	}
}

func TestLoadVersionToken(t *testing.T) {
	for _, tc := range []struct {
		name    string
		version string
		wantErr bool
	}{
		{"literal zero", "0", false},
		{"negative zero", "-0", true},
		{"whitespace around zero", " \t\r\n0 \t\r\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			data := strings.Replace(string(demo(t)), `"version":0`, `"version":`+tc.version, 1)
			put(t, dir, "demo.json", []byte(data))
			if _, err := Load(dir); (err != nil) != tc.wantErr {
				t.Fatalf("Load() error = %v, want error %v", err, tc.wantErr)
			}
		})
	}
}

func TestLoadRejectsInvalidConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, string)
	}{
		{"malformed JSON", func(t *testing.T, dir string) { put(t, dir, "bad.json", []byte("{")) }},
		{"invalid annotation", func(t *testing.T, dir string) { put(t, dir, "bad.json", []byte(`{"version":0}`)) }},
		{"duplicate episode key", func(t *testing.T, dir string) { put(t, dir, "duplicate.json", demo(t)) }},
		{"oversize", func(t *testing.T, dir string) {
			put(t, dir, "huge.json", bytes.Repeat([]byte(" "), maxDocumentBytes+1))
		}},
		{"JSON directory", func(t *testing.T, dir string) {
			if err := os.Mkdir(filepath.Join(dir, "nested.json"), 0700); err != nil {
				t.Fatal(err)
			}
		}},
		{"JSON symlink", func(t *testing.T, dir string) {
			outside := t.TempDir()
			put(t, outside, "target.json", demo(t))
			if err := os.Symlink(filepath.Join(outside, "target.json"), filepath.Join(dir, "link.json")); err != nil {
				t.Fatal(err)
			}
		}},
		{"internal JSON symlink", func(t *testing.T, dir string) {
			if err := os.Symlink("valid.json", filepath.Join(dir, "link.json")); err != nil {
				t.Fatal(err)
			}
		}},
		{"broken JSON symlink", func(t *testing.T, dir string) {
			if err := os.Symlink("missing", filepath.Join(dir, "link.json")); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			put(t, dir, "valid.json", demo(t))
			tc.setup(t, dir)
			if h, err := Load(dir); err == nil || h != nil {
				t.Fatalf("Load = %v, %v; want nil handler and error", h, err)
			}
		})
	}
	t.Run("missing directory", func(t *testing.T) {
		if _, err := Load(filepath.Join(t.TempDir(), "missing")); err == nil {
			t.Fatal("accepted missing directory")
		}
	})
	t.Run("file instead of directory", func(t *testing.T) {
		dir := t.TempDir()
		put(t, dir, "file", []byte("x"))
		if _, err := Load(filepath.Join(dir, "file")); err == nil {
			t.Fatal("accepted file as directory")
		}
	})
}

func TestSnapshotAndConcurrentReads(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "demo.json", demo(t))
	h, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest("GET", "/v0/episodes/demo/segments", nil))
			if w.Code != 200 {
				t.Errorf("snapshot status = %d", w.Code)
			}
		}()
	}
	wg.Wait()
}

func TestEmptyDirectoryAndIgnoredFiles(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "notes.txt", []byte("invalid JSON is ignored for non-annotations"))
	if err := os.Mkdir(filepath.Join(dir, "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(dir, "nested"), "demo.json", demo(t))
	h, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/v0/episodes/demo/segments", nil))
	if w.Code != 404 {
		t.Fatalf("nested or unconfigured document served: status %d", w.Code)
	}
}

func TestDocumentSizeBoundary(t *testing.T) {
	dir := t.TempDir()
	valid := demo(t)
	data := append(valid, bytes.Repeat([]byte(" "), maxDocumentBytes-len(valid))...)
	put(t, dir, "demo.json", data)
	if _, err := Load(dir); err != nil {
		t.Fatalf("rejected document at size limit: %v", err)
	}
	put(t, dir, "demo.json", append(data, ' '))
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversize error = %v, want size limit error", err)
	}
}

func TestUnreadableAnnotation(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "demo.json", demo(t))
	path := filepath.Join(dir, "demo.json")
	if err := os.Chmod(path, 0000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(path, 0600); err != nil {
			t.Error(err)
		}
	})
	if file, err := os.Open(path); err == nil {
		file.Close()
		t.Skip("this user can read files despite permission bits")
	}
	if h, err := Load(dir); err == nil || h != nil {
		t.Fatalf("unreadable file: Load = %v, %v", h, err)
	}
}

func TestReadAnnotationConfinedToRoot(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, name := range []string{"missing.json", ".", "../outside.json", "/etc/passwd"} {
		if _, err := readAnnotation(root, name); err == nil {
			t.Errorf("readAnnotation(%q) succeeded", name)
		}
	}
}
