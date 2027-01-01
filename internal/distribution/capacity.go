package distribution

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
)

const retentionFile = ".retention.json"
const protectedSnapshots = 5

type retentionState struct {
	Format string    `json:"format"`
	Active []Pointer `json:"active"`
}

func checkSnapshotCapacity(root string) error {
	entries, err := retentionDirectory(root, "snapshots", MaxRetainedSnapshots+1)
	if err != nil {
		return err
	}
	if len(entries) > MaxRetainedSnapshots {
		return fmt.Errorf("snapshot storage exceeds retained generation limit; inspect manually")
	}
	present := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("snapshot storage contains an unsupported entry")
		}
		if _, _, err := splitSnapshot(entry.Name()); err != nil {
			return err
		}
		present[entry.Name()] = true
	}

	state := retentionState{Format: Format, Active: make([]Pointer, 0)}
	data, err := mirrorRead(root, retentionFile, 64<<10)
	if err == nil {
		if err := strictJSON(data, &state); err != nil {
			return err
		}
		if state.Format != Format || len(state.Active) > MaxRetainedSnapshots {
			return fmt.Errorf("invalid retention state")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	current, err := readPointer(root)
	hasCurrent := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	known := make(map[string]Pointer, len(state.Active)+1)
	var revision uint64
	for _, pointer := range state.Active {
		if err := checkPointer(pointer); err != nil {
			return err
		}
		if pointer.Revision <= revision || !hasCurrent || pointer.Revision > current.Revision || (pointer.Revision == current.Revision && pointer != current) {
			return fmt.Errorf("retention state conflicts with active history")
		}
		revision = pointer.Revision
		if present[pointer.Snapshot] {
			known[pointer.Snapshot] = pointer
		}
	}
	// Only an observed active pointer proves ownership; a staged generation does not.
	if hasCurrent && present[current.Snapshot] {
		known[current.Snapshot] = current
	}
	state.Active = make([]Pointer, 0, len(known))
	for _, pointer := range known {
		state.Active = append(state.Active, pointer)
	}
	sort.Slice(state.Active, func(i, j int) bool { return state.Active[i].Revision < state.Active[j].Revision })
	data, err = json.Marshal(state)
	if err != nil {
		return err
	}
	if err := writeAtomic(root, retentionFile, data); err != nil {
		return err
	}
	if len(entries) < MaxRetainedSnapshots {
		return nil
	}

	for i := 0; i < len(state.Active)-protectedSnapshots; i++ {
		pointer := state.Active[i]
		paths, err := verifiedRetentionPaths(root, pointer)
		if err != nil {
			continue
		}
		r, err := os.OpenRoot(root)
		if err != nil {
			return err
		}
		for _, name := range paths {
			if err := r.Remove(name); err != nil {
				r.Close()
				return fmt.Errorf("prune historical snapshot: %w", err)
			}
		}
		r.Close()
		return syncDirectory(root + "/snapshots")
	}
	return fmt.Errorf("retained snapshot limit reached; no verified managed history can be pruned safely")
}

func retentionDirectory(root, name string, limit int) ([]os.DirEntry, error) {
	if err := ensureDirectory(root+"/"+name, false); err != nil {
		return nil, err
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	directory, err := r.Open(name)
	if err != nil {
		return nil, err
	}
	defer directory.Close()
	entries, err := directory.ReadDir(limit)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return entries, nil
}

func verifiedRetentionPaths(root string, pointer Pointer) ([]string, error) {
	manifest, _, err := readManifest(root, pointer)
	if err != nil {
		return nil, err
	}
	prefix := "snapshots/" + pointer.Snapshot
	entries, err := retentionDirectory(root, prefix, 4)
	if err != nil || len(entries) != 3 {
		return nil, fmt.Errorf("historical snapshot contains unexpected files")
	}
	for _, entry := range entries {
		if (entry.Name() == "documents" && entry.IsDir()) || ((entry.Name() == "manifest.json" || entry.Name() == "changes.json") && entry.Type().IsRegular()) {
			continue
		}
		return nil, fmt.Errorf("historical snapshot contains an unsupported entry")
	}
	data, err := mirrorRead(root, prefix+"/changes.json", MaxMetadataBytes)
	if err != nil || !matchesArtifact(data, manifest.ChangesSHA256, manifest.ChangesSize) {
		return nil, fmt.Errorf("historical changes failed integrity check")
	}
	var changes Changes
	if err := strictJSON(data, &changes); err != nil {
		return nil, err
	}
	if err := checkChanges(changes, manifest); err != nil {
		return nil, err
	}
	documents, err := retentionDirectory(root, prefix+"/documents", MaxEntries+1)
	if err != nil || len(documents) != len(manifest.Entries) {
		return nil, fmt.Errorf("historical document set differs from inventory")
	}
	sort.Slice(documents, func(i, j int) bool { return documents[i].Name() < documents[j].Name() })
	paths := make([]string, 0, len(documents)+4)
	for i, entry := range manifest.Entries {
		if documents[i].Name() != entry.EpisodeKey+".json" || !documents[i].Type().IsRegular() {
			return nil, fmt.Errorf("historical document set contains an unsupported entry")
		}
		name := prefix + "/documents/" + entry.EpisodeKey + ".json"
		data, err := mirrorRead(root, name, MaxDocumentBytes)
		if err != nil || !matchesArtifact(data, entry.SHA256, entry.Size) {
			return nil, fmt.Errorf("historical document failed integrity check")
		}
		paths = append(paths, name)
	}
	// Remove only verified names; recursive deletion could erase unrelated files.
	return append(paths, prefix+"/documents", prefix+"/changes.json", prefix+"/manifest.json", prefix), nil
}
