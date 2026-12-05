package main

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
	lock, err := prepareState(cfg)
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
