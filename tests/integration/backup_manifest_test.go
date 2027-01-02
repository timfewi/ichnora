package integration

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/core"
	"github.com/timfewi/ichnora/internal/service"
	"github.com/timfewi/ichnora/internal/store"
)

func readManifest(t *testing.T, backup string) store.BackupManifest {
	t.Helper()
	var info store.BackupManifest
	data, err := os.ReadFile(store.ManifestPath(backup))
	if err != nil || json.Unmarshal(data, &info) != nil {
		t.Fatalf("manifest: %v", err)
	}
	return info
}

func resealFixture(t *testing.T, backup string) {
	t.Helper()
	info := readManifest(t, backup)
	if err := os.Remove(store.ManifestPath(backup)); err != nil {
		t.Fatal(err)
	}
	if err := store.SealSnapshot(backup, info.Schema); err != nil {
		t.Fatal(err)
	}
}

func damageSnapshot(t *testing.T, backup, query string) {
	t.Helper()
	db, err := sql.Open("ichnora_sqlite3", backup)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(query); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	resealFixture(t, backup)
}

func TestBackupManifestAndStagedIntegrity(t *testing.T) {
	for _, tc := range []struct{ name, damage, want string }{
		{"checksum", "", "checksum"},
		{"schema", "", "schema does not match"},
		{"missing manifest", "", "missing backup manifest"},
		{"missing file", "", "no such file"},
		{"bad reference", "UPDATE refs SET detail='{bad'", "invalid stored record"},
		{"wrong reference", "UPDATE refs SET detail='{}'", "invalid stored record"},
		{"progress", "UPDATE tasks SET progress_ref='null'", "invalid stored record"},
		{"progress digest", `UPDATE tasks SET progress_ref='{"path":"notes","sha256":"bad"}'`, "invalid stored record"},
		{"corrupt alternatives", `UPDATE claims SET alternatives='[null]'`, "invalid stored record"},
		{"offset date", `UPDATE claims SET valid_from='2026-03-01T10:00:00+12:00'`, "invalid stored record"},
		{"journal time", `UPDATE claim_changes SET recorded_at='yesterday'`, "invalid stored record"},
		{"null constraint", `UPDATE checkpoints SET body='{"constraints":[null]}'`, "invalid stored record"},
		{"damaged verification", `UPDATE checkpoints SET body='{"verification":[null]}'`, "invalid stored record"},
		{"bad date", `UPDATE claims SET review_due_at='tomorrow'`, "invalid stored record"},
		{"missing checkpoint", `INSERT INTO refs (claim_id,role,kind,ref) SELECT id,'support','checkpoint','ckp_missing' FROM claims`, "invalid stored record"},
		{"broken roots", `INSERT INTO refs (claim_id,role,kind,ref,root) SELECT id,'support','turn','trn_missing','[false]' FROM claims`, "invalid stored record"},
		{"checkpoint", "UPDATE checkpoints SET body='[]'", "invalid stored record"},
		{"journal status", "UPDATE claim_changes SET status='disputed'", "change journal"},
		{"journal missing", "DELETE FROM claim_changes", "change journal"},
		{"task journal", "DELETE FROM task_changes", "change journal"},
		{"revision gap", "UPDATE tasks SET revision=revision+1", "revision or state history"},
		{"state history", "UPDATE tasks SET state='completed'", "revision or state history"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, nil)
			e.must(e.alpha, "", "task", "create", "--title", "Release")
			e.captureIDs(e.alpha, contract.ClaimInput{Title: "Stored evidence", Kind: "decision", Depends: []contract.Ref{{Kind: "file", Path: "parser/cache.go"}}})
			backup := filepath.Join(e.root, "saved.db")
			var info core.BackupResult
			e.must(e.root, "", "backup", backup).into(t, &info)
			e.stop()
			manifest := readManifest(t, backup)
			st, err := os.Stat(info.Manifest)
			if err != nil || st.Mode().Perm() != 0600 || manifest.Format != "ichnora.backup/1" || manifest.Bytes != info.Bytes || manifest.Schema < 4 || len(manifest.SHA256) != 64 || manifest.CreatedAt == "" {
				t.Fatalf("backup: %+v %+v", info, manifest)
			}
			switch tc.name {
			case "checksum", "schema":
				if tc.name == "schema" {
					manifest.Schema++
				} else {
					manifest.SHA256 = strings.Repeat("0", 64)
				}
				data, _ := json.Marshal(manifest)
				if err := os.WriteFile(info.Manifest, data, 0600); err != nil {
					t.Fatal(err)
				}
			case "missing manifest":
				if err := os.Remove(info.Manifest); err != nil {
					t.Fatal(err)
				}
			case "missing file":
				if err := os.Remove(backup); err != nil {
					t.Fatal(err)
				}
			default:
				damageSnapshot(t, backup, tc.damage)
			}
			target := filepath.Join(e.state, service.DatabaseName)
			before, err := os.ReadFile(target)
			if err != nil {
				t.Fatal(err)
			}
			var stderr bytes.Buffer
			if code := service.Restore(e.cfgPath, backup, &bytes.Buffer{}, &stderr); code == 0 || !strings.Contains(stderr.String(), tc.want) {
				t.Fatalf("want %q got %d %s", tc.want, code, stderr.String())
			}
			after, err := os.ReadFile(target)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("failed restore touched current state: %v", err)
			}
		})
	}
}

func TestRestoreInvalidatesCursorsAndReceipts(t *testing.T) {
	e := newEnv(t, nil)
	var created contract.TaskResult
	e.must(e.alpha, "", "task", "create", "--title", "Release").into(t, &created)
	args := []string{"task", "checkpoint", created.Task.ID, "--expected-revision", "1", "--request-id", "key", "--checkpoint-stdin"}
	e.must(e.alpha, `{"objective":"review"}`, args...)
	id := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Review one", Depends: []contract.Ref{{Kind: "file", Path: "parser/cache.go"}}}, contract.ClaimInput{Kind: "decision", Title: "Review two"})[0]
	page := e.search(e.alpha, "Review", "--limit", "1")
	if page.NextCursor == "" {
		t.Fatal("missing cursor")
	}
	var preview core.RetentionResult
	e.must(e.root, "", "retention", "preview", "--selector", "claim", "--target", id).into(t, &preview)
	backup := filepath.Join(e.root, "snapshot.db")
	e.must(e.root, "", "backup", backup)
	e.stop()
	if err := os.Remove(filepath.Join(e.alpha, "parser/cache.go")); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	if code := service.Restore(e.cfgPath, backup, &bytes.Buffer{}, &stderr); code != 0 {
		t.Fatal(stderr.String())
	}
	e.start()
	var status core.StatusResult
	e.must(e.alpha, "", "status").into(t, &status)
	if status.Scope == nil || status.Scope.Project != "alpha" {
		t.Fatal("lost scope")
	}
	if r := e.cli(e.alpha, "", "search", "Review", "--limit", "1", "--cursor", page.NextCursor); r.errCode() != contract.CodeCursorExpired {
		t.Fatalf("old cursor survived: %s", r.Raw)
	}
	if r := e.cli(e.root, "", "retention", "apply", "--selector", "claim", "--target", id, "--confirm", preview.Confirm); r.errCode() != contract.CodeConflict {
		t.Fatal("old preview survived")
	}
	if r := e.cli(e.alpha, `{"objective":"review"}`, args...); r.errCode() != contract.CodeConflict || r.Error.CurrentRevision != 2 {
		t.Fatalf("old retry survived: %s", r.Raw)
	}
	var evidence contract.EvidenceResult
	e.must(e.alpha, "", "evidence", id).into(t, &evidence)
	if evidence.Applicability != "unknown" {
		t.Fatalf("missing source: %+v", evidence)
	}
	var r contract.ResumeResult
	e.must(e.alpha, "", "resume", created.Task.ID).into(t, &r)
	if r.Task.Revision != 2 || len(r.Lines) == 0 || r.Lines[0].Text != "review" {
		t.Fatalf("lost revision: %+v", r)
	}
}
