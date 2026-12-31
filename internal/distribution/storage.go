package distribution

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func ensureDirectory(name string, create bool) error {
	absolute, err := filepath.Abs(name)
	if err != nil {
		return err
	}
	volume := filepath.VolumeName(absolute)
	current := volume + string(filepath.Separator)
	for _, component := range strings.Split(strings.TrimPrefix(absolute, current), string(filepath.Separator)) {
		if component == "" {
			continue
		}
		current = filepath.Join(current, component)
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) && create {
			if err := os.Mkdir(current, 0700); err != nil && !errors.Is(err, os.ErrExist) {
				return err
			}
			info, err = os.Lstat(current)
		}
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("directory path must not contain symlinks or special files: %s", current)
		}
	}
	return nil
}

func lockRoot(root string) (func(), error) {
	if root == "" {
		return nil, fmt.Errorf("publication root is required")
	}
	if err := ensureDirectory(root, true); err != nil {
		return nil, err
	}
	lock := filepath.Join(root, ".lock")
	if err := os.Mkdir(lock, 0700); err != nil {
		return nil, fmt.Errorf("acquire publication lock (inspect stale locks after crashes): %w", err)
	}
	return func() { _ = os.Remove(lock) }, nil
}

func readPointer(root string) (Pointer, error) {
	var pointer Pointer
	data, err := mirrorRead(root, "current.json", MaxMetadataBytes)
	if err != nil {
		return pointer, err
	}
	if err := strictJSON(data, &pointer); err != nil {
		return pointer, err
	}
	return pointer, checkPointer(pointer)
}

func readManifest(root string, pointer Pointer) (Manifest, []byte, error) {
	var manifest Manifest
	if err := checkPointer(pointer); err != nil {
		return manifest, nil, err
	}
	data, err := mirrorRead(root, "snapshots/"+pointer.Snapshot+"/manifest.json", MaxMetadataBytes)
	if err != nil {
		return manifest, nil, err
	}
	if !matchesArtifact(data, pointer.ManifestSHA256, pointer.ManifestSize) {
		return manifest, nil, fmt.Errorf("local manifest integrity check failed")
	}
	if err := strictJSON(data, &manifest); err != nil {
		return manifest, nil, err
	}
	return manifest, data, checkManifest(manifest, pointer)
}

func writeAtomic(root, name string, data []byte) error {
	if name == "" || filepath.Base(name) != name {
		return fmt.Errorf("atomic file name must be a basename")
	}
	if info, err := os.Lstat(filepath.Join(root, name)); err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("atomic target must be a regular file")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	file, err := os.CreateTemp(root, ".pointer-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), filepath.Join(root, name)); err != nil {
		return err
	}
	return syncDirectory(root)
}

func syncDirectory(name string) error {
	directory, err := os.Open(name)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

func writeSynced(name string, data []byte) error {
	file, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}

func installGeneration(root string, pointer Pointer, manifestBytes, changesBytes []byte, docs map[string][]byte) error {
	if err := checkPointer(pointer); err != nil {
		return err
	}
	var manifest Manifest
	if !matchesArtifact(manifestBytes, pointer.ManifestSHA256, pointer.ManifestSize) {
		return fmt.Errorf("manifest integrity check failed before activation")
	}
	if err := strictJSON(manifestBytes, &manifest); err != nil {
		return err
	}
	if err := checkManifest(manifest, pointer); err != nil {
		return err
	}
	var changes Changes
	if !matchesArtifact(changesBytes, manifest.ChangesSHA256, manifest.ChangesSize) {
		return fmt.Errorf("changes integrity check failed before activation")
	}
	if err := strictJSON(changesBytes, &changes); err != nil {
		return err
	}
	if err := checkChanges(changes, manifest); err != nil {
		return err
	}
	if len(docs) != len(manifest.Entries) {
		return fmt.Errorf("incomplete snapshot document set")
	}
	for _, entry := range manifest.Entries {
		if !matchesArtifact(docs[entry.EpisodeKey], entry.SHA256, entry.Size) {
			return fmt.Errorf("document integrity check failed before activation")
		}
	}
	if err := ensureDirectory(filepath.Join(root, "snapshots"), true); err != nil {
		return err
	}
	destination := filepath.Join(root, "snapshots", pointer.Snapshot)
	if info, err := os.Lstat(destination); err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("existing snapshot is not a regular directory")
		}
		artifacts := map[string][]byte{"manifest.json": manifestBytes, "changes.json": changesBytes}
		for key, data := range docs {
			artifacts["documents/"+key+".json"] = data
		}
		for name, want := range artifacts {
			got, err := mirrorRead(root, "snapshots/"+pointer.Snapshot+"/"+name, int64(len(want)))
			if err != nil || !bytes.Equal(got, want) {
				return fmt.Errorf("existing immutable snapshot is incomplete or corrupt: %s", name)
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	} else {
		if err := checkSnapshotCapacity(root); err != nil {
			return err
		}
		stage, err := os.MkdirTemp(root, ".stage-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(stage)
		if err := os.Mkdir(filepath.Join(stage, "documents"), 0700); err != nil {
			return err
		}
		for _, entry := range manifest.Entries {
			if err := writeSynced(filepath.Join(stage, "documents", entry.EpisodeKey+".json"), docs[entry.EpisodeKey]); err != nil {
				return err
			}
		}
		if err := writeSynced(filepath.Join(stage, "manifest.json"), manifestBytes); err != nil {
			return err
		}
		if err := writeSynced(filepath.Join(stage, "changes.json"), changesBytes); err != nil {
			return err
		}
		if err := syncDirectory(filepath.Join(stage, "documents")); err != nil {
			return err
		}
		if err := syncDirectory(stage); err != nil {
			return err
		}
		if err := os.Rename(stage, destination); err != nil {
			return err
		}
		if err := syncDirectory(filepath.Join(root, "snapshots")); err != nil {
			return err
		}
	}
	pointerBytes, err := json.Marshal(pointer)
	if err != nil {
		return err
	}
	return writeAtomic(root, "current.json", append(pointerBytes, '\n'))
}
