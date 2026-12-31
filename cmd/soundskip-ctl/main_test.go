package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIdentityCommand(t *testing.T) {
	var out bytes.Buffer
	if err := run([]string{"identity", "--kind", "guid", "--podcast", "550e8400-e29b-41d4-a716-446655440000", "--guid", "ep-1"}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	var result map[string]string
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result["episodeKey"] != "0d8bc7f01150e89917e8e0e4de6cc4b425cf8780e0aa27a6866a5d8eeee0ca56" {
		t.Fatal(result)
	}
}
func clientFixture(key string) []byte {
	return []byte(`{"version":1,"episodeKey":"` + key + `","segments":[]}`)
}
func TestSubmitRetrieve(t *testing.T) {
	t.Setenv("SOUNDSKIP_CREDENTIAL", "private-token")
	key := strings.Repeat("c", 64)
	doc := clientFixture(key)
	file := filepath.Join(t.TempDir(), "annotation.json")
	if err := os.WriteFile(file, doc, 0600); err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			_, _ = w.Write(doc)
			return
		}
		if r.Header.Get("Authorization") != "Bearer private-token" {
			t.Error("missing authentication")
		}
		var payload struct {
			Key      string          `json:"idempotencyKey"`
			Document json.RawMessage `json:"document"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload.Key != "retry-1" || !bytes.Equal(payload.Document, doc) {
			t.Errorf("bad submission %+v %v", payload, err)
		}
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"observationId":"obs"}`))
	}))
	defer s.Close()
	for _, args := range [][]string{{"submit", "--url", s.URL, "--document", file, "--idempotency-key", "retry-1"}, {"retrieve", "--url", s.URL, "--episode", key}} {
		var out bytes.Buffer
		if err := run(args, &out, io.Discard); err != nil {
			t.Fatal(err)
		}
		if !json.Valid(out.Bytes()) {
			t.Fatal(out.String())
		}
	}
}
func TestClientRejectsRedirectsAndInsecureOrigins(t *testing.T) {
	for _, raw := range []string{"http://example.test", "https://user:secret@example.test", "https://example.test/path", "https://example.test?q=private", "https://example.test/#fragment"} {
		if _, err := validatedOrigin(raw); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	var hits int
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, 307) }))
	defer redirect.Close()
	if err := run([]string{"retrieve", "--url", redirect.URL, "--episode", strings.Repeat("a", 64)}, io.Discard, io.Discard); err == nil {
		t.Fatal("accepted redirect")
	}
	if hits != 0 {
		t.Fatal("followed redirect")
	}
}
