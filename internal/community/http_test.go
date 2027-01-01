package community

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type fakeStore struct {
	err         error
	submissions int
}

func (f *fakeStore) Redeem(context.Context, string) (Credential, error) { return Credential{}, f.err }
func (f *fakeStore) Authenticate(_ context.Context, token string) (Actor, error) {
	if token != "valid" {
		return Actor{}, ErrUnauthorized
	}
	return Actor{}, nil
}
func (f *fakeStore) Submit(context.Context, Actor, string, []byte) (string, bool, error) {
	f.submissions++
	return "observation", false, f.err
}
func (f *fakeStore) Vote(context.Context, Actor, string, int) error                { return f.err }
func (f *fakeStore) Report(context.Context, Actor, string, string) error           { return f.err }
func (f *fakeStore) Moderate(context.Context, Actor, string, string, string) error { return f.err }
func TestAPIValidationAndAuthentication(t *testing.T) {
	tests := []struct {
		name, path, method, body, auth, media string
		want                                  int
	}{
		{"unauthenticated", "observations", "POST", `{}`, "", "application/json", 401},
		{"unknown", "missing", "POST", `{}`, "Bearer valid", "application/json", 404},
		{"method", "observations", "GET", `{}`, "Bearer valid", "application/json", 405},
		{"wrong media", "observations", "POST", `{}`, "Bearer valid", "text/plain", 400},
		{"unknown field", "observations", "POST", `{"idempotencyKey":"x","document":{},"audio":"secret"}`, "Bearer valid", "application/json", 400},
		{"duplicate", "observations", "POST", `{"idempotencyKey":"x","idempotencyKey":"y","document":{}}`, "Bearer valid", "application/json", 400},
		{"case folded", "observations", "POST", `{"IdempotencyKey":"x","document":{}}`, "Bearer valid", "application/json", 400},
		{"trailing", "observations", "POST", `{"idempotencyKey":"x","document":{}} {}`, "Bearer valid", "application/json", 400},
		{"missing", "observations", "POST", `{"idempotencyKey":"x"}`, "Bearer valid", "application/json", 400},
		{"null", "observations", "POST", `null`, "Bearer valid", "application/json", 400},
		{"success", "observations", "POST", `{"idempotencyKey":"x","document":{}}`, "Bearer valid", "application/json", 201},
		{"invalid vote", "votes", "POST", `{"observationId":"x","value":1.0}`, "Bearer valid", "application/json", 400},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &fakeStore{}
			a := NewAPI(s, http.NotFoundHandler())
			r := httptest.NewRequest(tt.method, "/v1/community/"+tt.path, strings.NewReader(tt.body))
			r.Header.Set("Content-Type", tt.media)
			r.Header.Set("Authorization", tt.auth)
			w := httptest.NewRecorder()
			a.ServeHTTP(w, r)
			if w.Code != tt.want {
				t.Fatalf("got %d: %s", w.Code, w.Body.String())
			}
			if !json.Valid(w.Body.Bytes()) {
				t.Fatal("not JSON")
			}
			if w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("cacheable private response")
			}
		})
	}
}
func TestAPIStoreErrors(t *testing.T) {
	for _, tt := range []struct {
		err    error
		status int
	}{{ErrInvalid, 400}, {ErrUnauthorized, 401}, {ErrForbidden, 403}, {ErrNotFound, 404}, {ErrConflict, 409}, {ErrLimited, 429}, {errors.New("private DSN credentials"), 503}} {
		a := NewAPI(&fakeStore{err: tt.err}, http.NotFoundHandler())
		r := httptest.NewRequest("POST", "/v1/community/observations", strings.NewReader(`{"idempotencyKey":"x","document":{}}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer valid")
		w := httptest.NewRecorder()
		a.ServeHTTP(w, r)
		if w.Code != tt.status || strings.Contains(w.Body.String(), "private") {
			t.Fatalf("%v: %d %s", tt.err, w.Code, w.Body.String())
		}
	}
}
func TestAPIRequestLimit(t *testing.T) {
	a := NewAPI(&fakeStore{}, http.NotFoundHandler())
	for i := 0; i < 121; i++ {
		w := httptest.NewRecorder()
		a.ServeHTTP(w, httptest.NewRequest("POST", "/v1/community/observations", nil))
		if i == 120 && w.Code != 429 {
			t.Fatal(w.Code)
		}
	}
}
