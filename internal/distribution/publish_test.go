package distribution

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPublishNoopTombstonesAndEmptyGeneration(t *testing.T) {
	source, root := t.TempDir(), t.TempDir()
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	mirrorWrite(t, source, a, "")
	mirrorWrite(t, source, b, "")
	first := mirrorPublish(t, source, root)
	if got := mirrorPublish(t, source, root); got != first {
		t.Fatal("identical content advanced revision")
	}
	for _, key := range []string{a, b} {
		if err := os.Remove(filepath.Join(source, key+".json")); err != nil {
			t.Fatal(err)
		}
	}
	second := mirrorPublish(t, source, root)
	if second.Revision != 2 {
		t.Fatalf("revision = %d", second.Revision)
	}
	manifest, _, err := readManifest(root, second)
	if err != nil || len(manifest.Entries) != 0 || manifest.Entries == nil || manifest.Parent != first.Snapshot {
		t.Fatalf("empty manifest = %#v: %v", manifest, err)
	}
	data, err := os.ReadFile(filepath.Join(root, "snapshots", second.Snapshot, "changes.json"))
	if err != nil {
		t.Fatal(err)
	}
	var changes Changes
	if err := strictJSON(data, &changes); err != nil || len(changes.Deletes) != 2 || changes.Deletes[0] != a || changes.Deletes[1] != b || changes.Upserts == nil {
		t.Fatalf("tombstones = %#v: %v", changes, err)
	}
	if _, err := os.Stat(filepath.Join(root, "snapshots", first.Snapshot, "documents", a+".json")); err != nil {
		t.Fatal("old immutable generation was removed", err)
	}
}

func TestPublishRejectsChangingSourceWithoutActivation(t *testing.T) {
	source, root := t.TempDir(), t.TempDir()
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	mirrorWrite(t, source, a, "")
	first := mirrorPublish(t, source, root)
	mirrorWrite(t, source, a, "\n")
	mutated := false
	validate := func(data []byte) (string, error) {
		if !mutated {
			mutated = true
			mirrorWrite(t, source, b, "")
		}
		return mirrorValidator(data)
	}
	if _, err := Publish(source, root, validate); err == nil {
		t.Fatal("activated a source whose file set changed during capture")
	}
	if got, err := readPointer(root); err != nil || got != first {
		t.Fatalf("failed capture changed pointer: %#v %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(source, ".soundskip-publish.lock")); !os.IsNotExist(err) {
		t.Fatal("source lock leaked", err)
	}
	if _, err := os.Stat(filepath.Join(root, ".lock")); !os.IsNotExist(err) {
		t.Fatal("output lock leaked", err)
	}
}

func TestPublishRejectsChangedBytesDuringCapture(t *testing.T) {
	source, root := t.TempDir(), t.TempDir()
	a := strings.Repeat("a", 64)
	mirrorWrite(t, source, a, "")
	validate := func(data []byte) (string, error) {
		mirrorWrite(t, source, a, "\n")
		return mirrorValidator(data)
	}
	if _, err := Publish(source, root, validate); err == nil {
		t.Fatal("activated changed source bytes")
	}
	if _, err := os.Stat(filepath.Join(root, "current.json")); !os.IsNotExist(err) {
		t.Fatal("activated incomplete snapshot", err)
	}
}

func TestPublishSourceAndOutputSafety(t *testing.T) {
	for _, name := range []string{"unexpected.txt", "not-a-key.json", strings.Repeat("a", 64) + ".JSON"} {
		t.Run(name, func(t *testing.T) {
			source := t.TempDir()
			if err := os.WriteFile(filepath.Join(source, name), []byte(`{}`), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := Publish(source, t.TempDir(), mirrorValidator); err == nil {
				t.Fatal("accepted unsupported source file")
			}
		})
	}
	source, root, outside := t.TempDir(), t.TempDir(), t.TempDir()
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	mirrorWrite(t, source, a, "")
	if err := os.Symlink(filepath.Join(source, a+".json"), filepath.Join(source, b+".json")); err != nil {
		t.Skip(err)
	}
	if _, err := Publish(source, root, mirrorValidator); err == nil {
		t.Fatal("accepted source document symlink")
	}
	if err := os.Remove(filepath.Join(source, b+".json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "snapshots")); err != nil {
		t.Fatal(err)
	}
	if _, err := Publish(source, root, mirrorValidator); err == nil {
		t.Fatal("accepted output snapshots symlink")
	}
	files, err := os.ReadDir(outside)
	if err != nil || len(files) != 0 {
		t.Fatalf("wrote outside root: %v %v", files, err)
	}
	if _, err := Publish(source, source, mirrorValidator); err == nil {
		t.Fatal("allowed overlapping directories")
	}
	if _, err := Publish(source, filepath.Join(source, "nested"), mirrorValidator); err == nil {
		t.Fatal("allowed nested output")
	}
}

func TestPublishRejectsOversizeAndMismatchedKeys(t *testing.T) {
	source := t.TempDir()
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	if err := os.WriteFile(filepath.Join(source, a+".json"), bytes.Repeat([]byte(" "), MaxDocumentBytes+1), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Publish(source, t.TempDir(), mirrorValidator); err == nil {
		t.Fatal("accepted oversized document")
	}
	if err := os.WriteFile(filepath.Join(source, a+".json"), mirrorDoc(b, ""), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Publish(source, t.TempDir(), mirrorValidator); err == nil {
		t.Fatal("accepted filename/document key mismatch")
	}
}

func TestPublicationAndSourceLocksSerializeInstances(t *testing.T) {
	source, root := t.TempDir(), t.TempDir()
	unlock, err := lockRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Publish(source, root, mirrorValidator); err == nil {
		t.Fatal("ignored another instance's root lock")
	}
	unlock()
	if err := os.Mkdir(filepath.Join(source, ".soundskip-publish.lock"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := Publish(source, root, mirrorValidator); err == nil {
		t.Fatal("ignored cooperating source writer lock")
	}
	if _, err := os.Stat(filepath.Join(source, ".soundskip-publish.lock")); err != nil {
		t.Fatal("removed another owner's source lock", err)
	}
}

func TestCaptureReleasesSourceLockAfterValidatorFailure(t *testing.T) {
	source, root := t.TempDir(), t.TempDir()
	key := strings.Repeat("a", 64)
	mirrorWrite(t, source, key, "")
	validate := func(data []byte) (string, error) {
		info, err := os.Stat(filepath.Join(source, ".soundskip-publish.lock"))
		if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
			t.Fatalf("source lock must be a private directory: %v %v", info, err)
		}
		return "", os.ErrInvalid
	}
	if _, err := Publish(source, root, validate); err == nil {
		t.Fatal("accepted validator failure")
	}
	for _, lock := range []string{filepath.Join(source, ".soundskip-publish.lock"), filepath.Join(root, ".lock")} {
		if _, err := os.Stat(lock); !os.IsNotExist(err) {
			t.Fatal("failed capture leaked owned lock", lock, err)
		}
	}
}

func TestInstallGenerationRejectsIncompleteSetAndImmutableConflict(t *testing.T) {
	source, root := t.TempDir(), t.TempDir()
	a := strings.Repeat("a", 64)
	mirrorWrite(t, source, a, "")
	pointer := mirrorPublish(t, source, root)
	manifest, manifestBytes, err := readManifest(root, pointer)
	if err != nil {
		t.Fatal(err)
	}
	changesBytes, err := os.ReadFile(filepath.Join(root, "snapshots", pointer.Snapshot, "changes.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := installGeneration(root, pointer, manifestBytes, changesBytes, map[string][]byte{}); err == nil {
		t.Fatal("activated incomplete document set")
	}
	if err := os.WriteFile(filepath.Join(root, "snapshots", pointer.Snapshot, "documents", a+".json"), []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := installGeneration(root, pointer, manifestBytes, changesBytes, map[string][]byte{a: mirrorDoc(a, "")}); err == nil {
		t.Fatal("silently overwrote corrupt immutable generation")
	}
	if len(manifest.Entries) != 1 {
		t.Fatal("bad fixture")
	}
}

func TestRetentionCapRequiresExplicitPruning(t *testing.T) {
	source, root := t.TempDir(), t.TempDir()
	key := strings.Repeat("a", 64)
	var first, latest Pointer
	for i := 0; i < MaxRetainedSnapshots; i++ {
		mirrorWrite(t, source, key, strings.Repeat("\n", i))
		latest = mirrorPublish(t, source, root)
		if i == 0 {
			first = latest
		}
	}
	if got := mirrorPublish(t, source, root); got != latest {
		t.Fatal("cap blocked a no-op publication")
	}
	mirrorWrite(t, source, key, strings.Repeat("\n", MaxRetainedSnapshots))
	if _, err := Publish(source, root, mirrorValidator); err == nil {
		t.Fatal("exceeded bounded generation storage")
	}
	if got, _ := readPointer(root); got != latest {
		t.Fatal("capacity failure changed active pointer")
	}
	if err := os.RemoveAll(filepath.Join(root, "snapshots", first.Snapshot)); err != nil {
		t.Fatal(err)
	}
	if got := mirrorPublish(t, source, root); got.Revision != latest.Revision+1 {
		t.Fatal("explicit pruning did not permit forward publication")
	}
}

func TestPublisherRefusesMirrorBoundRoot(t *testing.T) {
	source, root := t.TempDir(), t.TempDir()
	binding, _ := json.Marshal(upstreamBinding{Format: Format, Upstream: "https://example.invalid"})
	if err := os.WriteFile(filepath.Join(root, "upstream.json"), binding, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Publish(source, root, mirrorValidator); err == nil {
		t.Fatal("forked a mirror's revision stream")
	}
}
