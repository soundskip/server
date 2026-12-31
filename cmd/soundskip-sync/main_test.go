package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
		{"mirror"},
		{"serve"},
		{"mirror", "-root", "unused", "-upstream", "http://localhost", "-interval", "-1s"},
		{"mirror", "-root", "unused", "-upstream", "http://localhost", "-attempts", "6"},
		{"mirror", "-root", "unused", "-upstream", "http://localhost", "-timeout", "0"},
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
