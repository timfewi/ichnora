package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/timfewi/ichnora/internal/config"
	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/core"
	"github.com/timfewi/ichnora/internal/ingest"
)

func TestInvalidatingOpenCodeEventInvalidatesContainingTurn(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha, "--collect")
	const session = "invalidated-turn"
	message := map[string]any{"id": "message-1", "role": "user", "text": "unique phrase for invalidated turn search"}
	messageJSON, _ := json.Marshal(message)
	line, _ := json.Marshal(ingest.OpenCodeLine{SessionID: session, Directory: e.alpha, Message: messageJSON})
	events, err := (ingest.OpenCode{}).Parse(line, &ingest.State{})
	if err != nil || len(events) != 1 {
		t.Fatalf("parse fixture: %v %+v", err, events)
	}
	eventID := ingest.ID("evt_", ingest.ID("ses_", "opencode", session), events[0].NativeID)
	e.hook(e.alpha, "opencode", map[string]any{"event": "context", "sessionID": session, "directory": e.alpha, "messages": []any{message}})
	var turnID string
	for _, item := range e.search(e.alpha, "unique phrase invalidated turn search").Items {
		if item.Group == "source" {
			turnID = item.ID
			break
		}
	}
	if turnID == "" {
		t.Fatal("fixture turn was not searchable")
	}
	claimID := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "observation", Title: "Claim backed by this turn",
		Support: []contract.Ref{{Kind: "turn", Ref: turnID}}})[0]
	e.must(e.alpha, "", "update", eventID, "--status", "invalidated", "--reason", "synthetic source invalidation")
	for _, item := range e.search(e.alpha, "unique phrase invalidated turn search", "--view", "all").Items {
		if item.Group == "source" {
			t.Fatalf("invalidated event remained searchable through turn %s", item.ID)
		}
	}
	var status string
	for _, item := range e.search(e.alpha, "Claim backed by this turn", "--view", "all").Items {
		if item.ID == claimID {
			status = item.Status
		}
	}
	if status != "unsupported" {
		t.Fatalf("turn-backed claim status %q, want unsupported", status)
	}
}

func TestHistoricalImportReadsFinalUnterminatedRecord(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	transcript := e.fixture("claude-transcript.jsonl", filepath.Join(e.claudeRoot, "p", "final-no-newline.jsonl"), "final-no-newline", e.alpha)
	content, err := os.ReadFile(transcript)
	if err != nil {
		t.Fatal(err)
	}
	content = []byte(strings.TrimSuffix(string(content), "\n"))
	if err := os.WriteFile(transcript, content, 0o600); err != nil {
		t.Fatal(err)
	}
	preview := e.must(e.root, "", "import", "preview", "--harness", "claude", transcript)
	var selected struct {
		Confirm string `json:"confirm"`
	}
	preview.into(t, &selected)
	applied := e.must(e.root, "", "import", "apply", "--harness", "claude", "--confirm", selected.Confirm, transcript)
	var result struct {
		Applied  bool `json:"applied"`
		Sessions []struct {
			Ingested int `json:"events_ingested"`
		} `json:"sessions"`
	}
	applied.into(t, &result)
	if !result.Applied || len(result.Sessions) != 1 || result.Sessions[0].Ingested == 0 {
		t.Fatalf("unterminated final record was not imported: %s", applied.Raw)
	}
	if got := e.search(e.alpha, "staging check"); got.Totals.Sources == 0 {
		t.Fatalf("last unterminated record was not searchable: %+v", got.Items)
	}
}

func TestHistoricalImportDiscoversSingleUnterminatedRecord(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	const session = "single-no-newline"
	const text = "cobalt orchard field notes"
	path := filepath.Join(e.claudeRoot, "p", session+".jsonl")
	writeFile(t, path, fmt.Sprintf(`{"type":"user","uuid":"u1","sessionId":%q,"timestamp":"2026-10-19T08:00:00Z","cwd":%q,"version":"2.1.302","message":{"role":"user","content":%q}}`, session, e.alpha, text))

	preview := e.must(e.root, "", "import", "preview", "--harness", "claude", path)
	var selected core.ImportResult
	preview.into(t, &selected)
	if selected.Applied || selected.Confirm == "" || len(selected.Sessions) != 1 {
		t.Fatalf("expected one previewed transcript and a confirmation token: %s", preview.Raw)
	}
	if s := selected.Sessions[0]; s.Decision != "import" || s.Session != session || s.Lines != 1 {
		t.Fatalf("preview did not select the single unterminated record: %s", preview.Raw)
	}
	applied := e.must(e.root, "", "import", "apply", "--harness", "claude", "--confirm", selected.Confirm, path)
	var result core.ImportResult
	applied.into(t, &result)
	if !result.Applied || len(result.Sessions) != 1 || result.Sessions[0].Ingested != 1 {
		t.Fatalf("single unterminated record was not imported: %s", applied.Raw)
	}
	if got := e.search(e.alpha, text); got.Totals.Sources != 1 {
		t.Fatalf("single unterminated record was not searchable: %+v", got.Items)
	}
}

func TestHistoricalImportDoesNotClaimSuccessAtIncrementLimit(t *testing.T) {
	e := newEnv(t, func(cfg *config.Config) {
		cfg.Limits.IngestBytes = 256
		cfg.Limits.LineBytes = 1 << 20
	})
	e.enroll(e.alpha)
	path := filepath.Join(e.claudeRoot, "bulk", "many-lines.jsonl")
	var b strings.Builder
	for i := 0; i < 700; i++ {
		fmt.Fprintf(&b, `{"type":"user","uuid":"u%d","sessionId":"bulk-import","timestamp":"2026-10-19T08:00:00Z","cwd":%q,"version":"2.1.302","message":{"role":"user","content":"synthetic import line %d"}}`+"\n", i, e.alpha, i)
	}
	writeFile(t, path, b.String())
	preview := e.must(e.root, "", "import", "preview", "--harness", "claude", path)
	var selected struct {
		Confirm string `json:"confirm"`
	}
	preview.into(t, &selected)
	failed := e.cli(e.root, "", "import", "apply", "--harness", "claude", "--confirm", selected.Confirm, path)
	if failed.errCode() != contract.CodeInvalid || strings.Contains(failed.Raw, `"applied":true`) {
		t.Fatalf("bounded partial import was reported as complete: %s", failed.Raw)
	}
}

func TestRetentionReportsPendingWALCheckpoint(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	claimID := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Synthetic WAL checkpoint fixture"})[0]
	reader, err := sql.Open("ichnora_sqlite3", "file:"+filepath.Join(e.state, dbName)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	tx, err := reader.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRow(`SELECT count(*) FROM claims`).Scan(&n); err != nil || n == 0 {
		t.Fatalf("could not establish read snapshot: rows=%d err=%v", n, err)
	}
	preview := e.must(e.root, "", "retention", "preview", "--selector", "claim", "--target", claimID)
	var selected struct {
		Confirm string `json:"confirm"`
	}
	preview.into(t, &selected)
	applied := e.must(e.root, "", "retention", "apply", "--selector", "claim", "--target", claimID, "--confirm", selected.Confirm)
	var result struct {
		Applied bool   `json:"applied"`
		Erasure string `json:"erasure"`
	}
	applied.into(t, &result)
	if !result.Applied || !strings.Contains(result.Erasure, "WAL checkpoint did not complete") {
		t.Fatalf("pending WAL cleanup was not reported: %s", applied.Raw)
	}
}
