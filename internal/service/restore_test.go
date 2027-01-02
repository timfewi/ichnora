package service

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestRestoreRequiresAnExistingConfigBeforeOpeningState(t *testing.T) {
	dir := t.TempDir()
	for _, k := range []string{"XDG_RUNTIME_DIR", "XDG_STATE_HOME", "XDG_CONFIG_HOME"} {
		t.Setenv(k, dir)
	}
	t.Setenv("ICHNORA_CONFIG", "")
	for _, path := range []string{"", filepath.Join(dir, "missing.json")} {
		var stderr bytes.Buffer
		if code := Restore(path, filepath.Join(dir, "backup.db"), &bytes.Buffer{}, &stderr); code != 2 {
			t.Errorf("missing configuration was not rejected: %d %s", code, stderr.String())
		}
		if _, err := os.Lstat(filepath.Join(dir, "ichnora")); !os.IsNotExist(err) {
			t.Fatalf("restore touched default state: %v", err)
		}
	}
}

func TestServiceRefusesEmptyDatabaseWhenRestoreArtifactsRemain(t *testing.T) {
	for _, artifact := range []string{DatabaseName + ".restore", DatabaseName + ".previous-recoverable", ".ichnora-restore-interrupted", DatabaseName + "-wal"} {
		t.Run(artifact, func(t *testing.T) {
			state := t.TempDir()
			if err := os.WriteFile(filepath.Join(state, artifact), []byte("synthetic recovery artifact"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := checkRestoreState(state); err == nil {
				t.Fatal("missing database and restore artifact accepted as fresh state")
			}
			if _, err := os.Stat(filepath.Join(state, DatabaseName)); !os.IsNotExist(err) {
				t.Fatal("checking recovery state created an empty database")
			}
		})
	}
}
