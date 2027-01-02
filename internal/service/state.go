//go:build (linux && !android) || (darwin && !ios)

package service

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/timfewi/ichnora/internal/config"
	"github.com/timfewi/ichnora/internal/policy"
)

// DatabaseName is the database file in the service state directory.
const DatabaseName = "ichnora.db"

// prepareState creates the private state directory and takes its exclusive
// lock, shared by the service and offline maintenance. The returned path is
// the canonical directory that was validated and locked.
func prepareState(cfg config.Config) (string, *os.File, error) {
	dir := filepath.Clean(cfg.StateDir)
	if !filepath.IsAbs(dir) {
		return "", nil, errors.New("state directory must be absolute")
	}
	if policy.Within("/nix/store", dir) {
		return "", nil, errors.New("state directory must be outside the Nix store")
	}
	for _, w := range cfg.WorkspaceRoots {
		w = filepath.Clean(w)
		if policy.Within(w, dir) || policy.Within(dir, w) {
			return "", nil, errors.New("state directory must be outside the workspace roots")
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, err
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", nil, err
	}
	if policy.Within("/nix/store", resolved) {
		return "", nil, errors.New("state directory must be outside the Nix store")
	}
	for _, w := range cfg.WorkspaceRoots {
		if canonical, err := filepath.EvalSymlinks(w); err == nil {
			w = canonical
		} else {
			w = filepath.Clean(w)
		}
		if policy.Within(w, resolved) || policy.Within(resolved, w) {
			return "", nil, errors.New("state directory must be outside the workspace roots")
		}
	}
	if err := os.Chmod(resolved, 0o700); err != nil {
		return "", nil, err
	}
	lock, err := os.OpenFile(filepath.Join(resolved, "lock"), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return "", nil, err
	}
	st, err := lock.Stat()
	if err != nil || !st.Mode().IsRegular() {
		lock.Close()
		return "", nil, errors.New("state lock is not a regular file")
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return "", nil, errors.New("the state directory is locked by a running service or maintenance command")
		}
		return "", nil, fmt.Errorf("cannot lock the state directory: %w", err)
	}
	return resolved, lock, nil
}
