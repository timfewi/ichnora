package core

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/timfewi/ichnora/internal/config"
	"github.com/timfewi/ichnora/internal/ingest"
	"github.com/timfewi/ichnora/internal/store"
)

func TestIngestionRechecksCollectionBeforeReadAndWrite(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cfg, err := (config.Config{StateDir: dir, AgentSocket: filepath.Join(dir, "agent.sock"), AdminSocket: filepath.Join(dir, "admin.sock"),
		SessionSources: map[string][]string{}}).WithDefaults()
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, filepath.Join(dir, "db.sqlite"), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO projects (id, name, enrolled, collect, recall, created_at)
			VALUES ('project', 'project', 0, 0, 0, 'now')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	c := New(st, cfg, make([]byte, 32), slog.New(slog.NewTextHandler(io.Discard, nil)))
	s := Scope{ProjectID: "project", Project: "project"}
	if n, err := c.ingestFile(ctx, "claude", ingest.Claude{}, s, "ses_test", filepath.Join(dir, "not-a-transcript.jsonl"), ingestOptions{requireCollection: true}); err != nil || n != 0 {
		t.Fatalf("disabled project transcript was read: n=%d err=%v", n, err)
	}
	cursorAdvanced := false
	if n, err := c.storeEvents(ctx, ingest.OpenCode{}, s, "ses_test", "plugin:opencode", nil, &ingest.State{}, ingestOptions{requireCollection: true},
		func(*sql.Tx, int64) error { cursorAdvanced = true; return nil }); err != nil || n != 0 {
		t.Fatalf("disabled project was ingested: n=%d err=%v", n, err)
	}
	if cursorAdvanced {
		t.Fatal("disabled project cursor advanced inside the writer transaction")
	}
	id, recorded, err := c.recordBoundary(ctx, "opencode", ingest.OpenCode{}, s, "session", hookPayload{OCSession: "session"}, boundary{label: "context"})
	if err != nil || id != "" || recorded {
		t.Fatalf("disabled project boundary was committed: id=%q recorded=%t err=%v", id, recorded, err)
	}
}
