package community

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"soundskip/server/internal/v1"
)

var keyPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

const maxDocumentBytes = 1 << 20

type Publisher struct{ root *os.Root }

func NewPublisher(dir string) (*Publisher, error) {
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	dir = absolute
	if err := os.MkdirAll(dir, 0750); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return &Publisher{root: root}, nil
}
func (p *Publisher) Close() error { return p.root.Close() }

func (p *Publisher) withLock(action func() error) (result error) {
	if err := p.root.Mkdir(".soundskip-publish.lock", 0700); err != nil {
		return fmt.Errorf("publication directory locked or unavailable: %w", err)
	}
	defer func() {
		if err := p.root.Remove(".soundskip-publish.lock"); result == nil {
			result = err
		}
	}()
	return action()
}

func (p *Publisher) Write(key string, data []byte) error {
	return p.withLock(func() error { return p.writeLocked(key, data) })
}

func (p *Publisher) writeLocked(key string, data []byte) error {
	if !keyPattern.MatchString(key) {
		return fmt.Errorf("invalid publication key")
	}
	if data == nil {
		if err := p.root.Remove(key + ".json"); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return p.sync()
	}
	if len(data) > maxDocumentBytes {
		return fmt.Errorf("publication too large")
	}
	actual, err := v1.Validate(data)
	if err != nil {
		return err
	}
	if actual != key {
		return fmt.Errorf("publication key mismatch")
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	temp := ".publish-" + hex.EncodeToString(nonce[:])
	file, err := p.root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0640)
	if err != nil {
		return err
	}
	defer p.root.Remove(temp)
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Rename(filepath.Join(p.root.Name(), temp), filepath.Join(p.root.Name(), key+".json")); err != nil {
		return err
	}
	return p.sync()
}
func (p *Publisher) managedKeys() ([]string, error) {
	dir, err := p.root.Open(".")
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	var keys []string
	for _, entry := range entries {
		key, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !keyPattern.MatchString(key) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("managed publication is not a regular file: %s", entry.Name())
		}
		keys = append(keys, key)
	}
	return keys, nil
}

func (p *Publisher) sync() error {
	f, err := p.root.Open(".")
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func (p *Publisher) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// Retractions must not leave a previously accepted skip fresh in intermediary caches.
	w.Header().Set("Cache-Control", "no-store")
	const prefix = "/v1/episodes/"
	const suffix = "/segments"
	path := r.URL.EscapedPath()
	if !strings.HasPrefix(path, prefix) || !strings.HasSuffix(path, suffix) {
		http.NotFound(w, r)
		return
	}
	key := strings.TrimSuffix(strings.TrimPrefix(path, prefix), suffix)
	if !keyPattern.MatchString(key) {
		http.Error(w, "invalid episode key", 400)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		http.Error(w, "method not allowed", 405)
		return
	}
	info, err := p.root.Lstat(key + ".json")
	if errors.Is(err, os.ErrNotExist) {
		http.NotFound(w, r)
		return
	}
	if err != nil || !info.Mode().IsRegular() {
		http.Error(w, "publication unavailable", 503)
		return
	}
	file, err := p.root.Open(key + ".json")
	if err != nil {
		http.Error(w, "publication unavailable", 503)
		return
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		http.Error(w, "publication unavailable", 503)
		return
	}
	data, err := io.ReadAll(io.LimitReader(file, maxDocumentBytes+1))
	if err != nil || len(data) > maxDocumentBytes {
		http.Error(w, "publication unavailable", 503)
		return
	}
	actual, err := v1.Validate(data)
	if err != nil || actual != key {
		http.Error(w, "publication unavailable", 503)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(200)
	_, _ = w.Write(data)
}

type PublicationQueue interface {
	PublishOne(context.Context, *Publisher) (bool, error)
}

func RunPublisher(ctx context.Context, queue PublicationQueue, publisher *Publisher, onError func(error)) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		attempt, cancel := context.WithTimeout(ctx, 30*time.Second)
		worked, err := queue.PublishOne(attempt, publisher)
		cancel()
		if err != nil && ctx.Err() == nil && onError != nil {
			onError(err)
		}
		if worked && err == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
