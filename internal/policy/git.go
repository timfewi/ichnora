package policy

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// PrimaryCheckout recognizes an ordinary Git checkout or a linked worktree
// whose Git metadata points back to it. It never runs Git or loads Git config.
func (p *Policy) PrimaryCheckout(checkout string) string {
	marker := filepath.Join(checkout, ".git")
	if gitDirectory(marker) {
		return checkout
	}
	line := gitMetadata(marker)
	gitdir, ok := strings.CutPrefix(line, "gitdir: ")
	if !ok || gitdir == "" {
		return ""
	}
	gitdir = relativeTo(checkout, gitdir)
	common := filepath.Dir(filepath.Dir(gitdir))
	primary := filepath.Dir(common)
	if filepath.Base(filepath.Dir(gitdir)) != "worktrees" || filepath.Base(common) != ".git" {
		if p.standaloneGitDirectory(gitdir) {
			return checkout
		}
		return ""
	}
	if p.AllowedCheckout(primary) != nil || !gitDirectory(common) || !gitDirectory(gitdir) {
		return ""
	}
	commonRef := gitMetadata(filepath.Join(gitdir, "commondir"))
	backRef := gitMetadata(filepath.Join(gitdir, "gitdir"))
	if commonRef == "" || relativeTo(gitdir, commonRef) != common ||
		backRef == "" || relativeTo(gitdir, backRef) != marker {
		return ""
	}
	return primary
}

func (p *Policy) standaloneGitDirectory(gitdir string) bool {
	if p.Excluded(gitdir) {
		return false
	}
	allowed := p.AllowedCheckout(gitdir) == nil
	for dir := filepath.Dir(gitdir); !allowed && dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if filepath.Base(dir) == "modules" && filepath.Base(filepath.Dir(dir)) == ".git" {
			allowed = p.AllowedCheckout(filepath.Dir(filepath.Dir(dir))) == nil
			break
		}
	}
	if !allowed || !gitDirectory(gitdir) {
		return false
	}
	_, err := os.Lstat(filepath.Join(gitdir, "commondir"))
	return errors.Is(err, os.ErrNotExist)
}

func relativeTo(base, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(base, path)
}

func gitDirectory(path string) bool {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return false
	}
	head, err := os.Lstat(filepath.Join(path, "HEAD"))
	return err == nil && head.Mode().IsRegular()
}

func gitMetadata(path string) string {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return ""
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	const maxBytes = 4096
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil || len(data) > maxBytes {
		return ""
	}
	line := strings.TrimRight(string(data), "\r\n")
	if strings.ContainsAny(line, "\x00\r\n") {
		return ""
	}
	return line
}
