package upload

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	Format              = "soundskip-distribution-v1"
	MetadataLimit int64 = 8 << 20
	DocumentLimit int64 = 1 << 20
)

var hexKey = regexp.MustCompile(`^[0-9a-f]{64}$`)
var snapshotKey = regexp.MustCompile(`^[1-9][0-9]*-[0-9a-f]{64}$`)

type Pointer struct {
	Format         string `json:"format"`
	Revision       int64  `json:"revision"`
	Snapshot       string `json:"snapshot"`
	ManifestSHA256 string `json:"manifestSha256"`
	ManifestSize   int64  `json:"manifestSize"`
}

type Entry struct {
	EpisodeKey string `json:"episodeKey"`
	SHA256     string `json:"sha256"`
	Size       int64  `json:"size"`
}

type manifest struct {
	Format        string  `json:"format"`
	Revision      int64   `json:"revision"`
	Parent        string  `json:"parent"`
	Entries       []Entry `json:"entries"`
	ChangesSHA256 string  `json:"changesSha256"`
	ChangesSize   int64   `json:"changesSize"`
}

type changes struct {
	Format   string   `json:"format"`
	Revision int64    `json:"revision"`
	Parent   string   `json:"parent"`
	Upserts  []Entry  `json:"upserts"`
	Deletes  []string `json:"deletes"`
}

type artifact struct {
	key, file string
	size      int64
}
type captured struct {
	pointer      Pointer
	parent       string
	pointerBytes []byte
	artifacts    []artifact
	directory    string
}

func digest(b []byte) string { d := sha256.Sum256(b); return hex.EncodeToString(d[:]) }

func parsePointer(b []byte) (Pointer, error) {
	var p Pointer
	if err := strictJSON(b, &p); err != nil {
		return p, err
	}
	if p.Format != Format || p.Revision < 1 || p.Revision > 9007199254740991 || !hexKey.MatchString(p.ManifestSHA256) || p.Snapshot != strconv.FormatInt(p.Revision, 10)+"-"+p.ManifestSHA256 || p.ManifestSize < 1 || p.ManifestSize > MetadataLimit {
		return p, errors.New("invalid distribution pointer")
	}
	return p, nil
}

func strictJSON(b []byte, target any) error {
	if !utf8.Valid(b) {
		return errors.New("invalid UTF-8 JSON")
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if err := checkValue(d, 0); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("trailing JSON")
	}
	d = json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var shape any
	if err := d.Decode(&shape); err != nil {
		return err
	}
	if err := checkShape(shape, reflect.TypeOf(target).Elem()); err != nil {
		return err
	}
	d = json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	return d.Decode(target)
}

func checkShape(value any, typ reflect.Type) error {
	switch typ.Kind() {
	case reflect.Struct:
		fields, ok := value.(map[string]any)
		if !ok || len(fields) != typ.NumField() {
			return errors.New("missing or unknown JSON field")
		}
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			v, ok := fields[f.Tag.Get("json")]
			if !ok {
				return errors.New("missing or unknown JSON field")
			}
			if err := checkShape(v, f.Type); err != nil {
				return err
			}
		}
	case reflect.Slice:
		entries, ok := value.([]any)
		if !ok {
			return errors.New("expected JSON array")
		}
		for _, v := range entries {
			if err := checkShape(v, typ.Elem()); err != nil {
				return err
			}
		}
	case reflect.String:
		if _, ok := value.(string); !ok {
			return errors.New("expected JSON string")
		}
	case reflect.Int64:
		if _, ok := value.(json.Number); !ok {
			return errors.New("expected JSON integer")
		}
	}
	return nil
}

func checkValue(d *json.Decoder, depth int) error {
	if depth > 32 {
		return errors.New("JSON nesting limit")
	}
	token, err := d.Token()
	if err != nil {
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for d.More() {
			t, err := d.Token()
			if err != nil {
				return err
			}
			key, ok := t.(string)
			if !ok || seen[key] {
				return errors.New("duplicate JSON field")
			}
			seen[key] = true
			if err := checkValue(d, depth+1); err != nil {
				return err
			}
		}
	case '[':
		for d.More() {
			if err := checkValue(d, depth+1); err != nil {
				return err
			}
		}
	default:
		return errors.New("invalid JSON delimiter")
	}
	_, err = d.Token()
	return err
}

func readLocal(root, key string, limit int64) ([]byte, error) {
	current := root
	parts := strings.Split(key, "/")
	for index, part := range parts {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, errors.New("symlink in publication")
		}
		if index < len(parts)-1 && !info.IsDir() {
			return nil, errors.New("publication path requires directories")
		}
		// Opening a FIFO can block before the post-open regular-file check.
		if index == len(parts)-1 && !info.Mode().IsRegular() {
			return nil, errors.New("publication file must be regular")
		}
	}
	f, err := os.Open(current)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errors.New("invalid publication file")
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if len(b) == 0 || int64(len(b)) > limit {
		return nil, errors.New("publication file size limit")
	}
	return b, nil
}

func validEntries(entries []Entry) bool {
	if entries == nil || len(entries) > 10000 {
		return false
	}
	last := ""
	for _, e := range entries {
		if !hexKey.MatchString(e.EpisodeKey) || e.EpisodeKey <= last || !hexKey.MatchString(e.SHA256) || e.Size < 1 || e.Size > DocumentLimit {
			return false
		}
		last = e.EpisodeKey
	}
	return true
}

func capture(root string) (_ *captured, err error) {
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("publication root must be a directory, not a symlink")
	}
	b, err := readLocal(root, "current.json", MetadataLimit)
	if err != nil {
		return nil, err
	}
	p, err := parsePointer(b)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "soundskip-upload-")
	if err != nil {
		return nil, err
	}
	c := &captured{pointer: p, pointerBytes: b, directory: dir}
	defer func() {
		if err != nil {
			os.RemoveAll(dir)
		}
	}()
	base := "snapshots/" + p.Snapshot + "/"
	add := func(key string, size int64, hash string, limit int64) ([]byte, error) {
		data, err := readLocal(root, key, limit)
		if err != nil {
			return nil, err
		}
		if int64(len(data)) != size || digest(data) != hash {
			return nil, errors.New("publication integrity mismatch")
		}
		file := filepath.Join(dir, strconv.Itoa(len(c.artifacts)))
		if err := os.WriteFile(file, data, 0600); err != nil {
			return nil, err
		}
		c.artifacts = append(c.artifacts, artifact{key, file, size})
		return data, nil
	}
	mb, err := add(base+"manifest.json", p.ManifestSize, p.ManifestSHA256, MetadataLimit)
	if err != nil {
		return nil, err
	}
	var m manifest
	if err := strictJSON(mb, &m); err != nil {
		return nil, err
	}
	if m.Format != Format || m.Revision != p.Revision || !validEntries(m.Entries) || !hexKey.MatchString(m.ChangesSHA256) || m.ChangesSize < 1 || m.ChangesSize > MetadataLimit || !validParent(m.Parent, p.Revision) {
		return nil, errors.New("invalid manifest")
	}
	c.parent = m.Parent
	cb, err := add(base+"changes.json", m.ChangesSize, m.ChangesSHA256, MetadataLimit)
	if err != nil {
		return nil, err
	}
	var ch changes
	if err := strictJSON(cb, &ch); err != nil {
		return nil, err
	}
	if ch.Format != Format || ch.Revision != p.Revision || ch.Parent != m.Parent || !validEntries(ch.Upserts) || ch.Deletes == nil || len(ch.Deletes) > 10000 {
		return nil, errors.New("invalid changes")
	}
	entries := map[string]Entry{}
	var total int64
	for _, e := range m.Entries {
		entries[e.EpisodeKey] = e
		total += e.Size
	}
	if total > 256<<20 {
		return nil, errors.New("snapshot size limit")
	}
	for _, e := range ch.Upserts {
		if entries[e.EpisodeKey] != e {
			return nil, errors.New("upsert not in manifest")
		}
	}
	last := ""
	for _, key := range ch.Deletes {
		if !hexKey.MatchString(key) || key <= last {
			return nil, errors.New("invalid tombstone")
		}
		if _, ok := entries[key]; ok {
			return nil, errors.New("tombstone still in manifest")
		}
		last = key
	}
	if m.Revision == 1 && (len(ch.Deletes) != 0 || len(ch.Upserts) != len(m.Entries)) {
		return nil, errors.New("initial changes must contain the complete inventory")
	}
	for _, e := range m.Entries {
		if _, err := add(base+"documents/"+e.EpisodeKey+".json", e.Size, e.SHA256, DocumentLimit); err != nil {
			return nil, err
		}
	}
	after, err := readLocal(root, "current.json", MetadataLimit)
	if err != nil || !bytes.Equal(b, after) {
		return nil, errors.New("publication changed during capture; retry")
	}
	return c, nil
}

func validParent(parent string, revision int64) bool {
	if revision == 1 {
		return parent == ""
	}
	if !snapshotKey.MatchString(parent) {
		return false
	}
	n, err := strconv.ParseInt(strings.SplitN(parent, "-", 2)[0], 10, 64)
	return err == nil && n >= 1 && n == revision-1
}

func (c *captured) close() { _ = os.RemoveAll(c.directory) }

func integrityError(key string) error { return fmt.Errorf("immutable object conflict at %s", key) }
