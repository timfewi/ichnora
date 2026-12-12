package policy

import (
	"io"
	"os"
	"path/filepath"
	"strings"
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
	p := New([]string{workspace}, "")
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

func TestExcludedFileMatchesPolicyGlobs(t *testing.T) {
	names := []string{"ordinary.go", "source.tar.gz", "résumé", "foo\xff.db", ".envrc", ".tar."}
	for _, rule := range excludedFiles {
		for _, replacement := range []string{"", "local", "α", "\xff"} {
			names = append(names, strings.ReplaceAll(rule.pattern, "*", replacement))
		}
	}
	for _, name := range names {
		want := ""
		for _, rule := range excludedFiles {
			ok, err := filepath.Match(rule.pattern, name)
			if err != nil {
				t.Fatal(err)
			}
			if ok {
				want = rule.category
				break
			}
		}
		if got, blocked := excludedFile(name); got != want || blocked != (want != "") {
			t.Errorf("%q: got %q blocked=%t, want %q", name, got, blocked, want)
		}
	}
}
