package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"soundskip/server/internal/distribution"
	"soundskip/server/internal/v1"
)

func TestPublishCommandOnlineCapture(t *testing.T) {
	source, root := t.TempDir(), t.TempDir()
	lock := filepath.Join(source, ".soundskip-publish.lock")
	if err := os.Mkdir(lock, 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var output bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, []string{"publish", "-source", source, "-root", root}, &output, io.Discard, v1.Validate)
	}()
	select {
	case err := <-done:
		t.Fatal("default capture did not wait for online writer", err)
	case <-time.After(30 * time.Millisecond):
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	var pointer distribution.Pointer
	if err := json.Unmarshal(output.Bytes(), &pointer); err != nil || pointer.Revision != 1 {
		t.Fatal("capture output", output.String(), err)
	}
}

func TestPublishCommandWaitControls(t *testing.T) {
	for _, mode := range []string{"immediate", "timeout", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			source, root := t.TempDir(), t.TempDir()
			lock := filepath.Join(source, ".soundskip-publish.lock")
			if err := os.Mkdir(lock, 0700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			args := []string{"publish", "-source", source, "-root", root}
			switch mode {
			case "immediate":
				args = append(args, "-source-lock-wait", "0")
			case "timeout":
				args = append(args, "-source-lock-wait", "20ms")
			case "cancel":
				cancel()
			}
			var output bytes.Buffer
			err := run(ctx, args, &output, io.Discard, v1.Validate)
			if err == nil || output.Len() != 0 {
				t.Fatal("failed capture succeeded or printed pointer", err, output.String())
			}
			if mode == "timeout" && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("timeout error", err)
			}
			if mode == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatal("cancellation error", err)
			}
			if _, err := os.Lstat(lock); err != nil {
				t.Fatal("removed writer lock", err)
			}
		})
	}
}
