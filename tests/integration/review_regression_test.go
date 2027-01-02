package integration

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/service"
)

func TestInvalidatingStoredEventInvalidatesContainingTurn(t *testing.T) {
	e := newEnv(t, nil)
	project := e.enroll(e.alpha)
	_, eventID, storedTurn := e.seedStoredTurn(project, "invalidated-turn", "", "unique phrase for invalidated turn search")
	var turnID string
	for _, item := range e.search(e.alpha, "unique phrase invalidated turn search").Items {
		if item.Group == "source" {
			turnID = item.ID
			break
		}
	}
	if turnID != storedTurn {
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

func TestRetentionReportsPendingWALCheckpoint(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	claimID := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Synthetic WAL checkpoint fixture"})[0]
	reader, err := sql.Open("ichnora_sqlite3", "file:"+filepath.Join(e.state, service.DatabaseName)+"?mode=ro")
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
