package distribution

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Publish captures cooperating flat-directory writers under .soundskip-publish.lock.
func Publish(source, root string, validate Validator) (Pointer, error) {
	return PublishContext(context.Background(), source, root, validate, 0)
}

// PublishContext waits up to sourceLockWait (0..5m) for a busy source lock only.
// A zero wait preserves Publish's immediate failure; cancellation stops waiting.
func PublishContext(ctx context.Context, source, root string, validate Validator, sourceLockWait time.Duration) (Pointer, error) {
	var zero Pointer
	if sourceLockWait < 0 || sourceLockWait > 5*time.Minute {
		return zero, fmt.Errorf("source lock wait must be between zero and five minutes")
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if validate == nil || source == "" || root == "" {
		return zero, fmt.Errorf("source, publication root, and validator are required")
	}
	sourceAbs, err := filepath.Abs(source)
	if err != nil {
		return zero, err
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return zero, err
	}
	separator := string(filepath.Separator)
	if sourceAbs == rootAbs || strings.HasPrefix(rootAbs, strings.TrimSuffix(sourceAbs, separator)+separator) || strings.HasPrefix(sourceAbs, strings.TrimSuffix(rootAbs, separator)+separator) {
		return zero, fmt.Errorf("source and publication directories must be disjoint")
	}
	if err := ensureDirectory(source, false); err != nil {
		return zero, err
	}
	unlock, err := lockRoot(root)
	if err != nil {
		return zero, err
	}
	defer unlock()
	if _, err := os.Lstat(filepath.Join(root, "upstream.json")); err == nil || !errors.Is(err, os.ErrNotExist) {
		return zero, fmt.Errorf("cannot publish into a mirror-bound root")
	}
	sourceLock := filepath.Join(source, ".soundskip-publish.lock")
	if err := acquireSourceLock(ctx, sourceLock, sourceLockWait); err != nil {
		return zero, err
	}
	defer os.Remove(sourceLock)
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	entries, docs, err := captureSource(source, validate)
	if err != nil {
		return zero, err
	}

	previous, err := readPointer(root)
	hasPrevious := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return zero, err
	}
	old := Manifest{Entries: make([]Entry, 0)}
	if hasPrevious {
		old, _, err = readManifest(root, previous)
		if err != nil {
			return zero, err
		}
	}
	changes := Changes{Format: Format, Revision: 1, Upserts: make([]Entry, 0), Deletes: make([]string, 0)}
	if hasPrevious {
		changes.Revision = previous.Revision + 1
		changes.Parent = previous.Snapshot
	}
	before := make(map[string]Entry, len(old.Entries))
	after := make(map[string]Entry, len(entries))
	for _, entry := range old.Entries {
		before[entry.EpisodeKey] = entry
	}
	for _, entry := range entries {
		after[entry.EpisodeKey] = entry
		if prior, ok := before[entry.EpisodeKey]; !ok || prior != entry {
			changes.Upserts = append(changes.Upserts, entry)
		}
	}
	for _, entry := range old.Entries {
		if _, ok := after[entry.EpisodeKey]; !ok {
			changes.Deletes = append(changes.Deletes, entry.EpisodeKey)
		}
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if hasPrevious && len(changes.Upserts) == 0 && len(changes.Deletes) == 0 {
		manifestBytes, err := mirrorRead(root, "snapshots/"+previous.Snapshot+"/manifest.json", MaxMetadataBytes)
		if err != nil {
			return zero, err
		}
		changesBytes, err := mirrorRead(root, "snapshots/"+previous.Snapshot+"/changes.json", MaxMetadataBytes)
		if err != nil {
			return zero, err
		}
		return previous, installGeneration(root, previous, manifestBytes, changesBytes, docs)
	}
	if changes.Revision > MaxRevision {
		return zero, fmt.Errorf("revision limit reached")
	}
	changesBytes, err := json.Marshal(changes)
	if err != nil {
		return zero, err
	}
	changesBytes = append(changesBytes, '\n')
	manifest := Manifest{
		Format: Format, Revision: changes.Revision, Parent: changes.Parent, Entries: entries,
		ChangesSHA256: digest(changesBytes), ChangesSize: int64(len(changesBytes)),
	}
	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		return zero, err
	}
	manifestBytes = append(manifestBytes, '\n')
	pointer := Pointer{
		Format: Format, Revision: manifest.Revision, ManifestSHA256: digest(manifestBytes), ManifestSize: int64(len(manifestBytes)),
	}
	pointer.Snapshot = strconv.FormatUint(pointer.Revision, 10) + "-" + pointer.ManifestSHA256
	if err := installGeneration(root, pointer, manifestBytes, changesBytes, docs); err != nil {
		return zero, err
	}
	return pointer, nil
}

func sourceKeys(source string) ([]string, error) {
	r, err := os.OpenRoot(source)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	directory, err := r.Open(".")
	if err != nil {
		return nil, err
	}
	defer directory.Close()
	keys := make([]string, 0)
	for {
		batch, err := directory.ReadDir(128)
		for _, file := range batch {
			if file.Name() == ".soundskip-publish.lock" {
				continue
			}
			if len(keys) >= MaxEntries {
				return nil, fmt.Errorf("source directory exceeds entry limit")
			}
			key := strings.TrimSuffix(file.Name(), ".json")
			if !strings.HasSuffix(file.Name(), ".json") || !keyOK(key) || !file.Type().IsRegular() {
				return nil, fmt.Errorf("source must contain only regular KEY.json files: %s", file.Name())
			}
			keys = append(keys, key)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	sort.Strings(keys)
	return keys, nil
}

func captureSource(source string, validate Validator) ([]Entry, map[string][]byte, error) {
	keys, err := sourceKeys(source)
	if err != nil {
		return nil, nil, err
	}
	entries := make([]Entry, 0, len(keys))
	docs := make(map[string][]byte, len(keys))
	var total int64
	for _, key := range keys {
		data, err := mirrorRead(source, key+".json", MaxDocumentBytes)
		if err != nil {
			return nil, nil, err
		}
		validated, err := validate(data)
		if err != nil || validated != key {
			return nil, nil, fmt.Errorf("invalid source document %s: validator key %q: %v", key, validated, err)
		}
		total += int64(len(data))
		if total > MaxSnapshotBytes {
			return nil, nil, fmt.Errorf("source exceeds snapshot byte limit")
		}
		entries = append(entries, Entry{EpisodeKey: key, SHA256: digest(data), Size: int64(len(data))})
		docs[key] = data
	}
	if err := checkEntries(entries); err != nil {
		return nil, nil, err
	}
	verifiedKeys, err := sourceKeys(source)
	if err != nil || len(verifiedKeys) != len(keys) {
		return nil, nil, fmt.Errorf("source changed during capture")
	}
	for i, key := range verifiedKeys {
		if key != keys[i] {
			return nil, nil, fmt.Errorf("source file set changed during capture")
		}
		data, err := mirrorRead(source, key+".json", MaxDocumentBytes)
		if err != nil || !matchesArtifact(data, entries[i].SHA256, entries[i].Size) {
			return nil, nil, fmt.Errorf("source document changed during capture")
		}
	}
	return entries, docs, nil
}
