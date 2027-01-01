package upload

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func rewriteChanges(t *testing.T, root string, p Pointer, mutate func(*changes)) {
	t.Helper()
	base := filepath.Join(root, "snapshots", p.Snapshot)
	mb, err := os.ReadFile(filepath.Join(base, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m manifest
	if err := strictJSON(mb, &m); err != nil {
		t.Fatal(err)
	}
	cb, err := os.ReadFile(filepath.Join(base, "changes.json"))
	if err != nil {
		t.Fatal(err)
	}
	var ch changes
	if err := strictJSON(cb, &ch); err != nil {
		t.Fatal(err)
	}
	mutate(&ch)
	cb = encoded(t, ch)
	m.ChangesSHA256, m.ChangesSize = digest(cb), int64(len(cb))
	mb = encoded(t, m)
	p.ManifestSHA256, p.ManifestSize = digest(mb), int64(len(mb))
	p.Snapshot = fmtRevision(p.Revision) + "-" + p.ManifestSHA256
	nextBase := filepath.Join(root, "snapshots", p.Snapshot)
	if err := os.CopyFS(nextBase, os.DirFS(base)); err != nil {
		t.Fatal(err)
	}
	for file, data := range map[string][]byte{
		filepath.Join(nextBase, "changes.json"):  cb,
		filepath.Join(nextBase, "manifest.json"): mb,
		filepath.Join(root, "current.json"):      encoded(t, p),
	} {
		if err := os.WriteFile(file, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPublishRejectsInconsistentChanges(t *testing.T) {
	for name, mutate := range map[string]func(*changes){
		"format":           func(ch *changes) { ch.Format = "unknown" },
		"revision":         func(ch *changes) { ch.Revision++ },
		"parent":           func(ch *changes) { ch.Parent = "1-" + strings.Repeat("f", 64) },
		"nullUpserts":      func(ch *changes) { ch.Upserts = nil },
		"nullDeletes":      func(ch *changes) { ch.Deletes = nil },
		"duplicateUpsert":  func(ch *changes) { ch.Upserts = append(ch.Upserts, ch.Upserts[1]) },
		"unsortedUpserts":  func(ch *changes) { ch.Upserts[0], ch.Upserts[1] = ch.Upserts[1], ch.Upserts[0] },
		"unknownUpsert":    func(ch *changes) { ch.Upserts[1].EpisodeKey = strings.Repeat("c", 64) },
		"wrongUpsertHash":  func(ch *changes) { ch.Upserts[0].SHA256 = strings.Repeat("f", 64) },
		"wrongUpsertSize":  func(ch *changes) { ch.Upserts[0].Size++ },
		"liveTombstone":    func(ch *changes) { ch.Deletes = []string{testKey} },
		"invalidTombstone": func(ch *changes) { ch.Deletes = []string{"invalid"} },
		"duplicateDeletes": func(ch *changes) { ch.Deletes = []string{strings.Repeat("c", 64), strings.Repeat("c", 64)} },
		"unsortedDeletes":  func(ch *changes) { ch.Deletes = []string{strings.Repeat("d", 64), strings.Repeat("c", 64)} },
	} {
		for _, revision := range []int64{1, 2} {
			t.Run(name+"/"+fmtRevision(revision), func(t *testing.T) {
				root := t.TempDir()
				store := newMemory()
				docs := map[string][]byte{testKey: document(testKey), otherKey: document(otherKey)}
				p := fixture(t, root, 1, "", docs, []string{})
				if revision == 2 {
					if _, err := Publish(context.Background(), store, Options{Root: root}); err != nil {
						t.Fatal(err)
					}
					for key := range docs {
						docs[key] = append(docs[key], '\n')
					}
					p = fixture(t, root, 2, p.Snapshot, docs, []string{})
				}
				rewriteChanges(t, root, p, mutate)
				previous := store.objects["current.json"]
				writes := len(store.writes)
				if _, err := Publish(context.Background(), store, Options{Root: root}); err == nil {
					t.Fatal("accepted inconsistent changes")
				}
				if len(store.writes) != writes || store.objects["current.json"].ETag != previous.ETag {
					t.Fatal("invalid changes changed remote state")
				}
			})
		}
	}
}

func TestPublishRejectsInitialTombstone(t *testing.T) {
	for _, populated := range []bool{false, true} {
		root := t.TempDir()
		docs := map[string][]byte{}
		if populated {
			docs[testKey] = document(testKey)
		}
		fixture(t, root, 1, "", docs, []string{otherKey})
		store := newMemory()
		if _, err := Publish(context.Background(), store, Options{Root: root}); err == nil {
			t.Fatal("accepted initial tombstone")
		}
		if len(store.writes) != 0 {
			t.Fatal("invalid changes changed remote state")
		}
	}
}

func TestPublishAllowsEmptyInitialInventoryAndLaterPartialUpserts(t *testing.T) {
	root := t.TempDir()
	store := newMemory()
	p := fixture(t, root, 1, "", map[string][]byte{}, []string{})
	if _, err := Publish(context.Background(), store, Options{Root: root}); err != nil {
		t.Fatal(err)
	}
	docs := map[string][]byte{testKey: document(testKey), otherKey: document(otherKey)}
	p = fixture(t, root, 2, p.Snapshot, docs, []string{})
	if _, err := Publish(context.Background(), store, Options{Root: root}); err != nil {
		t.Fatal(err)
	}
	docs[testKey] = append(docs[testKey], '\n')
	fixture(t, root, 3, p.Snapshot, docs, []string{})
	if _, err := Publish(context.Background(), store, Options{Root: root}); err != nil {
		t.Fatal("rejected later changes with an unchanged inventory entry", err)
	}
}

func TestPublishRejectsIncompleteInitialChanges(t *testing.T) {
	for _, count := range []int{0, 1} {
		t.Run(fmtRevision(int64(count)), func(t *testing.T) {
			root := t.TempDir()
			p := fixture(t, root, 1, "", map[string][]byte{
				testKey: document(testKey), otherKey: document(otherKey),
			}, []string{})
			rewriteChanges(t, root, p, func(ch *changes) { ch.Upserts = ch.Upserts[:count] })
			store := newMemory()
			if _, err := Publish(context.Background(), store, Options{Root: root}); err == nil {
				t.Fatal("accepted initial changes without the complete inventory")
			}
			if len(store.writes) != 0 {
				t.Fatal("invalid changes changed remote state")
			}
		})
	}
}
