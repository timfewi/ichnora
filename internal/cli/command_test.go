package cli

import (
	"bytes"
	"flag"
	"slices"
	"strings"
	"testing"
)

func TestEmptyPathFlagsCannotSelectImplicitService(t *testing.T) {
	dir := t.TempDir()
	for _, k := range []string{"XDG_RUNTIME_DIR", "XDG_STATE_HOME", "XDG_CONFIG_HOME"} {
		t.Setenv(k, dir)
	}
	t.Setenv("ICHNORA_CONFIG", "")
	t.Setenv("ICHNORA_SOCKET", "")
	t.Setenv("ICHNORA_ADMIN_SOCKET", "")
	for _, args := range [][]string{{"status", "--config="}, {"status", "--socket", ""}, {"projects", "--admin-socket="}} {
		var out, stderr bytes.Buffer
		if code := Run(args, nil, &out, &stderr); code != 2 || out.Len() != 0 || !strings.Contains(stderr.String(), "empty path") {
			t.Errorf("%q: code %d, stdout %q, stderr %q", args, code, out.String(), stderr.String())
		}
	}
}

func TestInterleavedFlags(t *testing.T) {
	c := command{
		flags: flag.NewFlagSet("search", flag.ContinueOnError),
		args:  []string{"--file", "one.go", "cache", "--max-bytes", "4096", "keys", "--file", "two.go"},
	}
	c.registerFlags()
	var files list
	c.flags.Var(&files, "file", "file filter")
	pos, ok := c.parse()
	if !ok || !slices.Equal(pos, []string{"cache", "keys"}) || c.maxBytes != 4096 || !slices.Equal(files, list{"one.go", "two.go"}) {
		t.Fatalf("parse: ok=%v args=%q max-bytes=%d files=%q", ok, pos, c.maxBytes, files)
	}
}
