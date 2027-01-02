package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/core"
)

func TestTwoWritersAndLostAcknowledgement(t *testing.T) {
	e := newEnv(t, nil)
	var created contract.TaskResult
	e.must(e.alpha, "", "task", "create", "--title", "Release").into(t, &created)
	id := created.Task.ID
	for i := 1; i < 4; i++ {
		e.must(e.alpha, `{"blockers":["review"]}`, "task", "checkpoint", id, "--expected-revision", strconv.Itoa(i), "--checkpoint-stdin")
	}
	type response struct {
		i   int
		r   *mcp.CallToolResult
		err error
	}
	results := make(chan response, 2)
	start := make(chan struct{})
	requests := make([]contract.TaskRequest, 2)
	for i, who := range []string{"first", "second"} {
		requests[i] = contract.TaskRequest{Action: "checkpoint", RequestID: who, TaskID: id, ExpectedRevision: 4, Checkpoint: &contract.Checkpoint{Blockers: []string{}, Completed: []string{who}}}
		client := stdioClient(t, e.alpha)
		go func() {
			<-start
			r, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "memory_task", Arguments: requests[i]})
			results <- response{i, r, err}
		}()
	}
	close(start)
	var original contract.TaskResult
	winner := -1
	for range 2 {
		answer := <-results
		if answer.err != nil {
			t.Fatal(answer.err)
		}
		var env result
		if err := json.Unmarshal([]byte(answer.r.Content[0].(*mcp.TextContent).Text), &env); err != nil {
			t.Fatal(err)
		}
		if env.OK {
			if winner != -1 {
				t.Fatal("two winners")
			}
			winner = answer.i
			env.into(t, &original)
			if original.Task.Revision != 5 || original.Replayed || original.CheckpointID == "" || original.Accepted == nil || !*original.Accepted {
				t.Fatalf("invalid acknowledgement: %+v", original)
			}
		} else if env.errCode() != contract.CodeConflict || env.Error.CurrentRevision != 5 {
			t.Fatalf("unexpected loser: %+v", env)
		}
	}
	if winner < 0 {
		t.Fatal("neither committed")
	}
	// The caller lost the response. Another process can still make progress.
	e.stop()
	e.start()
	e.must(e.alpha, "", "task", "transition", id, "--to", "blocked", "--expected-revision", "5", "--reason", "waiting")
	retry := requests[winner]
	var replayed contract.TaskResult
	recallMCP(t, t.Context(), stdioClient(t, e.alpha), "memory_task", retry, &replayed)
	original.Replayed = true
	if !reflect.DeepEqual(replayed, original) {
		t.Fatalf("replayed %+v want %+v", replayed, original)
	}
	var current contract.ResumeResult
	e.must(e.alpha, "", "resume", id).into(t, &current)
	if current.Task.Revision != 6 || current.Task.State != "blocked" || current.Totals["blocker"] != 0 || len(current.Lines) != 1 || current.Lines[0].Text != retry.RequestID {
		t.Fatalf("retry modified task: %+v", current)
	}
	// Omitted and explicitly cleared lists mean different things.
	retry.Checkpoint.Blockers = nil
	args := []string{"task", "checkpoint", id, "--expected-revision", "4", "--request-id", retry.RequestID, "--checkpoint-stdin"}
	if r := e.cli(e.alpha, checkpointJSON(t, *retry.Checkpoint), args...); r.errCode() != contract.CodeConflict || r.Error.CurrentRevision != 0 {
		t.Fatalf("request key reuse: %s", r.Raw)
	}
	retry.Checkpoint.Blockers = []string{}
	e.execStoredFixture("UPDATE write_receipts SET expires_at='2000-01-01T00:00:00.000000000Z'")
	if r := e.cli(e.alpha, checkpointJSON(t, *retry.Checkpoint), args...); r.errCode() != contract.CodeConflict || r.Error.CurrentRevision != 6 {
		t.Fatalf("expired request: %s", r.Raw)
	}
}

func captureRequest(t *testing.T, r contract.CaptureRequest) string {
	t.Helper()
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestConditionalCaptureAndUpdate(t *testing.T) {
	e := newEnv(t, nil)
	cs := stdioClient(t, e.alpha)
	req := contract.CaptureRequest{RequestID: "first", Claims: []contract.ClaimInput{
		{Kind: "decision", Title: "Original", Depends: []contract.Ref{{Kind: "file", Path: "parser/cache.go"}}},
		{Kind: "decision", Title: "Original alternate"},
	}}
	var first contract.CaptureResult
	e.must(e.alpha, captureRequest(t, req), "capture").into(t, &first)
	if !reflect.DeepEqual(first.Revisions, []int64{1, 1}) {
		t.Fatalf("creation: %+v", first)
	}
	if err := os.Remove(filepath.Join(e.alpha, "parser/cache.go")); err != nil {
		t.Fatal(err)
	}
	var retried contract.CaptureResult
	recallMCP(t, t.Context(), cs, "memory_capture", req, &retried)
	first.Replayed = true
	if !reflect.DeepEqual(retried, first) {
		t.Fatalf("rechecked a changed file during retry: %+v", retried)
	}
	a, b := first.IDs[0], first.IDs[1]
	args := []string{"update", b, "--status", "disputed", "--reason", "needs review", "--expected-revision", "1", "--request-id", "first"}
	var update contract.UpdateResult
	e.must(e.alpha, "", args...).into(t, &update)
	if update.Revision != 2 || update.Replayed {
		t.Fatalf("update: %+v", update)
	}
	batch := contract.CaptureRequest{RequestID: "replace", ExpectedRevisions: map[string]int64{a: 1, b: 1}, Claims: []contract.ClaimInput{
		{Kind: "decision", Title: "Replacement", Supersedes: []string{a}},
		{Kind: "decision", Title: "Replacement alternate", Supersedes: []string{b}},
	}}
	if r := e.cli(e.alpha, captureRequest(t, batch), "capture"); r.errCode() != contract.CodeConflict || r.Error.CurrentRevision != 2 {
		t.Fatalf("stale batch: %s", r.Raw)
	}
	delete(batch.ExpectedRevisions, b)
	if r := e.cli(e.alpha, captureRequest(t, batch), "capture"); r.errCode() != contract.CodeInvalid {
		t.Fatalf("partial conditions: %s", r.Raw)
	}
	if got := e.search(e.alpha, "Replacement", "--view", "all"); len(got.Items) != 0 {
		t.Fatal("partial batch committed")
	}
	var old contract.EvidenceResult
	e.must(e.alpha, "", "evidence", a).into(t, &old)
	if old.Status != "observed" || old.Revision != 1 {
		t.Fatalf("partial update: %+v", old)
	}
	batch.ExpectedRevisions[b] = 2
	var replaced contract.CaptureResult
	recallMCP(t, t.Context(), cs, "memory_capture", batch, &replaced)
	e.stop()
	e.start()
	var replay contract.UpdateResult
	e.must(e.alpha, "", args...).into(t, &replay)
	update.Replayed = true
	if !reflect.DeepEqual(update, replay) {
		t.Fatalf("original update lost: %+v %+v", update, replay)
	}
	if r := e.cli(e.alpha, "", args[:len(args)-2]...); r.errCode() != contract.CodeConflict || r.Error.CurrentRevision != 3 {
		t.Fatalf("stale claim update: %s", r.Raw)
	}
	var again contract.CaptureResult
	e.must(e.alpha, captureRequest(t, batch), "capture").into(t, &again)
	replaced.Replayed = true
	if !reflect.DeepEqual(again, replaced) {
		t.Fatalf("replacement retry: %+v", again)
	}
}

func deleteClaim(t *testing.T, e *testEnv, id string) core.RetentionResult {
	t.Helper()
	var preview, applied core.RetentionResult
	e.must(e.root, "", "retention", "preview", "--selector", "claim", "--target", id).into(t, &preview)
	e.must(e.root, "", "retention", "apply", "--selector", "claim", "--target", id, "--confirm", preview.Confirm).into(t, &applied)
	if !reflect.DeepEqual(applied.Counts, preview.Counts) || !applied.Applied {
		t.Fatalf("retention: %+v %+v", preview, applied)
	}
	return applied
}

func TestReceiptScopeAndRetention(t *testing.T) {
	e := newEnv(t, nil)
	owner, recipient := e.enroll(e.alpha), e.enroll(e.beta)
	id := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Review"})[0]
	var grant struct{ ID string }
	e.must(e.root, "", "share", id, "--to", recipient).into(t, &grant)
	cp := checkpointJSON(t, contract.Checkpoint{Decisions: []string{id}})
	args := []string{"task", "create", "--title", "Stored work", "--request-id", "same", "--checkpoint-stdin"}
	var one, two contract.TaskResult
	e.must(e.alpha, cp, args...).into(t, &one)
	e.must(e.beta, cp, args...).into(t, &two)
	if one.Task.ID == two.Task.ID || two.Replayed {
		t.Fatal("cross-project replay")
	}
	e.must(e.root, "", "revoke", grant.ID)
	if r := e.cli(e.beta, cp, args...); r.errCode() != contract.CodeOutOfScope || strings.Contains(r.Raw, id) {
		t.Fatalf("revoked reference replay: %s", r.Raw)
	}
	e.must(e.root, "", "withdraw", owner)
	if r := e.cli(e.alpha, cp, args...); r.errCode() != contract.CodeOutOfScope {
		t.Fatalf("withdrawn scope replay: %s", r.Raw)
	}
	e.enroll(e.alpha)
	if n := deleteClaim(t, e, id).Counts["write_receipts"]; n != 2 {
		t.Fatalf("purged %d receipts", n)
	}
	if r := e.cli(e.alpha, cp, args...); r.errCode() != contract.CodeOutOfScope {
		t.Fatalf("deleted reference replay: %s", r.Raw)
	}
}

func TestReceiptRejectsUnboundResults(t *testing.T) {
	e := newEnv(t, nil)
	foreign := e.captureIDs(e.beta, contract.ClaimInput{Kind: "decision", Title: "Foreign"})[0]
	req := captureRequest(t, contract.CaptureRequest{RequestID: "write", Claims: []contract.ClaimInput{{Kind: "decision", Title: "Local"}}})
	var first contract.CaptureResult
	e.must(e.alpha, req, "capture").into(t, &first)
	update := []string{"update", first.IDs[0], "--status", "disputed", "--reason", "review", "--request-id", "write"}
	e.must(e.alpha, "", update...)
	task := []string{"task", "create", "--title", "Release", "--request-id", "write"}
	e.must(e.alpha, "", task...)
	e.stop()
	e.execStoredFixture(`UPDATE write_receipts SET ack=json_set(ack,'$.ids',json_array(?)) WHERE operation IN ('capture','update')`, foreign)
	e.execStoredFixture(`UPDATE write_receipts SET ack=json_set(ack,'$.checkpoint',?) WHERE operation='task'`, foreign)
	e.start()
	for _, r := range []result{e.cli(e.alpha, req, "capture"), e.cli(e.alpha, "", update...), e.cli(e.alpha, "", task...)} {
		if r.errCode() != contract.CodeInvalidStored || strings.Contains(r.Raw, foreign) {
			t.Errorf("corrupt receipt disclosed results or returned %q", r.errCode())
		}
	}
}
