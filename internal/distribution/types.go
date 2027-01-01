package distribution

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	Format               = "soundskip-distribution-v1"
	MaxDocumentBytes     = 1 << 20
	MaxMetadataBytes     = 8 << 20
	MaxEntries           = 10000
	MaxSnapshotBytes     = 256 << 20
	MaxRetainedSnapshots = 16
	MaxRevision          = 9007199254740991
)

type Validator func([]byte) (string, error)

type Pointer struct {
	Format         string `json:"format"`
	Revision       uint64 `json:"revision"`
	Snapshot       string `json:"snapshot"`
	ManifestSHA256 string `json:"manifestSha256"`
	ManifestSize   int64  `json:"manifestSize"`
}

type Entry struct {
	EpisodeKey string `json:"episodeKey"`
	SHA256     string `json:"sha256"`
	Size       int64  `json:"size"`
}

type Manifest struct {
	Format        string  `json:"format"`
	Revision      uint64  `json:"revision"`
	Parent        string  `json:"parent"`
	Entries       []Entry `json:"entries"`
	ChangesSHA256 string  `json:"changesSha256"`
	ChangesSize   int64   `json:"changesSize"`
}

type Changes struct {
	Format   string   `json:"format"`
	Revision uint64   `json:"revision"`
	Parent   string   `json:"parent"`
	Upserts  []Entry  `json:"upserts"`
	Deletes  []string `json:"deletes"`
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func keyOK(key string) bool {
	if len(key) != 64 {
		return false
	}
	for _, ch := range key {
		if (ch < '0' || ch > '9') && (ch < 'a' || ch > 'f') {
			return false
		}
	}
	return true
}

func splitSnapshot(snapshot string) (uint64, string, error) {
	number, hash, found := strings.Cut(snapshot, "-")
	if !found || !keyOK(hash) {
		return 0, "", fmt.Errorf("invalid snapshot identifier")
	}
	revision, err := strconv.ParseUint(number, 10, 64)
	if err != nil || revision == 0 || revision > MaxRevision || strconv.FormatUint(revision, 10) != number {
		return 0, "", fmt.Errorf("invalid snapshot revision")
	}
	return revision, hash, nil
}

func checkPointer(p Pointer) error {
	revision, hash, err := splitSnapshot(p.Snapshot)
	if p.Format != Format || err != nil || revision != p.Revision || hash != p.ManifestSHA256 || p.ManifestSize < 1 || p.ManifestSize > MaxMetadataBytes {
		return fmt.Errorf("invalid distribution pointer")
	}
	return nil
}

func checkEntries(entries []Entry) error {
	if entries == nil || len(entries) > MaxEntries {
		return fmt.Errorf("inventory must be an array of at most %d entries", MaxEntries)
	}
	var total int64
	previous := ""
	for _, entry := range entries {
		if !keyOK(entry.EpisodeKey) || !keyOK(entry.SHA256) || entry.EpisodeKey <= previous || entry.Size < 1 || entry.Size > MaxDocumentBytes {
			return fmt.Errorf("invalid, duplicate, or unsorted inventory entry")
		}
		previous = entry.EpisodeKey
		total += entry.Size
		if total > MaxSnapshotBytes {
			return fmt.Errorf("snapshot exceeds total byte limit")
		}
	}
	return nil
}

func checkManifest(m Manifest, p Pointer) error {
	if m.Format != Format || m.Revision != p.Revision || !keyOK(m.ChangesSHA256) || m.ChangesSize < 1 || m.ChangesSize > MaxMetadataBytes {
		return fmt.Errorf("invalid manifest")
	}
	if m.Revision == 1 {
		if m.Parent != "" {
			return fmt.Errorf("initial manifest cannot have a parent")
		}
	} else {
		revision, _, err := splitSnapshot(m.Parent)
		if err != nil || revision != m.Revision-1 {
			return fmt.Errorf("manifest parent must identify the preceding revision")
		}
	}
	return checkEntries(m.Entries)
}

func checkChanges(c Changes, m Manifest) error {
	if c.Format != Format || c.Revision != m.Revision || c.Parent != m.Parent || c.Deletes == nil || len(c.Deletes) > MaxEntries {
		return fmt.Errorf("invalid changes metadata")
	}
	if err := checkEntries(c.Upserts); err != nil {
		return err
	}
	entries := make(map[string]Entry, len(m.Entries))
	for _, entry := range m.Entries {
		entries[entry.EpisodeKey] = entry
	}
	for _, entry := range c.Upserts {
		if current, ok := entries[entry.EpisodeKey]; !ok || current != entry {
			return fmt.Errorf("upsert is absent or differs from the inventory")
		}
	}
	previous := ""
	for _, key := range c.Deletes {
		if !keyOK(key) || key <= previous {
			return fmt.Errorf("invalid, duplicate, or unsorted tombstone")
		}
		if _, ok := entries[key]; ok {
			return fmt.Errorf("tombstone key is still in the inventory")
		}
		previous = key
	}
	if m.Revision == 1 && (len(c.Deletes) != 0 || len(c.Upserts) != len(m.Entries)) {
		return fmt.Errorf("initial changes must contain the complete inventory")
	}
	return nil
}

func strictJSON(data []byte, target any) error {
	if len(data) == 0 || len(data) > MaxMetadataBytes || !utf8.Valid(data) {
		return fmt.Errorf("metadata must be bounded UTF-8 JSON")
	}
	typeOf := reflect.TypeOf(target)
	if typeOf == nil || typeOf.Kind() != reflect.Pointer {
		return fmt.Errorf("metadata destination must be a pointer")
	}
	if err := exactJSON(data, typeOf.Elem()); err != nil {
		return err
	}
	return json.Unmarshal(data, target)
}

func exactJSON(data []byte, target reflect.Type) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return fmt.Errorf("null is not supported")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	switch target.Kind() {
	case reflect.Struct:
		if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
			return fmt.Errorf("expected metadata object")
		}
		fields := make(map[string]reflect.Type, target.NumField())
		for i := 0; i < target.NumField(); i++ {
			field := target.Field(i)
			fields[field.Tag.Get("json")] = field.Type
		}
		seen := make(map[string]bool, len(fields))
		for decoder.More() {
			token, err := decoder.Token()
			if err != nil {
				return err
			}
			name, ok := token.(string)
			field, exists := fields[name]
			if !ok || !exists || seen[name] {
				return fmt.Errorf("unknown or duplicate metadata field %q", name)
			}
			seen[name] = true
			var raw json.RawMessage
			if err := decoder.Decode(&raw); err != nil {
				return err
			}
			if err := exactJSON(raw, field); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
		if token, err := decoder.Token(); err != nil || token != json.Delim('}') || len(seen) != len(fields) {
			return fmt.Errorf("metadata has missing fields or invalid object ending")
		}
	case reflect.Slice:
		if token, err := decoder.Token(); err != nil || token != json.Delim('[') {
			return fmt.Errorf("expected metadata array")
		}
		count := 0
		for decoder.More() {
			count++
			if count > MaxEntries {
				return fmt.Errorf("metadata array exceeds entry limit")
			}
			var raw json.RawMessage
			if err := decoder.Decode(&raw); err != nil {
				return err
			}
			if err := exactJSON(raw, target.Elem()); err != nil {
				return err
			}
		}
		if token, err := decoder.Token(); err != nil || token != json.Delim(']') {
			return fmt.Errorf("invalid metadata array ending")
		}
	default:
		value := reflect.New(target).Interface()
		if err := decoder.Decode(value); err != nil {
			return err
		}
	}
	if _, err := decoder.Token(); err != io.EOF {
		return fmt.Errorf("trailing metadata JSON")
	}
	return nil
}
