package integration

import (
	"bytes"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/service"
)

func TestTaskPagesAcrossClients(t *testing.T) {
	e := newEnv(t, nil)
	var ids []string
	for i := range 55 {
		var r contract.TaskResult
		e.must(e.alpha, "", "task", "create", "--title", fmt.Sprintf("Review %d", i)).into(t, &r)
		ids = append(ids, r.Task.ID)
	}
	e.must(e.beta, "", "task", "create", "--title", "Private")
	e.execStoredFixture("UPDATE tasks SET updated_at='2026-03-01T00:00:00.000000000Z'")
	slices.Sort(ids)
	cs := stdioClient(t, e.alpha)
	var all []string
	var cursor, first string
	for i := 0; i < 56; i++ {
		var page contract.TaskResult
		var raw string
		if i%2 == 0 {
			args := []string{"task", "list", "--limit", "17", "--max-bytes", "1024"}
			if cursor != "" {
				args = append(args, "--cursor", cursor)
			}
			r := e.must(e.alpha, "", args...)
			r.into(t, &page)
			raw = r.Raw
		} else {
			raw = recallMCP(t, t.Context(), cs, "memory_task", contract.TaskRequest{Action: "list", Limit: 17, Cursor: cursor, MaxBytes: 1024}, &page)
		}
		if len(raw) > 1024 || len(page.Tasks) == 0 || page.Total != 55 || page.Complete != (page.NextCursor == "") || page.NextCursor == cursor || page.OmittedBudget+page.OmittedPage+len(all)+len(page.Tasks) != 55 {
			t.Fatalf("page %d: %s", i, raw)
		}
		for _, task := range page.Tasks {
			all = append(all, task.ID)
		}
		cursor = page.NextCursor
		if first == "" {
			first = cursor
		}
		if page.Complete {
			break
		}
	}
	if !slices.Equal(all, ids) {
		t.Fatalf("unstable ordering: %v", all)
	}
	e.must(e.alpha, "", "task", "create", "--title", "Changed")
	if r := e.cli(e.alpha, "", "task", "list", "--cursor", first); r.errCode() != contract.CodeCursorExpired {
		t.Fatal("old task cursor survived")
	}
}

func TestLocalFileFilterAndCompactParity(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	beta := e.enroll(e.beta)
	const path = "shared.json"
	writeFile(t, filepath.Join(e.alpha, path), `{"port":9090}`)
	writeFile(t, filepath.Join(e.beta, path), `{"port":8080}`)
	var task contract.TaskResult
	e.must(e.beta, "", "task", "create", "--title", "Review port").into(t, &task)
	external := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Foreign", Depends: []contract.Ref{{Kind: "file", Path: path}}})[0]
	e.must(e.root, "", "share", external, "--to", beta)
	local := e.captureIDs(e.beta, contract.ClaimInput{Kind: "decision", Title: "Port 8080", TaskID: task.Task.ID, EventTime: "2026-03-01T00:00:00Z", Depends: []contract.Ref{{Kind: "json_field", Path: path, Field: "port", Value: "8080"}}})[0]
	e.captureIDs(e.beta, contract.ClaimInput{Kind: "decision", Title: "Other", Depends: []contract.Ref{{Kind: "file", Path: "README.md"}}})
	if r := e.search(e.beta, "", "--file", path); len(r.Items) != 3 {
		t.Fatal("ranking boost narrowed the query")
	}
	compact := e.must(e.beta, "", "search", "--file-filter", path, "--task", task.Task.ID, "--kind", "decision", "--since", "2026-03-01T00:00:00Z", "--projection", "compact")
	if strings.Contains(compact.Raw, "8080") || strings.Contains(compact.Raw, "provenance") || strings.Contains(compact.Raw, external) {
		t.Fatal(compact.Raw)
	}
	var want contract.SearchResult
	compact.into(t, &want)
	if len(want.Items) != 1 || want.Items[0].ID != local || want.Items[0].Applicability != "current" {
		t.Fatal(compact.Raw)
	}
	cs := stdioClient(t, e.beta)
	for _, question := range []string{"Welcher Port galt?", "Which port applied?"} {
		var got contract.SearchResult
		recallMCP(t, t.Context(), cs, "memory_search", contract.SearchRequest{Question: question, FileFilter: path, Projection: "compact", TaskID: task.Task.ID, Kinds: []string{"decision"}, Since: "2026-03-01T00:00:00Z"}, &got)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("structured query depends on language: %+v", got)
		}
	}
	if r := e.search(e.beta, "", "--file-filter", path, "--view", "all"); len(r.Items) != 1 || r.Items[0].ID != local {
		t.Fatal("match crossed scope")
	}
	if r := e.search(e.beta, "Port", "--file-filter", path, "--until", "2026-02-28T23:59:59Z"); len(r.Items) > 0 {
		t.Fatal("time restriction ignored")
	}
	if r := e.cli(e.beta, "", "search", "--file-filter", "../outside"); r.errCode() != contract.CodeInvalid {
		t.Fatal("non-local path accepted")
	}
}

func TestTaskChangesUseFixedWindow(t *testing.T) {
	e := newEnv(t, nil)
	var task contract.TaskResult
	e.must(e.alpha, "", "task", "create", "--title", "Synthetic").into(t, &task)
	id := task.Task.ID
	linked := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Linked", Depends: []contract.Ref{{Kind: "file", Path: "parser/cache.go"}}})[0]
	e.must(e.alpha, checkpointJSON(t, contract.Checkpoint{Decisions: []string{linked}}), "task", "checkpoint", id, "--expected-revision", "1", "--checkpoint-stdin")
	var local []string
	for i := range 7 {
		local = append(local, e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: fmt.Sprintf("Local %d", i), TaskID: id})[0])
	}
	e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Unrelated"})
	var first contract.ChangesResult
	e.must(e.alpha, "", "changes", id, "--limit", "2").into(t, &first)
	if first.Complete || first.Total != 10 || first.NextCursor == "" || first.SyncToken != "" || first.Changes[1].ID != linked {
		t.Fatalf("bad initial window: %+v", first)
	}
	cs := stdioClient(t, e.alpha)
	// These two writes fall after the upper bound. The second removes the
	// linked decision from the next window, not the one being paged through.
	newID := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Later", TaskID: id})[0]
	e.must(e.alpha, `{"decisions":[]}`, "task", "checkpoint", id, "--expected-revision", "2", "--checkpoint-stdin")
	all := first.Changes
	page := first
	for range 11 {
		old := page.NextCursor
		page = contract.ChangesResult{}
		raw := recallMCP(t, t.Context(), cs, "memory_changes", contract.ChangesRequest{TaskID: id, Cursor: old, MaxBytes: 1024}, &page)
		if len(raw) > 1024 || old == page.NextCursor || page.Total != first.Total || page.Complete != (page.SyncToken != "") || page.Complete != (page.NextCursor == "") {
			t.Fatal(raw)
		}
		all = append(all, page.Changes...)
		if page.Complete {
			break
		}
	}
	if len(all) != 10 {
		t.Fatalf("window drift: %+v", all)
	}
	for i, change := range all {
		if i >= 3 && change.ID != local[i-3] || i > 0 && change.Sequence <= all[i-1].Sequence {
			t.Fatalf("skipped or repeated change: %+v", all)
		}
	}
	var next contract.ChangesResult
	e.must(e.alpha, "", "changes", id, "--sync-token", page.SyncToken).into(t, &next)
	if !next.Complete || next.Total != 2 || next.Changes[0].ID != newID || next.Changes[1].Revision != 3 || next.SyncToken == "" {
		t.Fatalf("concurrent changes lost: %+v", next)
	}
	for _, args := range [][]string{{"--sync-token", first.NextCursor}, {"--cursor", page.SyncToken}, {"--sync-token", next.SyncToken, "--kind", "claim"}, {"--sync-token", next.SyncToken, "--projection", "compact"}, {"--cursor", first.NextCursor + "x"}} {
		if r := e.cli(e.alpha, "", append([]string{"changes", id}, args...)...); r.errCode() != contract.CodeCursorExpired {
			t.Fatalf("token accepted: %v %s", args, r.Raw)
		}
	}
	deleteClaim(t, e, local[0])
	if r := e.cli(e.alpha, "", "changes", id, "--sync-token", next.SyncToken); r.errCode() != contract.CodeCursorExpired {
		t.Fatal("history gap did not force resync")
	}
	var refresh contract.ChangesResult
	e.must(e.alpha, "", "changes", id, "--kind", "claim", "--projection", "compact").into(t, &refresh)
	if refresh.HistoryComplete || refresh.Total != 7 || refresh.Changes[0].Status != "" {
		t.Fatalf("bad history refresh: %+v", refresh)
	}
}

func TestQuietChangesRequireFreshResume(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	beta := e.enroll(e.beta)
	var task contract.TaskResult
	e.must(e.alpha, "", "task", "create", "--title", "Synthetic").into(t, &task)
	id := task.Task.ID
	decision := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Recheck", TaskID: id, Depends: []contract.Ref{{Kind: "file", Path: "parser/cache.go"}}})[0]
	var grant struct{ ID string }
	e.must(e.root, "", "share", decision, "--to", beta).into(t, &grant)
	var window contract.ChangesResult
	e.must(e.alpha, "", "changes", id).into(t, &window)
	writeFile(t, filepath.Join(e.alpha, "parser/cache.go"), "different")
	var quiet contract.ChangesResult
	e.must(e.alpha, "", "changes", id, "--sync-token", window.SyncToken).into(t, &quiet)
	if !quiet.Complete || quiet.Total != 0 || quiet.SyncToken == "" {
		t.Fatalf("not quiet: %+v", quiet)
	}
	var resume contract.ResumeResult
	e.must(e.alpha, "", "resume", id).into(t, &resume)
	if len(resume.Lines) != 1 || resume.Lines[0].State != "stale" {
		t.Fatal("journal silence implied freshness")
	}
	e.must(e.root, "", "revoke", grant.ID)
	if r := e.cli(e.alpha, "", "changes", id, "--sync-token", quiet.SyncToken); r.errCode() != contract.CodeCursorExpired {
		t.Fatal("revocation did not invalidate token")
	}
	window = contract.ChangesResult{}
	e.must(e.alpha, "", "changes", id).into(t, &window)
	backup := filepath.Join(e.root, "task.db")
	e.must(e.root, "", "backup", backup)
	e.stop()
	var stderr bytes.Buffer
	if service.Restore(e.cfgPath, backup, &bytes.Buffer{}, &stderr) != 0 {
		t.Fatal(stderr.String())
	}
	e.start()
	if r := e.cli(e.alpha, "", "changes", id, "--sync-token", window.SyncToken); r.errCode() != contract.CodeCursorExpired {
		t.Fatal("restore did not invalidate change token")
	}
}
