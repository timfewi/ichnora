package policy

import (
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestOpenTranscriptUsesCanonicalPath(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "native")
	if err := os.MkdirAll(filepath.Join(root, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(dir, "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	p := New(nil, map[string][]string{"claude": {root}}, "")
	for _, name := range []string{"session.jsonl", "session.json"} {
		path := filepath.Join(root, "nested", name)
		const sample = `{"type":"synthetic"}`
		if err := os.WriteFile(path, []byte(sample), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, input := range []string{path, filepath.Join(alias, "nested", name)} {
			f, err := p.OpenTranscript("claude", input)
			if err != nil {
				t.Fatal(err)
			}
			data, err := io.ReadAll(f)
			f.Close()
			if err != nil || string(data) != sample || f.Name() != path {
				t.Fatalf("read %q as %q: %q, %v", input, f.Name(), data, err)
			}
		}
	}
}

func TestOpenTranscriptRejectsUnsupportedFiles(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "regular.jsonl")
	text := filepath.Join(root, "unsupported.txt")
	link := filepath.Join(root, "link.jsonl")
	pipe := filepath.Join(root, "named-pipe.jsonl")
	for _, f := range []string{path, text} {
		if err := os.WriteFile(f, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	p := New(nil, map[string][]string{"claude": {root}}, "")
	for _, test := range []struct{ harness, input string }{
		{"claude", "regular.jsonl"}, {"claude", text}, {"claude", link}, {"claude", pipe}, {"codex", path},
	} {
		f, err := p.OpenTranscript(test.harness, test.input)
		if err == nil {
			f.Close()
			t.Fatalf("allowed %s transcript %q", test.harness, test.input)
		}
		if Reason(err) == "" {
			t.Fatalf("expected a policy denial: %v", err)
		}
	}
}
