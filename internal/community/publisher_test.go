package community

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func publicationFixture(key string) []byte {
	return []byte(`{"version":1,"episodeKey":"` + key + `","segments":[{"category":"sponsor","startMs":1000,"endMs":2000,"algorithm":"pcm8k-sha256-v0","before":"` + strings.Repeat("a", 64) + `","after":"` + strings.Repeat("b", 64) + `"}]}`)
}
func TestPublisherAtomicReadsAndDeletion(t *testing.T) {
	dir := t.TempDir()
	p, err := NewPublisher(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	key := strings.Repeat("c", 64)
	doc := publicationFixture(key)
	if err := p.Write(key, doc); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				w := httptest.NewRecorder()
				p.ServeHTTP(w, httptest.NewRequest("GET", "/v1/episodes/"+key+"/segments", nil))
				if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), doc) {
					t.Errorf("non-atomic read: %d %s", w.Code, w.Body.String())
					return
				}
			}
		}()
	}
	for i := 0; i < 20; i++ {
		if err := p.Write(key, doc); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()
	if err := p.Write(key, nil); err != nil {
		t.Fatal(err)
	}
	if err := p.Write(key, nil); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	p.ServeHTTP(w, httptest.NewRequest("GET", "/v1/episodes/"+key+"/segments", nil))
	if w.Code != 404 {
		t.Fatal(w.Code)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("temporary publication leaked: %v %v", entries, err)
	}
}
func TestPublisherRejectsInvalidAndSymlinks(t *testing.T) {
	dir := t.TempDir()
	p, err := NewPublisher(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	key := strings.Repeat("c", 64)
	if err := p.Write("../bad", nil); err == nil {
		t.Fatal("accepted path traversal")
	}
	if err := p.Write(key, publicationFixture(strings.Repeat("d", 64))); err == nil {
		t.Fatal("accepted mismatching key")
	}
	outside := filepath.Join(t.TempDir(), "private.json")
	if err := os.WriteFile(outside, publicationFixture(key), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, key+".json")); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"GET", "POST", "HEAD"} {
		w := httptest.NewRecorder()
		p.ServeHTTP(w, httptest.NewRequest(method, "/v1/episodes/"+key+"/segments", nil))
		want := 503
		if method != "GET" {
			want = 405
		}
		if w.Code != want {
			t.Fatalf("%s got %d", method, w.Code)
		}
	}
	if err := p.Write(key, publicationFixture(key)); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	p.ServeHTTP(w, httptest.NewRequest("GET", "/v1/episodes/"+key+"/segments", nil))
	if w.Code != 200 || !json.Valid(w.Body.Bytes()) {
		t.Fatal(w.Code)
	}
	for _, path := range []string{"/v1/episodes/%63" + key[1:] + "/segments", "/v1/episodes/../segments"} {
		w := httptest.NewRecorder()
		p.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 400 {
			t.Fatalf("%s: %d", path, w.Code)
		}
	}
}
