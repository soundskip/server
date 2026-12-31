package community

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
