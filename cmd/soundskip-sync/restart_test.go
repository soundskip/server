//go:build linux || darwin

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"soundskip/server/internal/distribution"
	"soundskip/server/internal/v1"
)

func TestMirrorCrashProcess(t *testing.T) {
	if os.Getenv("SOUNDSKIP_TEST_MIRROR_PROCESS") != "1" {
		return
	}
	os.Args = append([]string{"soundskip-sync"}, os.Args[3:]...)
	main()
	os.Exit(0)
}

func startMirrorProcess(t *testing.T, args []string) (*exec.Cmd, <-chan struct{}) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	log, err := os.CreateTemp(t.TempDir(), "mirror-log-")
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(executable, append([]string{"-test.run=^TestMirrorCrashProcess$", "--"}, args...)...)
	command.Env = append(os.Environ(), "SOUNDSKIP_TEST_MIRROR_PROCESS=1")
	command.Stdout, command.Stderr = log, log
	if err := command.Start(); err != nil {
		log.Close()
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		_ = command.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		_ = command.Process.Signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			_ = command.Process.Kill()
			<-done
		}
		_ = log.Close()
		if t.Failed() {
			data, _ := os.ReadFile(log.Name())
			t.Logf("mirror subprocess: %s", data)
		}
	})
	return command, done
}

func awaitPlayback(t *testing.T, base, key string, status int) {
	t.Helper()
	client := &http.Client{Timeout: time.Second}
	deadline := time.Now().Add(5 * time.Second)
	for {
		response, err := client.Get(base + "/v1/episodes/" + key + "/segments")
		got := 0
		if err == nil {
			got = response.StatusCode
			_, _ = io.Copy(io.Discard, response.Body)
			response.Body.Close()
		}
		if got == status {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("playback status = %d, want %d: %v", got, status, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestMirrorKillRestartReceivesWithdrawal(t *testing.T) {
	source, origin, root := t.TempDir(), t.TempDir(), t.TempDir()
	key := strings.Repeat("a", 64)
	name := filepath.Join(source, key+".json")
	if err := os.WriteFile(name, []byte(fmt.Sprintf(`{"version":1,"episodeKey":%q,"segments":[]}`, key)), 0600); err != nil {
		t.Fatal(err)
	}
	first, err := distribution.Publish(source, origin, v1.Validate)
	if err != nil {
		t.Fatal(err)
	}
	var blocked atomic.Bool
	entered := make(chan struct{}, 1)
	handler := distribution.NewHandler(origin)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/current.json" && blocked.Load() {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(upstream.Close)
	listener := mirrorListener(t)
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	args := []string{"mirror", "-upstream", upstream.URL, "-root", root, "-interval", "1s", "-timeout", "1m", "-attempts", "1", "-addr", address}
	process, done := startMirrorProcess(t, args)
	awaitPlayback(t, "http://"+address, key, http.StatusOK)
	blocked.Store(true)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("mirror did not enter its next fetch")
	}
	if _, err := distribution.MirrorOnce(context.Background(), distribution.MirrorOptions{
		Root: root, Upstream: upstream.URL, Validate: v1.Validate, Attempts: 1, Timeout: time.Second,
	}); err == nil || !strings.Contains(err.Error(), "publication lock") {
		t.Fatalf("live mirror did not exclude another process: %v", err)
	}
	if err := process.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("killed mirror did not exit")
	}
	if status, ok := process.ProcessState.Sys().(syscall.WaitStatus); !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
		t.Fatalf("mirror was not killed by SIGKILL: %v", process.ProcessState)
	}
	blocked.Store(false)
	if err := os.Remove(name); err != nil {
		t.Fatal(err)
	}
	withdrawn, err := distribution.Publish(source, origin, v1.Validate)
	if err != nil || withdrawn.Revision != first.Revision+1 {
		t.Fatalf("publish withdrawal: %#v %v", withdrawn, err)
	}
	_, restarted := startMirrorProcess(t, args)
	awaitPlayback(t, "http://"+address, key, http.StatusNotFound)
	data, err := os.ReadFile(filepath.Join(root, "current.json"))
	var active distribution.Pointer
	if err != nil || json.Unmarshal(data, &active) != nil || active != withdrawn {
		t.Fatalf("mirror did not activate withdrawal: %s %v", data, err)
	}
	select {
	case <-restarted:
		t.Fatal("restarted mirror exited unexpectedly")
	default:
	}
}
