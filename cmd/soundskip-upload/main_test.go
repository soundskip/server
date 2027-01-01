package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestUploadRequiresExplicitConfirmation(t *testing.T) {
	var out, errOut bytes.Buffer
	err := run(context.Background(), []string{"-dir", "not-read", "-bucket", "test-bucket"}, &out, &errOut)
	if err == nil || !strings.Contains(err.Error(), "-confirm-upload") || out.Len() != 0 {
		t.Fatal(err, out.String())
	}
}

func TestHelp(t *testing.T) {
	var b bytes.Buffer
	if err := run(context.Background(), []string{"-help"}, &b, &b); err != nil || !strings.Contains(b.String(), "confirm-upload") {
		t.Fatal(err, b.String())
	}
}

func TestInvalidArguments(t *testing.T) {
	for _, args := range [][]string{{}, {"-dir", "x", "-bucket", "test", "extra"}, {"-dir", "x", "-bucket", "test", "-timeout", "0"}, {"-dir", "x", "-bucket", "test", "-confirm-upload", "-endpoint-url", "http://example.com"}} {
		var b bytes.Buffer
		if err := run(context.Background(), args, &b, &b); err == nil {
			t.Fatal(args)
		}
	}
}
