package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"soundskip/server/internal/distribution"
	"soundskip/server/internal/v1"
)

func cliValidator(data []byte) (string, error) {
	var document struct {
		Version    int    `json:"version"`
		EpisodeKey string `json:"episodeKey"`
	}
	if err := json.Unmarshal(data, &document); err != nil || document.Version != 1 || len(document.EpisodeKey) != 64 {
		return "", fmt.Errorf("invalid fixture")
	}
	return document.EpisodeKey, nil
}

func TestPublishMirrorCommands(t *testing.T) {
	source, origin, mirror := t.TempDir(), t.TempDir(), t.TempDir()
	key := strings.Repeat("a", 64)
	document := []byte(fmt.Sprintf(`{"version":1,"episodeKey":%q,"segments":[]}`, key))
	if err := os.WriteFile(filepath.Join(source, key+".json"), document, 0600); err != nil {
		t.Fatal(err)
	}
	var output, stderr bytes.Buffer
	if err := run(context.Background(), []string{"publish", "-source", source, "-root", origin}, &output, &stderr, v1.Validate); err != nil {
		t.Fatal(err)
	}
	var want distribution.Pointer
	if err := json.Unmarshal(output.Bytes(), &want); err != nil || want.Revision != 1 {
		t.Fatalf("publish output %q: %v", output.String(), err)
	}
	server := httptest.NewServer(distribution.NewHandler(origin))
	defer server.Close()
	output.Reset()
	if err := run(context.Background(), []string{"mirror", "-upstream", server.URL, "-root", mirror}, &output, &stderr, v1.Validate); err != nil {
		t.Fatal(err)
	}
	var got distribution.Pointer
	if err := json.Unmarshal(output.Bytes(), &got); err != nil || got != want {
		t.Fatalf("mirror output %q: %v", output.String(), err)
	}
}

func TestProductionValidatorRejectsInvalidSource(t *testing.T) {
	source, root := t.TempDir(), t.TempDir()
	key := strings.Repeat("a", 64)
	document := []byte(fmt.Sprintf(`{"version":1,"episodeKey":%q,"segments":[],"unexpected":true}`, key))
	if err := os.WriteFile(filepath.Join(source, key+".json"), document, 0600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := run(context.Background(), []string{"publish", "-source", source, "-root", root}, &output, &output, v1.Validate); err == nil {
		t.Fatal("production validator accepted an invalid annotation")
	}
	if _, err := os.Stat(filepath.Join(root, "current.json")); !os.IsNotExist(err) {
		t.Fatal("invalid annotation was activated", err)
	}
}

func TestCommandInputAndMissingValidator(t *testing.T) {
	for _, args := range [][]string{
		nil,
		{"bogus"},
		{"publish"},
		{"publish", "-source", "unused", "-root", "unused", "-source-lock-wait", "-1s"},
		{"publish", "-source", "unused", "-root", "unused", "-source-lock-wait", "6m"},
		{"mirror"},
		{"serve"},
		{"mirror", "-root", "unused", "-upstream", "http://localhost", "-interval", "-1s"},
		{"mirror", "-root", "unused", "-upstream", "http://localhost", "-attempts", "6"},
		{"mirror", "-root", "unused", "-upstream", "http://localhost", "-timeout", "0"},
		{"mirror", "-root", "unused", "-upstream", "http://localhost", "-addr", "127.0.0.1:0"},
		{"publish", "-root", "unused", "-source", "unused"},
		{"mirror", "-root", "unused", "-upstream", "http://localhost"},
	} {
		var output bytes.Buffer
		if err := run(context.Background(), args, &output, &output, nil); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
}

func TestRecurringMirrorStopsOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var output bytes.Buffer
	if err := run(ctx, []string{"mirror", "-root", t.TempDir(), "-upstream", "http://127.0.0.1:1", "-interval", "1s"}, &output, &output, cliValidator); err != nil {
		t.Fatal(err)
	}
}

func TestServeStopsOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var output bytes.Buffer
	if err := run(ctx, []string{"serve", "-root", t.TempDir(), "-addr", "127.0.0.1:0"}, &output, &output, nil); err != nil {
		t.Fatal(err)
	}
}

func seedPublication(t *testing.T, root string) (string, []byte) {
	t.Helper()
	source := t.TempDir()
	key := strings.Repeat("a", 64)
	document := []byte(fmt.Sprintf(`{"version":1,"episodeKey":%q,"segments":[]}`, key))
	if err := os.WriteFile(filepath.Join(source, key+".json"), document, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := distribution.Publish(source, root, v1.Validate); err != nil {
		t.Fatal(err)
	}
	return key, document
}

func mirrorListener(t *testing.T) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	return listener
}

func awaitMirrorStop(t *testing.T, result <-chan error) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(2 * time.Second):
		t.Fatal("mirror and HTTP server did not stop")
		return nil
	}
}

func TestMirrorServesWhileUpstreamBlocked(t *testing.T) {
	for _, seeded := range []bool{false, true} {
		t.Run(fmt.Sprint(seeded), func(t *testing.T) {
			root := t.TempDir()
			key := strings.Repeat("a", 64)
			origin := t.TempDir()
			var expected []byte
			if seeded {
				key, expected = seedPublication(t, origin)
			}
			var blocked atomic.Bool
			entered := make(chan struct{}, 1)
			handler := distribution.NewHandler(origin)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !blocked.Load() {
					handler.ServeHTTP(w, r)
					return
				}
				select {
				case entered <- struct{}{}:
				default:
				}
				<-r.Context().Done()
			}))
			defer upstream.Close()
			if seeded {
				if _, err := distribution.MirrorOnce(context.Background(), distribution.MirrorOptions{
					Root: root, Upstream: upstream.URL, Validate: v1.Validate, Attempts: 1, Timeout: time.Second,
				}); err != nil {
					t.Fatal(err)
				}
			}
			blocked.Store(true)
			listener := mirrorListener(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			result := make(chan error, 1)
			go func() {
				result <- mirrorAndServe(ctx, distribution.MirrorOptions{
					Root: root, Upstream: upstream.URL, Validate: v1.Validate, Attempts: 1, Timeout: time.Minute,
				}, time.Second, listener, io.Discard, io.Discard)
			}()
			select {
			case <-entered:
			case <-time.After(2 * time.Second):
				t.Fatal("upstream was not contacted")
			}
			client := &http.Client{Timeout: time.Second}
			response, err := client.Get("http://" + listener.Addr().String() + "/v1/episodes/" + key + "/segments")
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(response.Body)
			response.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			if seeded {
				if response.StatusCode != 200 || !bytes.Equal(body, expected) {
					t.Fatalf("persisted response: %d %s", response.StatusCode, body)
				}
			} else if response.StatusCode != 404 {
				t.Fatalf("uninitialized status: %d", response.StatusCode)
			}
			cancel()
			if err := awaitMirrorStop(t, result); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestMirrorServeSynchronizesAndRestartsOffline(t *testing.T) {
	origin, root := t.TempDir(), t.TempDir()
	key, expected := seedPublication(t, origin)
	upstream := httptest.NewServer(distribution.NewHandler(origin))
	defer upstream.Close()
	for attempt := 0; attempt < 2; attempt++ {
		listener := mirrorListener(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		result := make(chan error, 1)
		go func() {
			result <- mirrorAndServe(ctx, distribution.MirrorOptions{
				Root: root, Upstream: upstream.URL, Validate: v1.Validate, Attempts: 1, Timeout: time.Second,
			}, time.Second, listener, io.Discard, io.Discard)
		}()
		client := &http.Client{Timeout: time.Second}
		deadline := time.Now().Add(2 * time.Second)
		for {
			response, err := client.Get("http://" + listener.Addr().String() + "/v1/episodes/" + key + "/segments")
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(response.Body)
			response.Body.Close()
			if err == nil && response.StatusCode == 200 && bytes.Equal(body, expected) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("mirror response: %d %s %v", response.StatusCode, body, err)
			}
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
		if err := awaitMirrorStop(t, result); err != nil {
			t.Fatal(err)
		}
		upstream.Close()
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("output closed") }

func TestMirrorOutputFailureStopsHTTP(t *testing.T) {
	origin := t.TempDir()
	seedPublication(t, origin)
	upstream := httptest.NewServer(distribution.NewHandler(origin))
	defer upstream.Close()
	listener := mirrorListener(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := mirrorAndServe(ctx, distribution.MirrorOptions{
		Root: t.TempDir(), Upstream: upstream.URL, Validate: v1.Validate, Attempts: 1, Timeout: time.Second,
	}, time.Second, listener, failingWriter{}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "output closed") {
		t.Fatalf("output failure: %v", err)
	}
	if connection, err := net.DialTimeout("tcp", listener.Addr().String(), time.Second); err == nil {
		connection.Close()
		t.Fatal("HTTP listener remained open")
	}
}

func TestMirrorListenFailure(t *testing.T) {
	listener := mirrorListener(t)
	var output bytes.Buffer
	err := run(context.Background(), []string{
		"mirror", "-upstream", "http://127.0.0.1:1", "-root", t.TempDir(),
		"-interval", "1s", "-addr", listener.Addr().String(),
	}, &output, &output, v1.Validate)
	var operation *net.OpError
	if !errors.As(err, &operation) || operation.Op != "listen" {
		t.Fatalf("listen failure: %v", err)
	}
	if output.Len() != 0 {
		t.Fatalf("synchronization started despite listen failure: %s", output.String())
	}
}

func TestMirrorServerFailureCancelsSync(t *testing.T) {
	listener := mirrorListener(t)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	root := t.TempDir()
	result := make(chan error, 1)
	go func() {
		result <- mirrorAndServe(ctx, distribution.MirrorOptions{
			Root: root, Upstream: "http://127.0.0.1:1", Validate: v1.Validate, Attempts: 1, Timeout: time.Minute,
		}, time.Second, listener, io.Discard, io.Discard)
	}()
	if err := awaitMirrorStop(t, result); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("server failure: %v", err)
	}
}
