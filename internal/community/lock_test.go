package community

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManagedPublicationNames(t *testing.T) {
	dir := t.TempDir()
	p, err := NewPublisher(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	key := strings.Repeat("c", 64)
	for _, name := range []string{key + ".json", "notes.json", strings.Repeat("A", 64) + ".json", ".publish-note"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("unvalidated"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	keys, err := p.managedKeys()
	if err != nil || len(keys) != 1 || keys[0] != key {
		t.Fatal(keys, err)
	}
	if err := os.Remove(filepath.Join(dir, key+".json")); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, key+".json")); err != nil {
		t.Fatal(err)
	}
	if _, err := p.managedKeys(); err == nil {
		t.Fatal("accepted nonregular managed file")
	}
	data, err := os.ReadFile(outside)
	if err != nil || string(data) != "private" {
		t.Fatal("modified symlink target", string(data), err)
	}
}

func TestPublicationCaptureLock(t *testing.T) {
	dir := t.TempDir()
	p, err := NewPublisher(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	key := strings.Repeat("c", 64)
	lock := filepath.Join(dir, ".soundskip-publish.lock")
	if err := os.Mkdir(lock, 0700); err != nil {
		t.Fatal(err)
	}
	if err := p.Write(key, publicationFixture(key)); err == nil {
		t.Fatal("ignored capture lock")
	}
	if _, err := os.Stat(lock); err != nil {
		t.Fatal("removed another owner's lock")
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if err := p.Write(key, []byte(`{}`)); err == nil {
		t.Fatal("accepted invalid publication")
	}
	if _, err := os.Stat(lock); !os.IsNotExist(err) {
		t.Fatal("error leaked lock", err)
	}
	if err := p.Write(key, publicationFixture(key)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(lock); !os.IsNotExist(err) {
		t.Fatal("success leaked lock", err)
	}
	if err := p.Write(key, nil); err != nil {
		t.Fatal(err)
	}
}
