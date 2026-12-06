package policy

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// linuxOpenPath is Linux O_PATH, a descriptor that does not open the file for I/O.
const linuxOpenPath = 0x200000

// OpenTranscript returns a confined read-only descriptor whose Name is the
// canonical transcript path. The caller owns the descriptor.
func (p *Policy) OpenTranscript(harness, path string) (*os.File, error) {
	resolved, root, expected, err := p.transcriptPath(harness, path)
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(root, resolved)
	if err != nil || !filepath.IsLocal(rel) || rel == "." {
		return nil, deny("transcript cannot be opened within its session-source root")
	}
	entry, err := openTranscriptEntry(root, rel)
	if err != nil {
		return nil, err
	}
	defer entry.Close()
	st, err := entry.Stat()
	if err != nil || !st.Mode().IsRegular() || !os.SameFile(expected, st) {
		return nil, deny("transcript path changed during validation")
	}
	fdPath := procFD(entry)
	if actual, err := os.Readlink(fdPath); err != nil || actual != resolved {
		return nil, deny("transcript path changed during validation")
	}
	fd, err := syscall.Open(fdPath, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, deny("transcript cannot be opened for reading")
	}
	return os.NewFile(uintptr(fd), resolved), nil
}

func procFD(f *os.File) string {
	return "/proc/self/fd/" + strconv.FormatUint(uint64(f.Fd()), 10)
}

// openTranscriptEntry walks a clean, local suffix from a pinned directory
// without following symlinks or requiring directory listing permissions.
// The caller still verifies the final canonical name before opening for I/O:
// directories can move during the walk.
func openTranscriptEntry(root, rel string) (*os.File, error) {
	const pathFlags = linuxOpenPath | syscall.O_NOFOLLOW | syscall.O_CLOEXEC
	fd, err := syscall.Open(root, pathFlags|syscall.O_DIRECTORY, 0)
	if err != nil {
		return nil, deny("session-source root cannot be opened")
	}
	dir := os.NewFile(uintptr(fd), root)
	if actual, err := os.Readlink(procFD(dir)); err != nil || actual != root {
		dir.Close()
		return nil, deny("session-source root changed during validation")
	}
	parts := strings.Split(rel, string(filepath.Separator))
	for i, part := range parts {
		flags := pathFlags
		if i < len(parts)-1 {
			flags |= syscall.O_DIRECTORY
		}
		fd, err := syscall.Openat(int(dir.Fd()), part, flags, 0)
		dir.Close()
		if err != nil {
			return nil, deny("transcript cannot be opened within its session-source root")
		}
		dir = os.NewFile(uintptr(fd), part)
	}
	return dir, nil
}

// OpenSource revalidates the opened file descriptor against the resolved
// project path. It prevents a path swap between Source's policy check and the
// caller's read from redirecting the service outside the project.
func (p *Policy) OpenSource(root, rel string) (*os.File, error) {
	abs, err := p.Source(root, rel)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(abs)
	if err != nil {
		return nil, deny("source file cannot be opened")
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		f.Close()
		return nil, deny("source path is not a regular file")
	}
	target, err := os.Readlink("/proc/self/fd/" + strconv.FormatUint(uint64(f.Fd()), 10))
	rootPath, rootErr := filepath.EvalSymlinks(root)
	if err != nil || rootErr != nil || !filepath.IsAbs(target) || strings.HasSuffix(target, " (deleted)") ||
		filepath.Clean(target) != filepath.Clean(abs) || !Within(rootPath, filepath.Clean(target)) {
		f.Close()
		return nil, deny("source path changed during validation")
	}
	return f, nil
}
