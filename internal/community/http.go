package community

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type WriteStore interface {
	Redeem(context.Context, string) (Credential, error)
	Authenticate(context.Context, string) (Actor, error)
	Submit(context.Context, Actor, string, []byte) (string, bool, error)
	Vote(context.Context, Actor, string, int) error
	Report(context.Context, Actor, string, string) error
	Moderate(context.Context, Actor, string, string, string) error
}

type API struct {
	store    WriteStore
	reads    http.Handler
	slots    chan struct{}
	mu       sync.Mutex
	window   time.Time
	requests int
}

func NewAPI(store WriteStore, reads http.Handler) *API {
	return &API{store: store, reads: reads, slots: make(chan struct{}, 16)}
}

func (a *API) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	if strings.HasPrefix(r.URL.EscapedPath(), "/v1/episodes/") {
		a.reads.ServeHTTP(w, r)
		return
	}
	path := r.URL.EscapedPath()
	var names []string
	switch path {
	case "/v1/community/credentials":
		names = []string{"invite"}
	case "/v1/community/observations":
		names = []string{"idempotencyKey", "document"}
	case "/v1/community/votes":
		names = []string{"observationId", "value"}
	case "/v1/community/reports":
		names = []string{"observationId", "reason"}
	case "/v1/community/moderation":
		names = []string{"observationId", "action", "reason"}
	default:
		writeError(w, 404, "not found")
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		writeError(w, 405, "method not allowed")
		return
	}
	select {
	case a.slots <- struct{}{}:
		defer func() { <-a.slots }()
	default:
		writeError(w, 503, "busy")
		return
	}
	if !a.allow() {
		w.Header().Set("Retry-After", "60")
		writeError(w, 429, "request limit")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	var actor Actor
	if path != "/v1/community/credentials" {
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "Bearer ") || len(auth) > 256 {
			writeError(w, 401, "unauthorized")
			return
		}
		var err error
		actor, err = a.store.Authenticate(ctx, strings.TrimPrefix(auth, "Bearer "))
		if err != nil {
			storeError(w, err)
			return
		}
	}
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		writeError(w, 400, "content type must be application/json")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxDocumentBytes+4096))
	if err != nil {
		writeError(w, 400, "body too large or unreadable")
		return
	}
	fields, err := strictFields(body, names...)
	if err != nil {
		writeError(w, 400, "invalid JSON body")
		return
	}
	getString := func(name string) string { var s string; _ = json.Unmarshal(fields[name], &s); return s }
	switch path {
	case "/v1/community/credentials":
		credential, err := a.store.Redeem(ctx, getString("invite"))
		if err != nil {
			storeError(w, err)
			return
		}
		writeJSON(w, 201, credential)
	case "/v1/community/observations":
		id, replay, err := a.store.Submit(ctx, actor, getString("idempotencyKey"), fields["document"])
		if err != nil {
			storeError(w, err)
			return
		}
		status := 201
		if replay {
			status = 200
		}
		writeJSON(w, status, map[string]string{"observationId": id})
	case "/v1/community/votes":
		var value int
		if err := json.Unmarshal(fields["value"], &value); err != nil {
			writeError(w, 400, "invalid vote")
			return
		}
		if err := a.store.Vote(ctx, actor, getString("observationId"), value); err != nil {
			storeError(w, err)
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
	case "/v1/community/reports":
		if err := a.store.Report(ctx, actor, getString("observationId"), getString("reason")); err != nil {
			storeError(w, err)
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
	case "/v1/community/moderation":
		if err := a.store.Moderate(ctx, actor, getString("observationId"), getString("action"), getString("reason")); err != nil {
			storeError(w, err)
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
	}
}
func (a *API) allow() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	if now.Sub(a.window) >= time.Minute {
		a.window = now
		a.requests = 0
	}
	a.requests++
	return a.requests <= 120
}
func strictFields(data []byte, names ...string) (map[string]json.RawMessage, error) {
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("invalid UTF-8")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	tok, err := d.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, fmt.Errorf("expected object")
	}
	allowed := map[string]bool{}
	for _, name := range names {
		allowed[name] = true
	}
	result := map[string]json.RawMessage{}
	for d.More() {
		tok, err := d.Token()
		if err != nil {
			return nil, err
		}
		name, ok := tok.(string)
		if !ok || !allowed[name] {
			return nil, fmt.Errorf("unknown field")
		}
		if _, ok := result[name]; ok {
			return nil, fmt.Errorf("duplicate field")
		}
		var raw json.RawMessage
		if err := d.Decode(&raw); err != nil {
			return nil, err
		}
		result[name] = raw
	}
	if tok, err := d.Token(); err != nil || tok != json.Delim('}') {
		return nil, fmt.Errorf("invalid ending")
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, fmt.Errorf("trailing data")
	}
	if len(result) != len(names) {
		return nil, fmt.Errorf("missing field")
	}
	return result, nil
}
func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}
func storeError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrInvalid):
		writeError(w, 400, "invalid request")
	case errors.Is(err, ErrUnauthorized):
		writeError(w, 401, "unauthorized")
	case errors.Is(err, ErrForbidden):
		writeError(w, 403, "forbidden")
	case errors.Is(err, ErrNotFound):
		writeError(w, 404, "not found")
	case errors.Is(err, ErrConflict):
		writeError(w, 409, "idempotency conflict")
	case errors.Is(err, ErrLimited):
		w.Header().Set("Retry-After", "86400")
		writeError(w, 429, "daily limit")
	default:
		writeError(w, 503, "service unavailable")
	}
}
