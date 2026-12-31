package upload

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestAWSDescendantPipesCannotDefeatTimeout(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SOUNDSKIP_FAKE_AWS_ROOT", root)
	t.Setenv("SOUNDSKIP_FAKE_AWS_HOLD_PIPE", "1")
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		b, err := os.ReadFile(filepath.Join(root, "child.pid"))
		if err != nil {
			return
		}
		pid, err := strconv.Atoi(string(b))
		if err != nil {
			return
		}
		process, err := os.FindProcess(pid)
		if err == nil {
			_ = process.Kill()
		}
	})
	a := AWS{Binary: binary, Bucket: "test-bucket", Timeout: 100 * time.Millisecond}
	start := time.Now()
	if _, err := a.Get(context.Background(), "key", MetadataLimit); err == nil {
		t.Fatal("expected timeout")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("output pipes exceeded timeout bound: %s", elapsed)
	}
}
