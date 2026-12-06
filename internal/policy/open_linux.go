package policy

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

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
