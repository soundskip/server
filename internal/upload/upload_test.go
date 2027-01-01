package upload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

var testKey = strings.Repeat("a", 64)
var otherKey = strings.Repeat("b", 64)

func encoded(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func fixture(t *testing.T, root string, revision int64, parent string, docs map[string][]byte, deletes []string) Pointer {
	t.Helper()
	entries := []Entry{}
	for _, key := range []string{testKey, otherKey} {
		if b, ok := docs[key]; ok {
			entries = append(entries, Entry{key, digest(b), int64(len(b))})
		}
	}
	upserts := []Entry{}
	prior := map[string]Entry{}
	if parent != "" {
		b, err := os.ReadFile(filepath.Join(root, "snapshots", parent, "manifest.json"))
		if err != nil {
			t.Fatal(err)
		}
		var previous manifest
		if err := strictJSON(b, &previous); err != nil {
			t.Fatal(err)
		}
		for _, entry := range previous.Entries {
			prior[entry.EpisodeKey] = entry
		}
	}
	for _, entry := range entries {
		if prior[entry.EpisodeKey] != entry {
			upserts = append(upserts, entry)
		}
	}
	ch := changes{Format, revision, parent, upserts, deletes}
	cb := encoded(t, ch)
	m := manifest{Format, revision, parent, entries, digest(cb), int64(len(cb))}
	mb := encoded(t, m)
	p := Pointer{Format, revision, "", digest(mb), int64(len(mb))}
	p.Snapshot = fmtRevision(revision) + "-" + p.ManifestSHA256
	base := filepath.Join(root, "snapshots", p.Snapshot)
	if err := os.MkdirAll(filepath.Join(base, "documents"), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name string, b []byte) {
		if err := os.WriteFile(name, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(base, "manifest.json"), mb)
	write(filepath.Join(base, "changes.json"), cb)
	for key, b := range docs {
		write(filepath.Join(base, "documents", key+".json"), b)
	}
	write(filepath.Join(root, "current.json"), encoded(t, p))
	return p
}

func fmtRevision(n int64) string { return strconv.FormatInt(n, 10) }

func document(key string) []byte {
	return []byte(`{"version":1,"episodeKey":"` + key + `","segments":[{"category":"sponsor","startMs":2000,"endMs":4000,"algorithm":"pcm8k-sha256-v0","before":"` + strings.Repeat("c", 64) + `","after":"` + strings.Repeat("d", 64) + `"}]}`)
}

type memoryStore struct {
	objects       map[string]Object
	writes        []string
	fail          string
	readFail      bool
	beforePointer func()
}

func newMemory() *memoryStore { return &memoryStore{objects: map[string]Object{}} }
func (s *memoryStore) Get(_ context.Context, key string, limit int64) (Object, error) {
	if s.readFail {
		return Object{}, errors.New("injected read failure")
	}
	o, ok := s.objects[key]
	if !ok {
		return Object{}, ErrNotFound
	}
	if int64(len(o.Data)) > limit {
		return Object{}, errors.New("oversized")
	}
	return o, nil
}
func (s *memoryStore) Put(_ context.Context, key, file, cache string, c Condition) error {
	if strings.HasSuffix(key, "current.json") && s.beforePointer != nil {
		s.beforePointer()
	}
	if key == s.fail {
		return errors.New("injected failure")
	}
	old, exists := s.objects[key]
	if (c.Absent && exists) || (c.Match != "" && (!exists || old.ETag != c.Match)) {
		return errors.New("precondition failed")
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	if strings.HasSuffix(key, "current.json") && cache != "no-store" {
		return errors.New("unsafe pointer caching")
	}
	s.objects[key] = Object{b, digest(b)}
	s.writes = append(s.writes, key)
	return nil
}

func TestPublishSnapshotThenPointerAndTombstones(t *testing.T) {
	root := t.TempDir()
	p1 := fixture(t, root, 1, "", map[string][]byte{testKey: document(testKey), otherKey: document(otherKey)}, []string{})
	store := newMemory()
	ctx := context.Background()
	opts := Options{root, "distribution"}
	result, err := Publish(ctx, store, opts)
	if err != nil {
		t.Fatal(err)
	}
	if result.Uploaded != 5 || store.writes[len(store.writes)-1] != "distribution/current.json" {
		t.Fatal(result, store.writes)
	}
	before := len(store.writes)
	result, err = Publish(ctx, store, opts)
	if err != nil || result.Reused != 4 || len(store.writes) != before {
		t.Fatal(result, err)
	}
	p2 := fixture(t, root, 2, p1.Snapshot, map[string][]byte{otherKey: document(otherKey)}, []string{testKey})
	if _, err := Publish(ctx, store, opts); err != nil {
		t.Fatal(err)
	}
	pointer, err := parsePointer(store.objects["distribution/current.json"].Data)
	if err != nil || pointer != p2 {
		t.Fatal(pointer, err)
	}
	base := "distribution/snapshots/" + p2.Snapshot + "/"
	if _, ok := store.objects[base+"documents/"+testKey+".json"]; ok {
		t.Fatal("withdrawn key copied into active snapshot")
	}
	var ch changes
	if err := strictJSON(store.objects[base+"changes.json"].Data, &ch); err != nil || len(ch.Deletes) != 1 || ch.Deletes[0] != testKey || len(ch.Upserts) != 0 {
		t.Fatal(ch, err)
	}
	if _, ok := store.objects["distribution/snapshots/"+p1.Snapshot+"/documents/"+testKey+".json"]; !ok {
		t.Fatal("old immutable snapshot removed")
	}
	fixture(t, root, 3, p2.Snapshot, map[string][]byte{}, []string{otherKey})
	if _, err := Publish(ctx, store, opts); err != nil {
		t.Fatal(err)
	}
}

func TestFailureNeverActivatesPartialSnapshot(t *testing.T) {
	root := t.TempDir()
	p := fixture(t, root, 1, "", map[string][]byte{testKey: document(testKey)}, []string{})
	s := newMemory()
	s.fail = "snapshots/" + p.Snapshot + "/documents/" + testKey + ".json"
	if _, err := Publish(context.Background(), s, Options{Root: root}); err == nil {
		t.Fatal("expected failure")
	}
	if _, ok := s.objects["current.json"]; ok {
		t.Fatal("partial snapshot activated")
	}
	s.fail = ""
	if _, err := Publish(context.Background(), s, Options{Root: root}); err != nil {
		t.Fatal(err)
	}
}

func TestImmutableConflictAndRollback(t *testing.T) {
	root := t.TempDir()
	p := fixture(t, root, 1, "", map[string][]byte{testKey: document(testKey)}, []string{})
	s := newMemory()
	_, err := Publish(context.Background(), s, Options{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	s.objects["snapshots/"+p.Snapshot+"/manifest.json"] = Object{[]byte("corrupt"), "etag"}
	if _, err := Publish(context.Background(), s, Options{Root: root}); err == nil {
		t.Fatal("accepted corrupt immutable object")
	}
	s = newMemory()
	p2 := fixture(t, root, 2, p.Snapshot, map[string][]byte{}, []string{testKey})
	if _, err := Publish(context.Background(), s, Options{Root: root}); err != nil {
		t.Fatal(err)
	}
	fixture(t, root, 1, "", map[string][]byte{testKey: document(testKey)}, []string{})
	if _, err := Publish(context.Background(), s, Options{Root: root}); err == nil {
		t.Fatal("accepted rollback")
	}
	if !bytes.Equal(s.objects["current.json"].Data, encoded(t, p2)) {
		t.Fatal("pointer changed")
	}
}

func TestConcurrentPointerSwitchFailsClosed(t *testing.T) {
	root := t.TempDir()
	fixture(t, root, 1, "", map[string][]byte{}, []string{})
	s := newMemory()
	s.beforePointer = func() { s.objects["current.json"] = Object{[]byte("newer"), "new-etag"} }
	if _, err := Publish(context.Background(), s, Options{Root: root}); err == nil {
		t.Fatal("concurrent pointer overwritten")
	}
	if string(s.objects["current.json"].Data) != "newer" {
		t.Fatal("pointer replaced")
	}
}

func TestCaptureRejectsCorruptionAndSymlink(t *testing.T) {
	for _, mode := range []string{"digest", "symlink", "parent-symlink", "unknown-pointer", "duplicate-pointer", "missing-pointer", "case-pointer", "trailing-pointer", "oversize"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			p := fixture(t, root, 1, "", map[string][]byte{testKey: document(testKey)}, []string{})
			file := filepath.Join(root, "snapshots", p.Snapshot, "documents", testKey+".json")
			switch mode {
			case "digest":
				os.WriteFile(file, []byte("wrong"), 0600)
			case "symlink":
				os.Remove(file)
				if err := os.Symlink(filepath.Join(root, "current.json"), file); err != nil {
					t.Skip(err)
				}
			case "parent-symlink":
				dir := filepath.Join(root, "snapshots")
				moved := filepath.Join(root, "moved")
				os.Rename(dir, moved)
				if err := os.Symlink(moved, dir); err != nil {
					t.Skip(err)
				}
			case "oversize":
				os.WriteFile(file, bytes.Repeat([]byte("x"), int(DocumentLimit+1)), 0600)
			default:
				b := encoded(t, p)
				switch mode {
				case "unknown-pointer":
					b = bytes.Replace(b, []byte(`"format":`), []byte(`"private":"secret","format":`), 1)
				case "duplicate-pointer":
					b = bytes.Replace(b, []byte(`"format":`), []byte(`"revision":1,"format":`), 1)
				case "missing-pointer":
					b = bytes.Replace(b, []byte(`"revision":1,`), nil, 1)
				case "case-pointer":
					b = bytes.Replace(b, []byte(`"format"`), []byte(`"Format"`), 1)
				case "trailing-pointer":
					b = append(b, []byte(`{}`)...)
				}
				os.WriteFile(filepath.Join(root, "current.json"), b, 0600)
			}
			s := newMemory()
			if _, err := Publish(context.Background(), s, Options{Root: root}); err == nil {
				t.Fatal("accepted invalid input")
			}
			if len(s.writes) != 0 {
				t.Fatal("uploaded invalid input")
			}
		})
	}
}

func TestOptions(t *testing.T) {
	for _, p := range []string{"/prefix", "prefix/", "../secret", "prefix//key", "a?b", "a\\b"} {
		if ValidatePrefix(p) == nil {
			t.Fatal(p)
		}
	}
	for _, p := range []string{"", "v1", "soundskip/test_1"} {
		if err := ValidatePrefix(p); err != nil {
			t.Fatal(err)
		}
	}
}
