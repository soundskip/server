package main

import (
	"bytes"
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
func clientSegment(algorithm string, start, end int, before, after string) string {
	return fmt.Sprintf(`{"category":"sponsor","startMs":%d,"endMs":%d,"algorithm":%q,"before":%q,"after":%q}`,
		start, end, algorithm, strings.Repeat(before, 64), strings.Repeat(after, 64))
}

func TestRetrieveAllowsWireOnlyDocuments(t *testing.T) {
	t.Setenv("SOUNDSKIP_CREDENTIAL", "private-token")
	key := strings.Repeat("c", 64)
	for name, segments := range map[string][]string{
		"pcm reversed adjacent": {
			clientSegment("pcm8k-sha256-v0", 4000, 6000, "2", "3"),
			clientSegment("pcm8k-sha256-v0", 2000, 4000, "0", "1"),
		},
		"mp3 reversed adjacent": {
			clientSegment("mp3-frames-sha256-v1", 1044, 1828, "2", "3"),
			clientSegment("mp3-frames-sha256-v1", 522, 1044, "0", "1"),
		},
		"pcm shared intervening window": {
			clientSegment("pcm8k-sha256-v0", 2000, 4000, "0", "1"),
			clientSegment("pcm8k-sha256-v0", 5000, 6000, "1", "2"),
		},
		"mp3 shared intervening window": {
			clientSegment("mp3-frames-sha256-v1", 522, 1044, "0", "1"),
			clientSegment("mp3-frames-sha256-v1", 1253, 1828, "1", "2"),
		},
	} {
		t.Run(name, func(t *testing.T) {
			doc := []byte(`{"version":1,"episodeKey":"` + key + `","segments":[` + strings.Join(segments, ",") + `]}`)
			var hits atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				if r.Method != http.MethodGet || r.URL.Path != "/v1/episodes/"+key+"/segments" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
				_, _ = w.Write(doc)
			}))
			defer s.Close()
			var out bytes.Buffer
			if err := run([]string{"retrieve", "--url", s.URL, "--episode", key}, &out, io.Discard); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(out.Bytes(), doc) {
				t.Fatalf("retrieve changed response bytes: %s", out.Bytes())
			}
			file := filepath.Join(t.TempDir(), "annotation.json")
			if err := os.WriteFile(file, doc, 0600); err != nil {
				t.Fatal(err)
			}
			out.Reset()
			if err := run([]string{"submit", "--url", s.URL, "--document", file, "--idempotency-key", "retry-1"}, &out, io.Discard); err == nil {
				t.Fatal("submit accepted a document outside the publication profile")
			}
			if hits.Load() != 1 || out.Len() != 0 {
				t.Fatalf("submit sent a request or wrote output: hits=%d output=%s", hits.Load(), out.Bytes())
			}
		})
	}
}

func TestRetrieveRejectsInvalidResponses(t *testing.T) {
	key := strings.Repeat("c", 64)
	pcm := clientSegment("pcm8k-sha256-v0", 2000, 4000, "0", "1")
	mp3 := clientSegment("mp3-frames-sha256-v1", 1253, 1828, "2", "3")
	for name, doc := range map[string]string{
		"key mismatch":      string(clientFixture(strings.Repeat("d", 64))),
		"unknown field":     `{"version":1,"episodeKey":"` + key + `","segments":[],"extra":true}`,
		"duplicate version": `{"version":1,"version":1,"episodeKey":"` + key + `","segments":[]}`,
		"mixed algorithms":  `{"version":1,"episodeKey":"` + key + `","segments":[` + pcm + `,` + mp3 + `]}`,
	} {
		t.Run(name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, doc)
			}))
			defer s.Close()
			var out bytes.Buffer
			if err := run([]string{"retrieve", "--url", s.URL, "--episode", key}, &out, io.Discard); err == nil {
				t.Fatal("retrieve accepted invalid response")
			}
			if out.Len() != 0 {
				t.Fatalf("retrieve wrote invalid response: %s", out.Bytes())
			}
		})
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
