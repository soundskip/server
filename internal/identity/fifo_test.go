package identity

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRenditionRejectsFIFO(t *testing.T) {
	if path := os.Getenv("SOUNDSKIP_TEST_FIFO"); path != "" {
		if id, err := Rendition(path); err == nil || !strings.Contains(err.Error(), "regular local file") || id != "" {
			t.Fatalf("FIFO: Rendition() = %q, %v", id, err)
		}
		return
	}
	mkfifo, err := exec.LookPath("mkfifo")
	if err != nil {
		t.Skip("mkfifo unavailable")
	}
	path := filepath.Join(t.TempDir(), "fifo")
	if output, err := exec.Command(mkfifo, path).CombinedOutput(); err != nil {
		t.Fatalf("mkfifo: %v: %s", err, output)
	}
	testBinary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// Opening a FIFO can block without a writer; a subprocess makes timeout enforceable.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, testBinary, "-test.run=^TestRenditionRejectsFIFO$")
	cmd.Env = append(os.Environ(), "SOUNDSKIP_TEST_FIFO="+path)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("FIFO validation: %v (timeout: %v): %s", err, ctx.Err(), output)
	}
}
