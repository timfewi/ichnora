package main

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/timfewi/ichnora/internal/contract"
)

// seedOpenCodeSchema2 writes persisted records, not native transcripts. The
// fixture must remain independent of native hooks, parsers and ingestion APIs.
func seedOpenCodeSchema2(t *testing.T, e *testEnv) {
	t.Helper()
	path := filepath.Join(e.state, dbName)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("ichnora_sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	for _, name := range []string{"0001_init.sql", "0002_support_roots.sql"} {
		migration, err := os.ReadFile(filepath.Join(testdataAbs, "..", "..", "..", "internal", "store", "migrations", name))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(string(migration)); err != nil {
			t.Fatalf("apply fixture migration %s: %v", name, err)
		}
	}
	if _, err := db.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at TEXT NOT NULL) STRICT;
		INSERT INTO schema_migrations VALUES (1, '0001_init.sql', '2026-01-01T00:00:00Z'),
			(2, '0002_support_roots.sql', '2026-01-01T00:00:00Z');
		INSERT INTO projects (id, name, created_at) VALUES
			('prj_source', 'synthetic-source', '2026-01-01T00:00:00Z'), ('prj_other', 'synthetic-other', '2026-01-01T00:00:00Z');
		INSERT INTO sessions (id, harness, native_id, project_id, worktree_id, boundaries, first_seen, last_seen) VALUES
			('ses_cache', 'opencode', 'native-cache', 'prj_source', 'wt_source', '{"context":2}', '2026-01-01T00:00:00Z', '2026-01-02T00:00:00Z');
		INSERT INTO turns (id, session_id, project_id, worktree_id, first_event, last_event, text, digest) VALUES
			('trn_original', 'ses_cache', 'prj_source', 'wt_source', 'evt_original', 'evt_original', 'Cache key includes the digest', 'original-turn'),
			('trn_revision', 'ses_cache', 'prj_source', 'wt_source', 'evt_revision', 'evt_revision', 'Cache key includes the content digest', 'revised-turn');
		INSERT INTO events (id, session_id, native_id, project_id, worktree_id, turn_id, id_basis, kind, ingested_at, source, source_digest, adapter_version, flags, text) VALUES
			('evt_original', 'ses_cache', 'message', 'prj_source', 'wt_source', 'trn_original', 'native', 'user', '2026-01-01T00:00:00Z', 'plugin:opencode', 'original-source', 'opencode-adapter/1', '{}', 'Cache key includes the digest'),
			('evt_revision', 'ses_cache', 'message@revision', 'prj_source', 'wt_source', 'trn_revision', 'native', 'user', '2026-01-02T00:00:00Z', 'plugin:opencode', 'revised-source', 'opencode-adapter/2', '{"message_key":"message#0"}', 'Cache key includes the content digest');
		INSERT INTO claims (id, project_id, worktree_id, kind, title, body, asserted, status, origin, lineage, created_at) VALUES
			('clm_original', 'prj_source', 'wt_source', 'observation', 'Original cache key observation', '', 'observed', 'observed', '{"role":"capture","session":"ses_cache","via":"service"}', 'historical-lineage', '2026-01-01T12:00:00Z'),
			('clm_cache', 'prj_source', 'wt_source', 'summary', 'Cache key uses a digest', '', 'inferred', 'inferred', '{"role":"capture","session":"ses_cache","via":"service"}', 'revised-lineage', '2026-01-03T00:00:00Z');
		INSERT INTO refs (claim_id, role, kind, ref, detail, root) VALUES
			('clm_original', 'support', 'turn', 'trn_original', '{"kind":"turn","ref":"trn_original"}', 'turn:trn_original'),
			('clm_cache', 'support', 'claim', 'clm_original', '{"kind":"claim","ref":"clm_original"}', ''),
			('clm_cache', 'support', 'turn', 'trn_revision', '{"kind":"turn","ref":"trn_revision"}', '["event:evt_original"]');
		INSERT INTO links (from_id, to_id, relation) VALUES ('clm_cache', 'clm_original', 'derived_from');`); err != nil {
		t.Fatalf("seed schema-2 source records: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO roots (path, project_id, worktree_id, kind, added_at) VALUES
		(?, 'prj_source', 'wt_source', 'primary', '2026-01-01T00:00:00Z'),
		(?, 'prj_other', 'wt_other', 'primary', '2026-01-01T00:00:00Z')`, e.alpha, e.beta); err != nil {
		t.Fatalf("seed scope mappings: %v", err)
	}
}

func TestUpgradePreservesStoredOpenCodeSources(t *testing.T) {
	e := newEnv(t, nil)
	e.stop()
	seedOpenCodeSchema2(t, e)
	e.start()

	var status struct {
		Scope    contract.ScopeInfo `json:"scope"`
		Adapters map[string]struct {
			Observed map[string]int `json:"observed_boundaries"`
		} `json:"adapters"`
		Service struct {
			Schema   int    `json:"schema"`
			Contract string `json:"contract"`
		} `json:"service"`
	}
	e.must(e.alpha, "", "status").into(t, &status)
	if status.Service.Schema <= 2 || status.Service.Contract != "ichnora/2" || status.Scope.ProjectID != "prj_source" || status.Scope.Worktree != "wt_source" {
		t.Fatalf("expected upgraded schema and retained scope: %+v", status)
	}

	if len(status.Adapters) != 1 || status.Adapters["opencode"].Observed["context"] != 2 {
		t.Fatalf("historical boundary counts changed: %+v", status.Adapters)
	}
	if found := e.search(e.alpha, "cache key", "--session", "ses_cache", "--kind", "source"); found.Totals.Sources != 2 {
		t.Fatalf("historical sources must remain searchable by stored session ID: %+v", found.Items)
	}

	sourceIDs := []string{"ses_cache", "evt_original", "evt_revision", "trn_original", "trn_revision"}
	want := map[string]struct {
		kind   string
		fields map[string]string
	}{
		"ses_cache":    {"session", map[string]string{"harness": "opencode", "native_id": "native-cache"}},
		"evt_original": {"event", map[string]string{"session": "ses_cache", "adapter_version": "opencode-adapter/1", "source_digest": "original-source", "text": "Cache key includes the digest"}},
		"evt_revision": {"event", map[string]string{"session": "ses_cache", "adapter_version": "opencode-adapter/2", "source_digest": "revised-source", "text": "Cache key includes the content digest"}},
		"trn_original": {"turn", map[string]string{"session": "ses_cache", "digest": "original-turn", "text": "Cache key includes the digest"}},
		"trn_revision": {"turn", map[string]string{"session": "ses_cache", "digest": "revised-turn", "text": "Cache key includes the content digest"}},
	}
	var read contract.ReadResult
	e.must(e.alpha, "", append([]string{"read"}, sourceIDs...)...).into(t, &read)
	for _, record := range read.Records {
		expected, ok := want[record.ID]
		if !ok || record.Type != expected.kind {
			t.Fatalf("unexpected historical record: %+v", record)
		}
		var data map[string]json.RawMessage
		if err := json.Unmarshal(record.Data, &data); err != nil {
			t.Fatal(err)
		}
		for key, value := range expected.fields {
			var got string
			if err := json.Unmarshal(data[key], &got); err != nil || got != value {
				t.Fatalf("%s field %s = %q, want %q (decode: %v)", record.ID, key, got, value, err)
			}
		}
		delete(want, record.ID)
	}
	if len(want) != 0 || len(read.Missing) != 0 {
		t.Fatalf("stored source IDs did not survive: expected=%v missing=%v", want, read.Missing)
	}
	var unrelated contract.ReadResult
	e.must(e.beta, "", append([]string{"read", "clm_cache"}, sourceIDs...)...).into(t, &unrelated)
	if len(unrelated.Records) != 0 || len(unrelated.Missing) != len(sourceIDs)+1 {
		t.Fatalf("historical records leaked to the unrelated project: %+v", unrelated)
	}

	found := e.search(e.alpha, "cache key", "--view", "all")
	if item := find(found.Items, "clm_cache"); item == nil || item.Provenance.Support != 1 {
		t.Fatalf("stored scalar and versioned turn roots should count as one source: %+v", item)
	}
	for claim, wantRefs := range map[string][]string{
		"clm_original": {"turn:trn_original"},
		"clm_cache":    {"claim:clm_original", "turn:trn_revision"},
	} {
		var evidence contract.EvidenceResult
		e.must(e.alpha, "", "evidence", claim).into(t, &evidence)
		var targets []string
		for _, check := range evidence.Checks {
			if check.Role != "support" || check.State != "ok" || (check.Kind == "turn" && check.Validation != "present") {
				t.Fatalf("stored claim reference lost its support: %+v", check)
			}
			targets = append(targets, check.Kind+":"+check.Ref)
		}
		slices.Sort(targets)
		if !slices.Equal(targets, wantRefs) {
			t.Fatalf("stored claim %s references = %v, want %v", claim, targets, wantRefs)
		}
	}

	fresh := e.captureIDs(e.alpha, contract.ClaimInput{
		Kind: "observation", Title: "New claim citing stored versions",
		Support: []contract.Ref{{Kind: "event", Ref: "evt_original"}, {Kind: "event", Ref: "evt_revision"},
			{Kind: "turn", Ref: "trn_revision"}},
	})[0]
	if item := find(e.search(e.alpha, "new claim citing stored versions", "--view", "all").Items, fresh); item == nil || item.Provenance.Support != 1 {
		t.Fatalf("new references to retained event/turn versions should count as one source: %+v", item)
	}
}
