package policy

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"hash"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestTreeObservation(t *testing.T) {
	root := t.TempDir()
	p := New([]string{root}, "")
	path := filepath.Join(root, "src")
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Mkdir(path, 0755))
	read := func() Reading { return p.Observe(t.Context(), root, "src", "tree") }
	empty := read()
	a := path + "/a"
	must(os.WriteFile(a, []byte("ab"), 0644))
	first := read()
	must(os.Chmod(a, 0755))
	mode := read()
	must(os.Rename(a, path+"/b"))
	renamed := read()
	must(os.WriteFile(path+"/b", []byte("ba"), 0755))
	if empty.Status != "ok" || empty == first || first == mode || mode == renamed || renamed == read() {
		t.Fatal("missing tree change")
	}
	must(os.Symlink("b", a))
	if read().Status != "denied" {
		t.Fatal("link")
	}
	must(os.Remove(a))
	must(unix.Mkfifo(a, 0600))
	if read().Status != "unsupported" {
		t.Fatal("fifo")
	}
	must(os.Remove(a))
	must(os.WriteFile(a, nil, 0600))
	must(os.Truncate(a, 17<<20))
	if read().Status != "too_large" {
		t.Fatal("size")
	}
	for _, key := range []string{"../a", "/etc/passwd", "src/../b", "src/.env", ".git/config"} {
		if p.Observe(t.Context(), root, key, "file").Status != "denied" {
			t.Fatal(key)
		}
	}
}

// Build the v1 wire image independently of the scanner. Include an empty
// file, a colon in a name and a NUL in the payload to exercise framing.
func TestObservationV1(t *testing.T) {
	root := t.TempDir()
	p := New([]string{root}, "")
	dir := filepath.Join(root, "src")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for name, payload := range map[string]string{"z": "", "a:b": "a\x00b"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(payload), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ path, kind, wire string }{
		{"src/a:b", "file", "3:a:b:33152:3:a\x00b"},
		{"src", "tree", "3:src:16832:2:3:a:b:33152:3:a\x00b1:z:33152:0:"},
	} {
		got := p.Observe(t.Context(), root, tc.path, tc.kind)
		want := sha256.Sum256([]byte("ichnora/1 " + tc.kind + "\n" + tc.wire))
		if got.Status != "ok" || got.Fingerprint != fmt.Sprintf("%s/v1:%x", tc.kind, want) || got.Bytes != 3 {
			t.Errorf("%s: %+v", tc.path, got)
		}
	}
}

// Replace a pathname exactly after type validation, before reading data.
// The pinned inode is safe to read, but its result must never look current.
type replaceOnWrite struct {
	hash.Hash
	replace func()
}

func (h *replaceOnWrite) Write(p []byte) (int, error) {
	if h.replace != nil {
		h.replace()
		h.replace = nil
	}
	return h.Hash.Write(p)
}

func TestObservationDetectsReplacement(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "input")
	if err := os.WriteFile(path, []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Open(root, unix.O_DIRECTORY|unix.O_PATH|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	sum := &replaceOnWrite{Hash: sha256.New(), replace: func() {
		if err := os.Rename(path, path+".old"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("other"), 0600); err != nil {
			t.Fatal(err)
		}
	}}
	s := scan{ctx: t.Context(), root: root, fd: fd, policy: New([]string{root}, ""), digest: sum}
	if got := s.visit("input", "file", 0); got != "changing" {
		t.Fatal(got)
	}
	want := sha256.Sum256([]byte("5:input:33152:5:first"))
	if !bytes.Equal(sum.Sum(nil), want[:]) {
		t.Fatal("read replacement instead of the pinned input")
	}
}

func TestObservationBoundaries(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src")
	nested := filepath.Join(src, "nested")
	private := filepath.Join(root, "private")
	for _, path := range []string{filepath.Join(nested, ".git"), private, filepath.Join(root, "deep", strings.Repeat("x/", maxDepth+1))} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	p := New([]string{root}, "", private)
	for _, tc := range []struct{ path, kind, status string }{
		{"src", "tree", "denied"},
		{"src/nested/missing", "file", "denied"},
		{"private", "tree", "denied"},
		{"private/missing", "file", "denied"},
		{"deep", "tree", "scan_limit"},
		{"other", "file", "missing"},
		{"a\nb", "file", "denied"},
	} {
		if r := p.Observe(t.Context(), root, tc.path, tc.kind); r.Status != tc.status || r.Fingerprint != "" || r.Bytes != 0 {
			t.Fatal(tc.path, r)
		}
	}
	log := filepath.Join(root, "output")
	if err := os.WriteFile(log, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(log, maxObservationBytes+1); err != nil {
		t.Fatal(err)
	}
	if r := p.Observe(t.Context(), root, "output", "progress"); r.Status != "ok" || r.Bytes != maxObservationBytes+1 {
		t.Fatal(r)
	}
	if r := p.Observe(t.Context(), root, "output", "file"); r.Status != "too_large" {
		t.Fatal(r)
	}
}
