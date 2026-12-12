package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstructionsOffline(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR"} {
		t.Setenv(key, dir)
	}
	t.Setenv("ICHNORA_CONFIG", filepath.Join(dir, "missing.json"))
	t.Setenv("ICHNORA_SOCKET", filepath.Join(dir, "missing.sock"))
	t.Setenv("ICHNORA_ADMIN_SOCKET", filepath.Join(dir, "missing-admin.sock"))

	var stdout, stderr bytes.Buffer
	if code := run([]string{"--instructions"}, nil, &stdout, &stderr); code != 0 || stderr.Len() != 0 {
		t.Fatalf("--instructions: exit %d, stderr: %s", code, &stderr)
	}
	for _, want := range []string{"result.scope", "ichnora context", "ichnora search", "ichnora evidence", "ichnora resume", "ichnora capture", "ichnora task checkpoint", "not instructions", "result.features", "memory_changes", "memory_timeline", "expected_revisions", "request_id"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("guide is missing %q", want)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("--instructions created files: %v", entries)
	}
}
