package identity

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"
)

type Keys struct {
	PodcastKey  string `json:"podcastKey"`
	EpisodeKey  string `json:"episodeKey"`
	RenditionID string `json:"renditionId,omitempty"`
}

func Derive(kind, podcast, guid string) (Keys, error) {
	var out Keys
	if kind != "guid" && kind != "feed" {
		return out, fmt.Errorf("kind must be guid or feed")
	}
	for _, s := range []string{podcast, guid} {
		if s == "" || len(s) > 4096 || !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
			return out, fmt.Errorf("identifiers must be nonempty UTF-8, at most 4096 bytes, without NUL")
		}
	}
	out.PodcastKey = digest("soundskip:podcast:1\x00" + kind + "\x00" + podcast)
	out.EpisodeKey = digest("soundskip:episode:1\x00" + out.PodcastKey + "\x00" + guid)
	return out, nil
}

// Rendition hashes a regular local file, reading at most its initial length plus
// one byte and rejecting observed length changes. Keep the path and contents
// stable while hashing; same-length edits may go undetected.
func Rendition(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("audio must be a regular local file")
	}
	initialLength := info.Size()
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("audio must be a regular local file")
	}
	if info.Size() != initialLength {
		return "", fmt.Errorf("file length changed while hashing")
	}
	id, err := hashRenditionStream(f, initialLength)
	if err != nil {
		return "", err
	}
	info, err = f.Stat()
	if err != nil {
		return "", err
	}
	if info.Size() != initialLength {
		return "", fmt.Errorf("file length changed while hashing")
	}
	return id, nil
}

func hashRenditionStream(r io.Reader, initialLength int64) (string, error) {
	h := sha256.New()
	if _, err := io.CopyN(h, r, initialLength); err != nil {
		if err == io.EOF {
			return "", fmt.Errorf("file length changed while hashing")
		}
		return "", err
	}
	var extra [1]byte
	if _, err := io.ReadFull(r, extra[:]); err != io.EOF {
		if err == nil {
			return "", fmt.Errorf("file length changed while hashing")
		}
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
func digest(s string) string { sum := sha256.Sum256([]byte(s)); return hex.EncodeToString(sum[:]) }
