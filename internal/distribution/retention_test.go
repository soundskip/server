package distribution

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRollingRetentionPublisherMirrorAndReplica(t *testing.T) {
	source, origin, mirror, replica, lagging := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	key := strings.Repeat("a", 64)
	upstream := httptest.NewServer(NewHandler(origin))
	defer upstream.Close()
	rehost := httptest.NewServer(NewHandler(mirror))
	defer rehost.Close()
	var history []Pointer
	for i := 0; i < 2*MaxRetainedSnapshots+3; i++ {
		if i == 2*MaxRetainedSnapshots+2 {
			if err := os.Remove(filepath.Join(source, key+".json")); err != nil {
				t.Fatal(err)
			}
		} else {
			mirrorWrite(t, source, key, strings.Repeat("\n", i))
		}
		latest := mirrorPublish(t, source, origin)
		history = append(history, latest)
		if i == 0 {
			mirrorSync(t, upstream.URL, lagging)
		}
		if got := mirrorSync(t, upstream.URL, mirror); got != latest {
			t.Fatal("mirror missed update")
		}
		if got := mirrorSync(t, rehost.URL, replica); got != latest {
			t.Fatal("replica missed update")
		}
		for _, root := range []string{origin, mirror, replica} {
			entries, err := os.ReadDir(filepath.Join(root, "snapshots"))
			want := min(i+1, MaxRetainedSnapshots)
			if err != nil || len(entries) != want {
				t.Fatalf("generation count = %d, want %d: %v", len(entries), want, err)
			}
			for _, pointer := range history[max(0, len(history)-want):] {
				if _, err := os.Stat(filepath.Join(root, "snapshots", pointer.Snapshot)); err != nil {
					t.Fatal("removed recent or active generation", err)
				}
			}
			if i >= MaxRetainedSnapshots {
				if _, err := os.Stat(filepath.Join(root, "snapshots", history[0].Snapshot)); !os.IsNotExist(err) {
					t.Fatal("did not prune oldest generation", err)
				}
			}
		}
		if got := mirrorPublish(t, source, origin); got != latest {
			t.Fatal("unchanged inventory advanced publisher")
		}
	}
	if got := mirrorSync(t, upstream.URL, lagging); got != history[len(history)-1] {
		t.Fatal("lagging mirror did not recover after upstream history was pruned")
	}
	for _, root := range []string{origin, mirror, replica, lagging} {
		response := httptest.NewRecorder()
		NewHandler(root).ServeHTTP(response, httptest.NewRequest("GET", "/v1/episodes/"+key+"/segments", nil))
		if response.Code != 404 {
			t.Fatalf("withdrawn document served after rolling retention: %d", response.Code)
		}
	}
}

func fillRetention(t *testing.T) (string, string, []Pointer) {
	t.Helper()
	source, root := t.TempDir(), t.TempDir()
	key := strings.Repeat("a", 64)
	var pointers []Pointer
	for i := 0; i < MaxRetainedSnapshots; i++ {
		mirrorWrite(t, source, key, strings.Repeat("\n", i))
		pointers = append(pointers, mirrorPublish(t, source, root))
	}
	return source, root, pointers
}

func TestRetentionPreservesUnknownUnverifiedAndUnrelated(t *testing.T) {
	for _, mode := range []string{"manifest", "changes", "document", "extraFile", "extraDocument", "symlink", "unknown", "pending"} {
		t.Run(mode, func(t *testing.T) {
			source, root, pointers := fillRetention(t)
			first := filepath.Join(root, "snapshots", pointers[0].Snapshot)
			key := strings.Repeat("a", 64)
			sentinel := filepath.Join(root, "unrelated.txt")
			if err := os.WriteFile(sentinel, []byte("keep root data"), 0600); err != nil {
				t.Fatal(err)
			}
			preserve := first
			switch mode {
			case "manifest", "changes", "document":
				preserve = filepath.Join(first, mode+".json")
				if mode == "document" {
					preserve = filepath.Join(first, "documents", key+".json")
				}
				if err := os.WriteFile(preserve, []byte("corrupt, do not delete"), 0600); err != nil {
					t.Fatal(err)
				}
			case "extraFile", "extraDocument":
				preserve = filepath.Join(first, "unrelated.txt")
				if mode == "extraDocument" {
					preserve = filepath.Join(first, "documents", "unrelated.txt")
				}
				if err := os.WriteFile(preserve, []byte("keep generation data"), 0600); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				preserve = filepath.Join(first, "documents", key+".json")
				if err := os.Remove(preserve); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(sentinel, preserve); err != nil {
					t.Skip(err)
				}
			case "unknown":
				data, err := os.ReadFile(filepath.Join(root, retentionFile))
				if err != nil {
					t.Fatal(err)
				}
				var state retentionState
				if err := json.Unmarshal(data, &state); err != nil {
					t.Fatal(err)
				}
				state.Active = state.Active[1:]
				data, _ = json.Marshal(state)
				if err := os.WriteFile(filepath.Join(root, retentionFile), data, 0600); err != nil {
					t.Fatal(err)
				}
			case "pending":
				mirrorWrite(t, source, key, strings.Repeat("\n", MaxRetainedSnapshots))
				pending := mirrorPublish(t, source, root)
				preserve = filepath.Join(root, "snapshots", pending.Snapshot)
				// Model a crash between installing complete files and activating the pointer.
				data, _ := json.Marshal(pointers[len(pointers)-1])
				if err := writeAtomic(root, "current.json", data); err != nil {
					t.Fatal(err)
				}
			}
			before := retentionTree(t, preserve)
			mirrorWrite(t, source, key, strings.Repeat("\n", MaxRetainedSnapshots+1))
			latest := mirrorPublish(t, source, root)
			if latest.Revision != pointers[len(pointers)-1].Revision+1 {
				t.Fatal("did not advance around preserved data")
			}
			if after := retentionTree(t, preserve); !bytes.Equal(before, after) {
				t.Fatal("modified unknown, unverified, pending, or unrelated data")
			}
			if got, err := os.ReadFile(sentinel); err != nil || string(got) != "keep root data" {
				t.Fatal("modified unrelated root file", err)
			}
			if _, err := os.Stat(filepath.Join(root, "snapshots", pointers[1].Snapshot)); !os.IsNotExist(err) {
				t.Fatal("did not prune next verified old generation", err)
			}
		})
	}
}

func retentionTree(t *testing.T, name string) []byte {
	t.Helper()
	var result bytes.Buffer
	err := filepath.WalkDir(name, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fmt.Fprintf(&result, "%s %s\n", path, entry.Type())
		if entry.Type().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			result.Write(data)
		} else if entry.Type()&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			result.WriteString(target)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return result.Bytes()
}

func TestRetentionFailsClosedWithoutSafeCandidates(t *testing.T) {
	for _, mode := range []string{"unverified", "unknown", "malformedState", "symlinkState", "unknownEntry", "staging"} {
		t.Run(mode, func(t *testing.T) {
			source, root, pointers := fillRetention(t)
			switch mode {
			case "unverified":
				for _, pointer := range pointers[:len(pointers)-protectedSnapshots] {
					if err := os.WriteFile(filepath.Join(root, "snapshots", pointer.Snapshot, "unrelated.txt"), []byte("keep"), 0600); err != nil {
						t.Fatal(err)
					}
				}
			case "unknown":
				if err := os.Remove(filepath.Join(root, retentionFile)); err != nil {
					t.Fatal(err)
				}
			case "malformedState":
				if err := os.WriteFile(filepath.Join(root, retentionFile), []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
			case "symlinkState":
				if err := os.Remove(filepath.Join(root, retentionFile)); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(root, "current.json"), filepath.Join(root, retentionFile)); err != nil {
					t.Skip(err)
				}
			case "unknownEntry", "staging":
				name := filepath.Join(root, "snapshots", "unknown")
				if mode == "staging" {
					name = filepath.Join(root, ".stage-interrupted")
				}
				if err := os.Mkdir(name, 0700); err != nil {
					t.Fatal(err)
				}
				if mode == "staging" {
					if err := os.Remove(filepath.Join(root, retentionFile)); err != nil {
						t.Fatal(err)
					}
				}
			}
			before := retentionTree(t, filepath.Join(root, "snapshots"))
			key := strings.Repeat("a", 64)
			mirrorWrite(t, source, key, strings.Repeat("\n", MaxRetainedSnapshots))
			if _, err := Publish(source, root, mirrorValidator); err == nil {
				t.Fatal("advanced without safe retention capacity")
			}
			if got, _ := readPointer(root); got != pointers[len(pointers)-1] {
				t.Fatal("retention failure changed active pointer")
			}
			if after := retentionTree(t, filepath.Join(root, "snapshots")); !bytes.Equal(before, after) {
				t.Fatal("retention failure deleted data")
			}
			if mode == "staging" {
				if _, err := os.Stat(filepath.Join(root, ".stage-interrupted")); err != nil {
					t.Fatal("deleted pending staging directory", err)
				}
			}
		})
	}
}
