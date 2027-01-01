//go:build unix

package upload

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestFIFORejectedBeforeOpen(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "current.json")
	if err := syscall.Mkfifo(file, 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := readLocal(root, "current.json", MetadataLimit); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("accepted FIFO")
		}
	case <-time.After(time.Second):
		// Unblock a regressed implementation so the test leaves no held reader.
		fd, err := syscall.Open(file, syscall.O_WRONLY|syscall.O_NONBLOCK, 0)
		if err == nil {
			syscall.Close(fd)
		}
		t.Fatal("FIFO open blocked")
	}
}

func TestNonregularPublicationPaths(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "directory"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := readLocal(root, "directory", MetadataLimit); err == nil {
		t.Fatal("accepted directory file")
	}
	if err := os.WriteFile(filepath.Join(root, "file"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readLocal(root, "file/current.json", MetadataLimit); err == nil {
		t.Fatal("accepted regular intermediate path")
	}
}
