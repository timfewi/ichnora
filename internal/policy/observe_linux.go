package policy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	"golang.org/x/sys/unix"
)

const (
	maxObservationBytes = 16 << 20
	maxDescendants      = 4096
	maxDepth            = 32
)

type scan struct {
	manifest *bytes.Buffer
	ctx      context.Context
	policy   *Policy
	root     string
	fd       int
	digest   hash.Hash
	entries  int
	bytes    int64
	scratch  []byte
}

// Observe pins the checkout and resolves each descendant from that descriptor.
// A denied descendant invalidates the entire tree. Never hash a partial list.
func (p *Policy) Observe(ctx context.Context, root, path, kind string) Reading {
	return p.observe(ctx, root, path, kind, nil)
}

// ProjectManifest decodes no commands. Supply exactly the bytes fingerprinted
// by this observation so a replacement cannot select different dependencies.
func (p *Policy) ProjectManifest(ctx context.Context, root string) ([]byte, Reading) {
	var buf bytes.Buffer
	r := p.observe(ctx, root, ".project-checks.json", "file", &buf)
	if r.Status != "ok" {
		return nil, r
	}
	return buf.Bytes(), r
}

func (p *Policy) observe(ctx context.Context, root, path, kind string, manifest *bytes.Buffer) Reading {
	if !ValidWatch(path, kind) {
		return Reading{Status: "denied"}
	}
	fd, err := unix.Openat2(unix.AT_FDCWD, root, &unix.OpenHow{Flags: unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS})
	if err != nil {
		return Reading{Status: "unavailable"}
	}
	defer unix.Close(fd)
	s := scan{manifest: manifest, ctx: ctx, policy: p, root: root, fd: fd, digest: sha256.New()}
	for dir := filepath.Dir(path); dir != "."; dir = filepath.Dir(dir) {
		if !s.allowed(dir) || !s.outsideNestedCheckout(dir) {
			return Reading{Status: "denied"}
		}
	}
	fmt.Fprintln(s.digest, "ichnora/1", kind)
	if status := s.visit(path, kind, 0); status != "" {
		return Reading{Status: status}
	}
	return Reading{Status: "ok", Fingerprint: fmt.Sprintf("%s/v1:%x", kind, s.digest.Sum(nil)), Bytes: s.bytes}
}

func (s *scan) open(path string, flags uint64) (int, error) {
	return unix.Openat2(s.fd, path, &unix.OpenHow{
		Flags:   flags | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV,
	})
}

func (s *scan) allowed(path string) bool {
	if _, bad := excludedComponent(path); bad || len(s.policy.exclusions) > 0 && s.policy.Excluded(filepath.Join(s.root, path)) {
		return false
	}
	_, bad := excludedFile(filepath.Base(path))
	return !bad
}

func (s *scan) outsideNestedCheckout(path string) bool {
	fd, err := s.open(path+"/.git", unix.O_PATH)
	if err == nil {
		unix.Close(fd)
	}
	return errors.Is(err, unix.ENOENT)
}

func (s *scan) visit(path, kind string, depth int) string {
	if depth > maxDepth || s.ctx.Err() != nil {
		return "scan_limit"
	}
	if !s.allowed(path) {
		return "denied"
	}
	// Inspect type before opening for data, including devices and FIFOs.
	fd, err := s.open(path, unix.O_PATH)
	if errors.Is(err, unix.ENOENT) {
		return "missing"
	}
	if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.EXDEV) {
		return "denied"
	}
	if err != nil {
		return "unavailable"
	}
	defer unix.Close(fd)
	var before, after unix.Stat_t
	if unix.Fstat(fd, &before) != nil {
		return "unavailable"
	}
	dir := before.Mode&unix.S_IFMT == unix.S_IFDIR
	if (!dir && before.Mode&unix.S_IFMT != unix.S_IFREG) || (depth == 0 && dir != (kind == "tree")) {
		return "unsupported"
	}
	if dir && !s.outsideNestedCheckout(path) {
		return "denied"
	}
	name := filepath.Base(path)
	fmt.Fprintf(s.digest, "%d:%s:%d:", len(name), name, before.Mode)
	if kind == "progress" {
		fmt.Fprint(s.digest, before.Ino, before.Size, before.Mtim)
		s.bytes = before.Size
	} else if status := s.hashNode(fd, path, dir, before.Size, depth); status != "" {
		return status
	}

	// Recheck the pathname as well as the pinned inode. A rename or
	// replacement during the read also invalidates the observation.
	end, err := s.open(path, unix.O_PATH)
	if err != nil {
		return "changing"
	}
	defer unix.Close(end)
	if unix.Fstat(end, &after) != nil || before.Ino != after.Ino || before.Ctim != after.Ctim ||
		before.Mtim != after.Mtim || before.Size != after.Size || before.Mode != after.Mode {
		return "changing"
	}
	return ""
}

// Open the pinned inode for data only after checking its type. Directory
// enumeration and file reads share one budget across the entire traversal.
func (s *scan) hashNode(fd int, path string, dir bool, size int64, depth int) string {
	pathFD := "/proc/self/fd/" + strconv.Itoa(fd)
	if !dir {
		return s.hashFile(pathFD, size)
	}
	f, err := os.OpenFile(pathFD, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NONBLOCK|unix.O_NOCTTY, 0)
	if err != nil {
		return "unavailable"
	}
	defer f.Close()
	names, err := f.Readdirnames(maxDescendants + 1 - s.entries)
	if err != nil && err != io.EOF {
		return "unavailable"
	}
	s.entries += len(names)
	if s.entries > maxDescendants {
		return "too_large"
	}
	slices.Sort(names)
	fmt.Fprintf(s.digest, "%d:", len(names))
	for _, child := range names {
		if status := s.visit(path+"/"+child, "", depth+1); status != "" {
			return status
		}
	}
	return ""
}

func (s *scan) hashFile(pathFD string, size int64) string {
	if size < 0 || size > maxObservationBytes-s.bytes {
		return "too_large"
	}
	fd, err := unix.Open(pathFD, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return "unavailable"
	}
	defer unix.Close(fd)
	fmt.Fprintf(s.digest, "%d:", size)
	var dest io.Writer = s.digest
	if s.manifest != nil {
		if size > 1<<20 {
			return "too_large"
		}
		dest = io.MultiWriter(dest, s.manifest)
	}
	// Files are hashed sequentially, so a tree needs only one read buffer.
	// Keep the extra byte to detect growth even on the final allowed file.
	if s.scratch == nil {
		capacity := int64(32 << 10)
		if s.entries == 0 {
			capacity = min(capacity, size+1)
		}
		s.scratch = make([]byte, capacity)
	}
	n, err := io.CopyBuffer(dest, io.LimitReader(regularFile(fd), size+1), s.scratch)
	if err != nil {
		return "unavailable"
	}
	if n != size {
		return "changing"
	}
	s.bytes += n
	return ""
}

// Pinned regular files need no registration with the runtime network poller.
type regularFile int

func (fd regularFile) Read(p []byte) (int, error) {
	for {
		n, err := unix.Read(int(fd), p)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return 0, err
		}
		if n == 0 {
			return 0, io.EOF
		}
		return n, nil
	}
}
