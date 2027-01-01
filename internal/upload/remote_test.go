package upload

import (
	"context"
	"strings"
	"testing"
)

func TestRemotePointerErrorsNeverWrite(t *testing.T) {
	for _, mode := range []string{"malformed", "missing-etag", "fork", "read-failure"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			p := fixture(t, root, 1, "", map[string][]byte{}, []string{})
			store := newMemory()
			object := Object{encoded(t, p), "etag"}
			switch mode {
			case "malformed":
				object.Data = []byte("invalid")
			case "missing-etag":
				object.ETag = ""
			case "fork":
				p.ManifestSHA256 = strings.Repeat("f", 64)
				p.Snapshot = "1-" + p.ManifestSHA256
				object.Data = encoded(t, p)
			case "read-failure":
				store.readFail = true
			}
			store.objects["current.json"] = object
			if _, err := Publish(context.Background(), store, Options{Root: root}); err == nil {
				t.Fatal("accepted remote pointer failure")
			}
			if len(store.writes) != 0 {
				t.Fatal("wrote after pointer failure")
			}
		})
	}
}

func TestExistingPointerCompareAndSwap(t *testing.T) {
	root := t.TempDir()
	p1 := fixture(t, root, 1, "", map[string][]byte{testKey: document(testKey)}, []string{})
	store := newMemory()
	opts := Options{Root: root}
	if _, err := Publish(context.Background(), store, opts); err != nil {
		t.Fatal(err)
	}
	fixture(t, root, 2, p1.Snapshot, map[string][]byte{}, []string{testKey})
	store.beforePointer = func() { store.objects["current.json"] = Object{[]byte("concurrent newer pointer"), "new-etag"} }
	if _, err := Publish(context.Background(), store, opts); err == nil {
		t.Fatal("replaced concurrent pointer despite ETag mismatch")
	}
	if string(store.objects["current.json"].Data) != "concurrent newer pointer" {
		t.Fatal("concurrent pointer overwritten")
	}
}
