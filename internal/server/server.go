package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

const maxDocumentBytes = 1 << 20

type handler struct {
	documents map[string][]byte
}

// Load validates top-level .json files and returns an immutable, read-only snapshot.
// Any invalid annotation aborts loading; requests never access the filesystem.
func Load(dir string) (http.Handler, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open annotation directory: %w", err)
	}
	defer root.Close()
	listing, err := root.Open(".")
	if err != nil {
		return nil, fmt.Errorf("open annotation listing: %w", err)
	}
	defer listing.Close()
	entries, err := listing.ReadDir(-1)
	if err != nil {
		return nil, fmt.Errorf("read annotation directory: %w", err)
	}
	h := &handler{documents: make(map[string][]byte)}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return nil, fmt.Errorf("inspect %s: %w", entry.Name(), err)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%s: annotation must be a regular file, not a symlink or directory", entry.Name())
		}
		data, err := readAnnotation(root, entry.Name())
		if err != nil {
			return nil, fmt.Errorf("%s: %w", entry.Name(), err)
		}
		doc, err := parseDocument(data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", entry.Name(), err)
		}
		if _, exists := h.documents[doc.EpisodeKey]; exists {
			return nil, fmt.Errorf("%s: duplicate episodeKey %q", entry.Name(), doc.EpisodeKey)
		}
		body, err := json.Marshal(doc)
		if err != nil {
			return nil, fmt.Errorf("encode %s: %w", entry.Name(), err)
		}
		h.documents[doc.EpisodeKey] = append(body, '\n')
	}
	return h, nil
}

func readAnnotation(root *os.Root, name string) ([]byte, error) {
	// Root confines opens even if a local file is replaced between listing and open.
	file, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("annotation must be a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxDocumentBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxDocumentBytes {
		return nil, fmt.Errorf("annotation exceeds %d bytes", maxDocumentBytes)
	}
	return data, nil
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	const prefix = "/v0/episodes/"
	const suffix = "/segments"
	path := r.URL.EscapedPath()
	if !strings.HasPrefix(path, prefix) || !strings.HasSuffix(path, suffix) {
		http.NotFound(w, r)
		return
	}
	key := strings.TrimSuffix(strings.TrimPrefix(path, prefix), suffix)
	if !episodeKeyPattern.MatchString(key) {
		http.Error(w, "invalid episode key", http.StatusBadRequest)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body, exists := h.documents[key]
	if !exists {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}
