package main

import (
	"bytes"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"testing"
)

func TestRunRejectsInvalidArgumentsAndConfiguration(t *testing.T) {
	badDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(badDir, "bad.json"), []byte(`{"version":1}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"no directory", nil},
		{"unknown flag", []string{"-unknown"}},
		{"missing flag value", []string{"-dir"}},
		{"extra argument", []string{"-dir", t.TempDir(), "extra"}},
		{"missing directory", []string{"-dir", filepath.Join(t.TempDir(), "missing")}},
		{"invalid annotation", []string{"-dir", badDir}},
		{"invalid listen address", []string{"-dir", t.TempDir(), "-addr", "invalid:address:format"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := run(tc.args, &bytes.Buffer{}); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestRunHelp(t *testing.T) {
	var output bytes.Buffer
	if err := run([]string{"-h"}, &output); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("help error = %v", err)
	}
	for _, flag := range []string{"-dir", "-addr"} {
		if !bytes.Contains(output.Bytes(), []byte(flag)) {
			t.Errorf("help missing %s", flag)
		}
	}
}
