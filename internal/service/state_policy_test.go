package service

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/timfewi/ichnora/internal/config"
)

func TestPrepareStateRejectsSymlinkIntoWorkspace(t *testing.T) {
	base := t.TempDir()
	workspace := filepath.Join(base, "code")
	project := filepath.Join(workspace, "project")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(base, "state-link")
	if err := os.Symlink(project, alias); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{StateDir: alias, WorkspaceRoots: []string{workspace}}
	_, lock, err := prepareState(cfg)
	if err == nil {
		if lock != nil {
			lock.Close()
		}
		t.Fatal("state directory symlink into workspace was accepted")
	}
	if _, statErr := os.Stat(filepath.Join(project, "lock")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("private lock was created inside workspace: %v", statErr)
	}
}

func TestPrepareStateReturnsLockedCanonicalDirectory(t *testing.T) {
	base := t.TempDir()
	stateDir := filepath.Join(base, "state")
	if err := os.Mkdir(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(base, "state-link")
	if err := os.Symlink(stateDir, alias); err != nil {
		t.Fatal(err)
	}
	resolved, lock, err := prepareState(config.Config{StateDir: alias})
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	want, err := filepath.EvalSymlinks(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if resolved != want || lock.Name() != filepath.Join(want, "lock") {
		t.Fatalf("state path %q and lock %q must share the canonical directory %q", resolved, lock.Name(), want)
	}
}
