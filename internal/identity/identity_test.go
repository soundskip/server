package identity

import (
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
