package policy

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestOpenSourceKeepsValidatedFileDescriptor(t *testing.T) {
	base := t.TempDir()
	workspace := filepath.Join(base, "workspace")
	root := filepath.Join(workspace, "project")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "config.json")
	if err := os.WriteFile(path, []byte(`{"mode":"project"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(base, "private.json")
	if err := os.WriteFile(outside, []byte(`{"mode":"private"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	p := New([]string{workspace}, nil, "")
	f, err := p.OpenSource(root, "config.json")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, path); err != nil {
		t.Fatal(err)
	}
	content, err := io.ReadAll(f)
	if err != nil || string(content) != `{"mode":"project"}` {
		t.Fatalf("open descriptor changed after path replacement: %q, %v", content, err)
	}
	if _, err := p.OpenSource(root, "config.json"); err == nil {
		t.Fatal("an out-of-project symlink was accepted")
	}
}
