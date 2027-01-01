package distribution

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"time"
)

type MirrorOptions struct {
	Upstream   string
	Root       string
	Validate   Validator
	Client     *http.Client
	Attempts   int
	RetryDelay time.Duration
	Timeout    time.Duration
}

type upstreamBinding struct {
	Format   string `json:"format"`
	Upstream string `json:"upstream"`
}

// MirrorOnce activates only a complete verified generation. An upstream URL owns its cursor.
func MirrorOnce(ctx context.Context, options MirrorOptions) (Pointer, error) {
	var zero Pointer
	if options.Validate == nil {
		return zero, fmt.Errorf("document validator is required")
	}
	base, err := canonicalUpstream(options.Upstream)
	if err != nil {
		return zero, err
	}
	if options.Attempts == 0 {
		options.Attempts = 3
	}
	if options.Attempts < 1 || options.Attempts > 5 {
		return zero, fmt.Errorf("attempts must be in [1, 5]")
	}
	if options.RetryDelay == 0 {
		options.RetryDelay = 100 * time.Millisecond
	}
	if options.RetryDelay < 0 || options.RetryDelay > 10*time.Second {
		return zero, fmt.Errorf("retry delay must be in [0, 10s]")
	}
	if options.Timeout == 0 {
		options.Timeout = 10 * time.Minute
	}
	if options.Timeout < time.Millisecond || options.Timeout > time.Hour {
		return zero, fmt.Errorf("sync timeout must be in [1ms, 1h]")
	}
	ctx, cancel := context.WithTimeout(ctx, options.Timeout)
	defer cancel()
	unlock, err := lockRoot(options.Root)
	if err != nil {
		return zero, err
	}
	defer unlock()
	if err := mirrorBind(options.Root, base); err != nil {
		return zero, err
	}

	client := mirrorClient(options.Client)
	if options.Client == nil {
		defer client.CloseIdleConnections()
	}
	fetch := func(name string, limit int64, expectedHash string, expectedSize int64) ([]byte, error) {
		return fetchArtifact(ctx, client, base+"/"+name, limit, expectedHash, expectedSize, options.Attempts, options.RetryDelay)
	}
	pointerBytes, err := fetch("current.json", MaxMetadataBytes, "", -1)
	if err != nil {
		return zero, fmt.Errorf("fetch pointer: %w", err)
	}
	var next Pointer
	if err := strictJSON(pointerBytes, &next); err != nil {
		return zero, fmt.Errorf("pointer: %w", err)
	}
	if err := checkPointer(next); err != nil {
		return zero, err
	}

	previous, previousErr := readPointer(options.Root)
	if previousErr != nil && !errors.Is(previousErr, os.ErrNotExist) {
		return zero, fmt.Errorf("local pointer: %w", previousErr)
	}
	if previousErr == nil {
		if next.Revision < previous.Revision {
			return zero, fmt.Errorf("upstream revision rollback: %d < %d", next.Revision, previous.Revision)
		}
		if next.Revision == previous.Revision && next != previous {
			return zero, fmt.Errorf("conflicting pointer at revision %d", next.Revision)
		}
	}

	prefix := "snapshots/" + next.Snapshot + "/"
	manifestBytes, err := fetch(prefix+"manifest.json", MaxMetadataBytes, next.ManifestSHA256, next.ManifestSize)
	if err != nil {
		return zero, fmt.Errorf("fetch manifest: %w", err)
	}
	var manifest Manifest
	if err := strictJSON(manifestBytes, &manifest); err != nil {
		return zero, fmt.Errorf("manifest: %w", err)
	}
	if err := checkManifest(manifest, next); err != nil {
		return zero, err
	}
	changesBytes, err := fetch(prefix+"changes.json", MaxMetadataBytes, manifest.ChangesSHA256, manifest.ChangesSize)
	if err != nil {
		return zero, fmt.Errorf("fetch changes: %w", err)
	}
	var changes Changes
	if err := strictJSON(changesBytes, &changes); err != nil {
		return zero, fmt.Errorf("changes: %w", err)
	}
	if err := checkChanges(changes, manifest); err != nil {
		return zero, err
	}

	if previousErr == nil && next.Revision == previous.Revision+1 && manifest.Parent != previous.Snapshot {
		return zero, fmt.Errorf("conflicting parent at revision %d", next.Revision)
	}

	var local Manifest
	incremental := false
	if previousErr == nil && manifest.Parent == previous.Snapshot {
		local, _, err = readManifest(options.Root, previous)
		if err == nil {
			if err := verifyDelta(local, manifest, changes); err != nil {
				return zero, err
			}
			incremental = true
		}
	}
	// Missing local files permit recovery, but a known history conflict does not.
	docs := make(map[string][]byte, len(manifest.Entries))
	oldEntries := make(map[string]Entry, len(local.Entries))
	if incremental || (previousErr == nil && previous == next) {
		if !incremental {
			local, _, _ = readManifest(options.Root, previous)
		}
		for _, entry := range local.Entries {
			oldEntries[entry.EpisodeKey] = entry
		}
	}
	for _, entry := range manifest.Entries {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		var data []byte
		if old, ok := oldEntries[entry.EpisodeKey]; ok && old == entry {
			data, err = mirrorRead(options.Root, "snapshots/"+previous.Snapshot+"/documents/"+entry.EpisodeKey+".json", entry.Size)
			if err != nil || !matchesArtifact(data, entry.SHA256, entry.Size) {
				data = nil
			}
		}
		if data == nil {
			data, err = fetch(prefix+"documents/"+entry.EpisodeKey+".json", MaxDocumentBytes, entry.SHA256, entry.Size)
			if err != nil {
				return zero, fmt.Errorf("fetch document %s: %w", entry.EpisodeKey, err)
			}
		}
		key, err := options.Validate(data)
		if err != nil || key != entry.EpisodeKey {
			return zero, fmt.Errorf("invalid document %s: validator key %q: %v", entry.EpisodeKey, key, err)
		}
		docs[entry.EpisodeKey] = data
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if err := installGeneration(options.Root, next, manifestBytes, changesBytes, docs); err != nil {
		return zero, err
	}
	return next, nil
}

func canonicalUpstream(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u == nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" || u.RawPath != "" {
		return "", fmt.Errorf("upstream must be an absolute HTTP(S) URL without credentials, query, fragment, or escaped path")
	}
	if strings.Contains(u.Path, "//") || (u.Path != "" && u.Path != "/" && path.Clean(u.Path) != strings.TrimSuffix(u.Path, "/")) {
		return "", fmt.Errorf("upstream path must be canonical")
	}
	for _, component := range strings.Split(u.Path, "/") {
		for _, ch := range component {
			if !(ch >= 'a' && ch <= 'z') && !(ch >= 'A' && ch <= 'Z') && !(ch >= '0' && ch <= '9') && !strings.ContainsRune("-_.~", ch) {
				return "", fmt.Errorf("upstream path contains unsupported characters")
			}
		}
	}
	u.Host = strings.ToLower(u.Host)
	u.Path = strings.TrimSuffix(u.Path, "/")
	return u.String(), nil
}

func mirrorClient(input *http.Client) *http.Client {
	var client http.Client
	if input != nil {
		client = *input
	} else {
		client.Transport = &http.Transport{
			Proxy:                  nil,
			DialContext:            (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout:    10 * time.Second,
			ResponseHeaderTimeout:  10 * time.Second,
			MaxResponseHeaderBytes: 16 << 10,
			DisableCompression:     true,
			MaxIdleConns:           2,
			MaxIdleConnsPerHost:    2,
			IdleConnTimeout:        30 * time.Second,
		}
	}
	client.Jar = nil
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if client.Timeout <= 0 || client.Timeout > 15*time.Second {
		client.Timeout = 15 * time.Second
	}
	return &client
}

func fetchArtifact(ctx context.Context, client *http.Client, target string, limit int64, expectedHash string, expectedSize int64, attempts int, delay time.Duration) ([]byte, error) {
	var last error
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(delay * time.Duration(attempt))
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
		}
		data, retry, err := fetchOne(ctx, client, target, limit, expectedHash, expectedSize)
		if err == nil {
			return data, nil
		}
		last = err
		if !retry || ctx.Err() != nil {
			break
		}
	}
	return nil, last
}

func fetchOne(ctx context.Context, client *http.Client, target string, limit int64, expectedHash string, expectedSize int64) ([]byte, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Accept-Encoding", "identity")
	response, err := client.Do(req)
	if err != nil {
		return nil, true, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		retry := response.StatusCode == http.StatusNotFound || response.StatusCode == http.StatusGone || response.StatusCode == http.StatusTooManyRequests || response.StatusCode >= 500
		return nil, retry, fmt.Errorf("HTTP status %d", response.StatusCode)
	}
	if response.Header.Get("Content-Encoding") != "" && response.Header.Get("Content-Encoding") != "identity" {
		return nil, false, fmt.Errorf("encoded response is unsupported")
	}
	if response.ContentLength > limit {
		return nil, false, fmt.Errorf("artifact content length exceeds limit")
	}
	if expectedSize >= 0 && response.ContentLength >= 0 && response.ContentLength != expectedSize {
		return nil, true, fmt.Errorf("artifact content length differs from declared size")
	}
	readLimit := limit
	if expectedSize >= 0 && expectedSize < readLimit {
		readLimit = expectedSize
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, readLimit+1))
	if err != nil {
		return nil, true, err
	}
	if int64(len(data)) > readLimit {
		return nil, false, fmt.Errorf("artifact exceeds size limit")
	}
	if expectedSize >= 0 && !matchesArtifact(data, expectedHash, expectedSize) {
		return nil, true, fmt.Errorf("artifact size or SHA-256 mismatch")
	}
	return data, false, nil
}

func matchesArtifact(data []byte, expectedHash string, expectedSize int64) bool {
	sum := sha256.Sum256(data)
	return int64(len(data)) == expectedSize && hex.EncodeToString(sum[:]) == expectedHash
}

func verifyDelta(old, next Manifest, changes Changes) error {
	before := make(map[string]Entry, len(old.Entries))
	after := make(map[string]Entry, len(next.Entries))
	for _, entry := range old.Entries {
		before[entry.EpisodeKey] = entry
	}
	for _, entry := range next.Entries {
		after[entry.EpisodeKey] = entry
	}
	wantUpserts := make([]Entry, 0)
	wantDeletes := make([]string, 0)
	for _, entry := range next.Entries {
		if previous, ok := before[entry.EpisodeKey]; !ok || previous != entry {
			wantUpserts = append(wantUpserts, entry)
		}
	}
	for _, entry := range old.Entries {
		if _, ok := after[entry.EpisodeKey]; !ok {
			wantDeletes = append(wantDeletes, entry.EpisodeKey)
		}
	}
	if len(wantUpserts) != len(changes.Upserts) || len(wantDeletes) != len(changes.Deletes) {
		return fmt.Errorf("changes do not describe the parent-to-current transition")
	}
	for i := range wantUpserts {
		if wantUpserts[i] != changes.Upserts[i] {
			return fmt.Errorf("incorrect upsert in changes")
		}
	}
	for i := range wantDeletes {
		if wantDeletes[i] != changes.Deletes[i] {
			return fmt.Errorf("incorrect tombstone in changes")
		}
	}
	return nil
}

func mirrorBind(root, upstream string) error {
	data, err := mirrorRead(root, "upstream.json", MaxMetadataBytes)
	if err == nil {
		var binding upstreamBinding
		if err := strictJSON(data, &binding); err != nil {
			return fmt.Errorf("upstream binding: %w", err)
		}
		if binding.Format != "soundskip-distribution-v1" || binding.Upstream != upstream {
			return fmt.Errorf("mirror root belongs to a different upstream; use a fresh root")
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if _, err := readPointer(root); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("cannot bind a populated or malformed publication root")
	}
	binding, err := json.Marshal(upstreamBinding{Format: "soundskip-distribution-v1", Upstream: upstream})
	if err != nil {
		return err
	}
	return writeAtomic(root, "upstream.json", binding)
}

func mirrorRead(root, name string, limit int64) ([]byte, error) {
	if !validRelativeArtifact(name) {
		return nil, fmt.Errorf("invalid local artifact path")
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	parts := strings.Split(name, "/")
	for i := range parts {
		info, err := r.Lstat(strings.Join(parts[:i+1], "/"))
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 || (i < len(parts)-1 && !info.IsDir()) || (i == len(parts)-1 && !info.Mode().IsRegular()) {
			return nil, fmt.Errorf("artifact must use regular files and directories without symlinks")
		}
	}
	f, err := r.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, fmt.Errorf("artifact is not a bounded regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("artifact read exceeds size limit")
	}
	return data, nil
}

func validRelativeArtifact(name string) bool {
	if name == "" || strings.ContainsAny(name, "\\\x00") || path.IsAbs(name) || path.Clean(name) != name {
		return false
	}
	for _, component := range strings.Split(name, "/") {
		if component == "." || component == ".." || component == "" {
			return false
		}
	}
	return true
}
