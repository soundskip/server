package identity

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIdentityVector(t *testing.T) {
	keys, err := Derive("guid", "550e8400-e29b-41d4-a716-446655440000", "ep-1")
	if err != nil {
		t.Fatal(err)
	}
	if keys.PodcastKey != "afb1442c28eb9c47bf841d58529be175f189b075c691b84b60325fb9e63839b4" || keys.EpisodeKey != "0d8bc7f01150e89917e8e0e4de6cc4b425cf8780e0aa27a6866a5d8eeee0ca56" {
		t.Fatalf("%+v", keys)
	}
	path := filepath.Join(t.TempDir(), "synthetic")
	if err := os.WriteFile(path, []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	digest, err := Rendition(path)
	if err != nil || digest != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatal(digest, err)
	}
}
func TestRenditionFileBytes(t *testing.T) {
	for name, data := range map[string][]byte{
		"empty":  {},
		"binary": {0, 255, 128, 1, 0},
		"large":  bytes.Repeat([]byte{0, 255, 128, 1}, 32769),
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "synthetic")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256(data)
			want := hex.EncodeToString(sum[:])
			if got, err := Rendition(path); err != nil || got != want {
				t.Fatalf("Rendition() = %q, %v; want %q, nil", got, err, want)
			}
		})
	}
}

func TestRenditionRejectsMissingFileAndDirectory(t *testing.T) {
	dir := t.TempDir()
	if id, err := Rendition(filepath.Join(dir, "missing")); !errors.Is(err, os.ErrNotExist) || id != "" {
		t.Fatalf("missing file: Rendition() = %q, %v", id, err)
	}
	if id, err := Rendition(dir); err == nil || !strings.Contains(err.Error(), "regular local file") || id != "" {
		t.Fatalf("directory: Rendition() = %q, %v", id, err)
	}
}

func TestRenditionSymlinks(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "synthetic")
	if err := os.WriteFile(path, []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(path, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	want, err := Rendition(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Rendition(link); err != nil || got != want {
		t.Fatalf("regular symlink: Rendition() = %q, %v; want %q, nil", got, err, want)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if id, err := Rendition(link); err == nil || !strings.Contains(err.Error(), "regular local file") || id != "" {
		t.Fatalf("directory symlink: Rendition() = %q, %v", id, err)
	}
}

type growingReader struct {
	read int
}

func (r *growingReader) Read(p []byte) (int, error) {
	clear(p)
	r.read += len(p)
	return len(p), nil
}

func TestRenditionStreamBound(t *testing.T) {
	for _, length := range []int64{0, 1, 65536, 65537} {
		r := &growingReader{}
		if id, err := hashRenditionStream(r, length); err == nil || !strings.Contains(err.Error(), "length changed") || id != "" {
			t.Fatalf("growth: got %q, %v", id, err)
		}
		if int64(r.read) != length+1 {
			t.Fatalf("read %d bytes; want %d", r.read, length+1)
		}
	}
	if id, err := hashRenditionStream(strings.NewReader("ab"), 3); err == nil || !strings.Contains(err.Error(), "length changed") || id != "" {
		t.Fatalf("truncation: got %q, %v", id, err)
	}
}

type failingReader struct {
	err error
}

func (r failingReader) Read([]byte) (int, error) { return 0, r.err }

func TestRenditionStreamReadErrors(t *testing.T) {
	want := errors.New("read failed")
	for _, r := range []io.Reader{
		failingReader{want},
		io.MultiReader(strings.NewReader("abc"), failingReader{want}),
	} {
		if id, err := hashRenditionStream(r, 3); !errors.Is(err, want) || id != "" {
			t.Fatalf("got %q, %v; want empty digest and %v", id, err, want)
		}
	}
}

func TestIdentityExactBytes(t *testing.T) {
	base, _ := Derive("feed", "https://example.test/feed", "ep")
	for _, s := range []string{"https://example.test/feed ", "HTTPS://example.test/feed"} {
		other, err := Derive("feed", s, "ep")
		if err != nil || other == base {
			t.Fatal("normalized input")
		}
	}
	for _, s := range []string{"", "x\x00y", string([]byte{255}), strings.Repeat("a", 4097)} {
		if _, err := Derive("guid", s, "ep"); err == nil {
			t.Fatalf("accepted %q", s)
		}
	}
	if _, err := Derive("other", "p", "e"); err == nil {
		t.Fatal("accepted kind")
	}
}
