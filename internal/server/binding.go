package server

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/timfewi/ichnora/internal/policy"
)

// WorktreeBinding pins the directory selected by the operator at startup.
// A different inode at the same path does not inherit the binding.
type WorktreeBinding struct {
	root     string
	dir      *os.File
	identity os.FileInfo
}

func BindWorktree(p *policy.Policy, path string) (*WorktreeBinding, error) {
	root, err := p.EnrollRoot(path)
	if err != nil {
		return nil, fmt.Errorf("cannot bind read-only worktree: %w", err)
	}
	dir, err := os.Open(root)
	if err != nil {
		return nil, fmt.Errorf("cannot open read-only worktree: %w", err)
	}
	st, err := dir.Stat()
	if err != nil {
		dir.Close()
		return nil, fmt.Errorf("cannot stat read-only worktree: %w", err)
	}
	b := &WorktreeBinding{root: root, dir: dir, identity: st}
	if !b.matches(root) {
		b.Close()
		return nil, errors.New("read-only worktree changed during startup")
	}
	return b, nil
}

func (b *WorktreeBinding) Close() error { return b.dir.Close() }

func (b *WorktreeBinding) matches(cwd string) bool {
	if !policy.Within(b.root, cwd) {
		return false
	}
	canonical, err := filepath.EvalSymlinks(cwd)
	if err != nil || !policy.Within(b.root, canonical) {
		return false
	}
	st, err := os.Stat(cwd)
	if err != nil || !st.IsDir() {
		return false
	}
	root, err := os.Lstat(b.root)
	return err == nil && root.IsDir() && os.SameFile(b.identity, root)
}
