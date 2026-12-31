package community

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPostgresHTTPPublication(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	p, err := NewPublisher(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	server := httptest.NewServer(NewAPI(s, p))
	defer server.Close()
	request := func(path, token string, payload any, status int) []byte {
		t.Helper()
		raw, _ := json.Marshal(payload)
		r, err := http.NewRequest("POST", server.URL+path, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Content-Type", "application/json")
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		response, err := server.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		data, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != status {
			t.Fatalf("%s: %d %s", path, response.StatusCode, data)
		}
		return data
	}
	key := strings.Repeat("c", 64)
	doc := publicationFixture(key)
	for i := 0; i < 2; i++ {
		invite, err := s.Invite(ctx)
		if err != nil {
			t.Fatal(err)
		}
		raw := request("/v1/community/credentials", "", map[string]string{"invite": invite}, 201)
		var credential Credential
		if err := json.Unmarshal(raw, &credential); err != nil {
			t.Fatal(err)
		}
		if credential.Credential == "" {
			t.Fatal("missing credential")
		}
		if err := s.Grant(ctx, credential.ContributorID, true, false); err != nil {
			t.Fatal(err)
		}
		request("/v1/community/observations", credential.Credential, map[string]any{"idempotencyKey": "first", "document": json.RawMessage(doc)}, 201)
		request("/v1/community/observations", credential.Credential, map[string]any{"idempotencyKey": "first", "document": json.RawMessage(doc)}, 200)
	}
	if _, err := s.PublishOne(ctx, p.Write); err != nil {
		t.Fatal(err)
	}
	response, err := server.Client().Get(server.URL + "/v1/episodes/" + key + "/segments")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != 200 || strings.Contains(string(raw), "contributorId") {
		t.Fatal(response.StatusCode, string(raw))
	}
	var published annotation
	if err := json.Unmarshal(raw, &published); err != nil || len(published.Segments) != 1 {
		t.Fatal(string(raw), err)
	}
}
