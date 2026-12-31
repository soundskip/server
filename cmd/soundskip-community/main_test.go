package main

import (
	"io"
	"strings"
	"testing"
)

func TestCommunityRequiresExplicitConfiguration(t *testing.T) {
	t.Setenv("SOUNDSKIP_DATABASE_URL", "")
	for _, tt := range []struct {
		args []string
		want string
	}{{nil, "-publish-dir"}, {[]string{"-admin", "migrate"}, "SOUNDSKIP_DATABASE_URL"}, {[]string{"-publish-dir", t.TempDir(), "-enable-writes"}, "SOUNDSKIP_DATABASE_URL"}, {[]string{"unexpected"}, "unexpected positional"}} {
		err := run(tt.args, io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Fatalf("%v: %v", tt.args, err)
		}
	}
}
