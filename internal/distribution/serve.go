package distribution

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
)

type artifactHandler struct {
	root  string
	slots chan struct{}
}

func NewHandler(root string) http.Handler {
	return &artifactHandler{root: root, slots: make(chan struct{}, 8)}
}

func (h *artifactHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	default:
		http.Error(w, "too many artifact requests", http.StatusServiceUnavailable)
		return
	}
	if len(r.URL.Path) > 256 || r.URL.RawPath != "" || r.URL.RawQuery != "" || !validRelativeArtifact(strings.TrimPrefix(r.URL.Path, "/")) {
		http.NotFound(w, r)
		return
	}
	if err := ensureDirectory(h.root, false); err != nil {
		http.Error(w, "publication unavailable", http.StatusServiceUnavailable)
		return
	}
	var data []byte
	var err error
	immutable := false
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
	switch {
	case r.URL.Path == "/current.json":
		data, err = mirrorRead(h.root, "current.json", MaxMetadataBytes)
		if err == nil {
			var pointer Pointer
			err = strictJSON(data, &pointer)
			if err == nil {
				err = checkPointer(pointer)
			}
		}
	case len(parts) == 4 && parts[0] == "v1" && parts[1] == "episodes" && keyOK(parts[2]) && parts[3] == "segments":
		var pointer Pointer
		pointer, err = readPointer(h.root)
		if err == nil {
			var manifest Manifest
			manifest, _, err = readManifest(h.root, pointer)
			if err == nil {
				data, err = h.document(pointer.Snapshot, manifest, parts[2])
			}
		}
	case len(parts) >= 3 && parts[0] == "snapshots":
		immutable = true
		data, err = h.artifact(parts)
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			http.NotFound(w, r)
		} else {
			http.Error(w, "artifact unavailable", http.StatusServiceUnavailable)
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	etag := `"` + digest(data) + `"`
	w.Header().Set("ETag", etag)
	if immutable {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	if r.Method == http.MethodGet {
		_, _ = w.Write(data)
	}
}

func (h *artifactHandler) artifact(parts []string) ([]byte, error) {
	if !((len(parts) == 3 && (parts[2] == "manifest.json" || parts[2] == "changes.json")) || (len(parts) == 4 && parts[2] == "documents" && strings.HasSuffix(parts[3], ".json") && keyOK(strings.TrimSuffix(parts[3], ".json")))) {
		return nil, os.ErrNotExist
	}
	revision, hash, err := splitSnapshot(parts[1])
	if err != nil {
		return nil, os.ErrNotExist
	}
	data, err := mirrorRead(h.root, "snapshots/"+parts[1]+"/manifest.json", MaxMetadataBytes)
	if err != nil {
		return nil, err
	}
	pointer := Pointer{Format: Format, Revision: revision, Snapshot: parts[1], ManifestSHA256: hash, ManifestSize: int64(len(data))}
	if err := checkPointer(pointer); err != nil || digest(data) != hash {
		return nil, fmt.Errorf("manifest integrity check failed")
	}
	var manifest Manifest
	if err := strictJSON(data, &manifest); err != nil {
		return nil, err
	}
	if err := checkManifest(manifest, pointer); err != nil {
		return nil, err
	}
	if len(parts) == 4 {
		return h.document(parts[1], manifest, strings.TrimSuffix(parts[3], ".json"))
	}
	if parts[2] == "manifest.json" {
		return data, nil
	}
	changesBytes, err := mirrorRead(h.root, "snapshots/"+parts[1]+"/changes.json", MaxMetadataBytes)
	if err != nil || !matchesArtifact(changesBytes, manifest.ChangesSHA256, manifest.ChangesSize) {
		return nil, fmt.Errorf("changes integrity check failed")
	}
	var changes Changes
	if err := strictJSON(changesBytes, &changes); err != nil {
		return nil, err
	}
	return changesBytes, checkChanges(changes, manifest)
}

func (h *artifactHandler) document(snapshot string, manifest Manifest, key string) ([]byte, error) {
	index := sort.Search(len(manifest.Entries), func(i int) bool { return manifest.Entries[i].EpisodeKey >= key })
	if index == len(manifest.Entries) || manifest.Entries[index].EpisodeKey != key {
		return nil, os.ErrNotExist
	}
	entry := manifest.Entries[index]
	data, err := mirrorRead(h.root, "snapshots/"+snapshot+"/documents/"+key+".json", entry.Size)
	if err != nil {
		return nil, err
	}
	if !matchesArtifact(data, entry.SHA256, entry.Size) {
		return nil, fmt.Errorf("document integrity check failed")
	}
	return data, nil
}
