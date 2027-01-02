package integration

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/timfewi/ichnora/internal/contract"
)

// Use raw arrays in requests. Marshaling a typed fixture with omitempty
// would erase the distinction before either client sees it.
func TestCheckpointClearsLists(t *testing.T) {
	for _, via := range []string{"cli", "stdio"} {
		t.Run(via, func(t *testing.T) {
			e := newEnv(t, nil)
			cs := stdioClient(t, e.alpha)
			decision := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "provisional choice"})[0]
			initial := `{"objective":"keep","next_action":"continue","constraints":["old"],"completed":["old"],"blockers":["old"],"remaining":["review"],"decisions":["` + decision + `"],"verification":[{"check":"test","outcome":"passed","inputs":{}}]}`
			var task contract.TaskResult
			e.must(e.alpha, initial, "task", "create", "--title", "Review", "--checkpoint-stdin").into(t, &task)
			id := task.Task.ID
			checkpoint := func(rev int, patch string) {
				t.Helper()
				var out contract.TaskResult
				if via == "cli" {
					e.must(e.alpha, patch, "task", "checkpoint", id, "--expected-revision", strconv.Itoa(rev), "--checkpoint-stdin").into(t, &out)
				} else {
					recallMCP(t, t.Context(), cs, "memory_task", map[string]any{"action": "checkpoint", "task_id": id, "expected_revision": rev, "checkpoint": json.RawMessage(patch)}, &out)
				}
				if out.Task.Revision != int64(rev+1) || out.Accepted == nil || !*out.Accepted {
					t.Fatalf("checkpoint: %+v", out)
				}
			}
			checkpoint(1, `{"blockers":[],"remaining":[],"completed":["review"]}`)
			e.stop()
			e.start()
			check := func(wantLists bool) {
				t.Helper()
				var read contract.ReadResult
				e.must(e.alpha, "", "read", id).into(t, &read)
				var data struct{ Checkpoint contract.Checkpoint }
				if len(read.Records) != 1 || json.Unmarshal(read.Records[0].Data, &data) != nil {
					t.Fatal("missing checkpoint")
				}
				cp := data.Checkpoint
				if cp.Objective != "keep" || cp.NextAction != "continue" || len(cp.Remaining)+len(cp.Blockers) != 0 {
					t.Fatalf("stale or lost state: %+v", cp)
				}
				var resumed contract.ResumeResult
				recallMCP(t, t.Context(), cs, "memory_task", map[string]any{"action": "resume", "task_id": id}, &resumed)
				if resumed.Totals["blocker"]+resumed.Totals["remaining"] != 0 || resumed.NextAction != "continue" || !resumed.Complete {
					t.Fatalf("resume: %+v", resumed)
				}
				if wantLists {
					if strings.Join(cp.Completed, ",") != "review" || len(cp.Decisions) != 1 || len(cp.Constraints) != 1 || len(cp.Verification) != 1 {
						t.Fatalf("omitted lists overwritten: %+v", cp)
					}
				} else if len(cp.Completed)+len(cp.Decisions)+len(cp.Constraints)+len(cp.Verification) != 0 || len(resumed.Lines) != 1 || resumed.Lines[0].Text != "keep" {
					t.Fatalf("empty patch lost: %+v %+v", cp, resumed)
				}
			}
			check(true)
			checkpoint(2, `{"constraints":[],"completed":[],"decisions":[],"verification":[],"objective":"","next_action":""}`)
			e.stop()
			e.start()
			check(false)
		})
	}
}

func checkResumeClients(t *testing.T, e *testEnv, cs *mcp.ClientSession, id string, budget int, check func(contract.ResumeResult)) {
	t.Helper()
	for _, via := range []string{"cli", "stdio"} {
		t.Run(via+"-"+strconv.Itoa(budget), func(t *testing.T) {
			var raw string
			var res contract.ResumeResult
			if via == "cli" {
				r := e.must(e.alpha, "", "resume", id, "--max-bytes", strconv.Itoa(budget))
				raw = r.Raw
				r.into(t, &res)
			} else {
				raw = recallMCP(t, t.Context(), cs, "memory_task", map[string]any{"action": "resume", "task_id": id, "max_bytes": budget}, &res)
			}
			if len(raw) > budget {
				t.Errorf("%s exceeded budget %d", via, budget)
			}
			check(res)
		})
	}
}

func TestResumePreservesConstraints(t *testing.T) {
	e := newEnv(t, nil)
	cs := stdioClient(t, e.alpha)
	objective := strings.Repeat("a", 600) + " DO NOT SHIP"
	constraint := strings.Repeat("界", 211) + " pending review"
	cp := contract.Checkpoint{Objective: objective, Constraints: []string{constraint}}
	var created contract.TaskResult
	e.must(e.alpha, checkpointJSON(t, cp), "task", "create", "--title", "Review", "--checkpoint-stdin").into(t, &created)
	id := created.Task.ID
	for _, budget := range []int{1024, 8192, 262144} {
		checkResumeClients(t, e, cs, id, budget, func(r contract.ResumeResult) {
			if r.Totals["objective"] != 1 || r.Totals["constraint"] != 1 || r.Complete != (len(r.Lines) == 2) || r.Omitted != 2-len(r.Lines) {
				t.Errorf("unreported omission: %+v", r)
			}
			if budget > 1024 && !r.Complete {
				t.Error("text should fit")
			}
			for _, line := range r.Lines {
				if line.Text != map[string]string{"objective": objective, "constraint": constraint}[line.Section] {
					t.Errorf("silently shortened %s to %d bytes", line.Section, len(line.Text))
				}
			}
		})
	}
	var detail contract.ReadResult
	e.must(e.alpha, "", "read", id).into(t, &detail)
	if !detail.Complete || !strings.Contains(string(detail.Records[0].Data), constraint) {
		t.Fatal("full constraint unavailable")
	}
}

func TestSmallSearchPageProgress(t *testing.T) {
	e := newEnv(t, nil)
	cs := stdioClient(t, e.alpha)
	id := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "releasename " + strings.Repeat("a", 180), Body: strings.Repeat("z", 280), Depends: []contract.Ref{{Kind: "file", Path: "parser/cache.go"}}})[0]
	for _, via := range []string{"cli", "stdio"} {
		t.Run(via, func(t *testing.T) {
			search := func(budget int) (contract.SearchResult, int) {
				t.Helper()
				var out struct {
					contract.SearchResult
					MinBytes int `json:"min_bytes"`
				}
				var raw string
				if via == "cli" {
					r := e.must(e.alpha, "", "search", "releasename", "--max-bytes", strconv.Itoa(budget))
					r.into(t, &out)
					raw = r.Raw
				} else {
					raw = recallMCP(t, t.Context(), cs, "memory_search", map[string]any{"query": "releasename", "max_bytes": budget}, &out)
				}
				if len(raw) > budget {
					t.Fatal("budget exceeded")
				}
				return out.SearchResult, out.MinBytes
			}
			small, need := search(1024)
			if small.Complete || small.NextCursor != "" || small.Omitted.Budget != 1 || small.Totals.Working != 1 || need <= 1024 {
				t.Fatalf("no progress: need=%d cursor=%q omitted=%+v", need, small.NextCursor, small.Omitted)
			}
			retry, _ := search(need)
			if !retry.Complete || len(retry.Items) != 1 || retry.Items[0].ID != id {
				t.Fatalf("retry: %+v", retry)
			}
		})
	}
}

func TestResumeVerificationUncertainty(t *testing.T) {
	e := newEnv(t, nil)
	cs := stdioClient(t, e.alpha)
	cp := contract.Checkpoint{Verification: []contract.Verification{
		{Check: "unit", Outcome: "passed"},
		{Check: "file", Outcome: "passed", Inputs: contract.VerificationInput{Files: map[string]string{"parser/cache.go": strings.Repeat("0", 64)}}},
		{Check: "host", Outcome: "passed", Inputs: contract.VerificationInput{Epoch: "before"}},
	}}
	var created contract.TaskResult
	e.must(e.alpha, checkpointJSON(t, cp), "task", "create", "--title", "Checks", "--checkpoint-stdin").into(t, &created)
	checkResumeClients(t, e, cs, created.Task.ID, 8192, func(r contract.ResumeResult) {
		if len(r.Lines) != 3 || r.Totals["checks_not_applicable"] != 3 {
			t.Errorf("missing checks: %+v", r)
		}
		for i, line := range r.Lines {
			if line.Section != "history" || line.State != []string{"unknown", "stale", "unknown"}[i] || len(line.Reasons) == 0 || !strings.Contains(line.Reasons[0], []string{"no tested inputs", "file changed", "host applicability unknown"}[i]) || !strings.Contains(line.Text, "passed") {
				t.Errorf("failed to distinguish check %d: %+v", i, line)
			}
		}
	})
}
func TestChunkedReadRoundTrip(t *testing.T) {
	e := newEnv(t, nil)
	cs := stdioClient(t, e.alpha)
	var data []string
	for i := range 50 {
		data = append(data, fmt.Sprintf("%02d", i)+strings.Repeat("\"\\", 306)+strings.Repeat("界", 113)+" do not ship")
	}
	cp := contract.Checkpoint{Constraints: data, Completed: data, Remaining: data, Blockers: data, NextAction: strings.Repeat("前", 330)}
	var task contract.TaskResult
	e.must(e.alpha, checkpointJSON(t, cp), "task", "create", "--title", "Review", "--checkpoint-stdin").into(t, &task)
	id := task.Task.ID
	var resume contract.ResumeResult
	e.must(e.alpha, "", "resume", id, "--max-bytes", "1024").into(t, &resume)
	if resume.Complete || strings.Join(resume.Truncated, ",") != "next_action" || resume.Totals["constraint"] != 50 {
		t.Fatalf("header truncation unreported: %+v", resume)
	}
	var full contract.ReadResult
	e.must(e.alpha, "", "read", id, "--max-bytes", "262144").into(t, &full)
	if full.Complete || full.MinBytes <= contract.MaxBudget || full.Recovery == "" || full.Omitted != 1 {
		t.Fatal("missing recovery")
	}
	var joined strings.Builder
	var cursor, first, sum string
	for i := range 32 {
		var got contract.ReadResult
		budget := contract.MaxBudget
		if i < 2 {
			budget = 1024
		}
		var raw string
		if i%2 == 0 {
			args := []string{"read", id, "--chunked", "--max-bytes", strconv.Itoa(budget)}
			if cursor != "" {
				args = append(args, "--cursor", cursor)
			}
			resp := e.must(e.alpha, "", args...)
			resp.into(t, &got)
			raw = resp.Raw
		} else {
			raw = recallMCP(t, t.Context(), cs, "memory_read", contract.ReadRequest{IDs: []string{id}, Chunked: true, MaxBytes: budget, Cursor: cursor}, &got)
		}
		c := got.Chunk
		if len(raw) > budget || c == nil || !utf8.ValidString(c.Data) || c.Data == "" || c.Offset != joined.Len() || got.Complete != (got.NextCursor == "") || got.NextCursor == cursor || i > 0 && sum != c.SHA256 {
			t.Fatalf("invalid fragment %d (%d bytes)", i, len(raw))
		}
		sum = c.SHA256
		joined.WriteString(c.Data)
		cursor = got.NextCursor
		if i == 0 {
			first = cursor
		}
		if got.Complete {
			if joined.Len() != c.Total {
				t.Fatal("wrong total")
			}
			break
		}
	}
	var record contract.Record
	var out struct{ Checkpoint contract.Checkpoint }
	all := []byte(joined.String())
	if cursor != "" || fmt.Sprintf("%x", sha256.Sum256(all)) != sum || json.Unmarshal(all, &record) != nil || record.ID != id || json.Unmarshal(record.Data, &out) != nil || !reflect.DeepEqual(out.Checkpoint, cp) {
		t.Errorf("incomplete or altered record (%d bytes)", len(all))
	}
	e.must(e.alpha, "{}", "task", "checkpoint", id, "--expected-revision", "1", "--checkpoint-stdin")
	if got := e.cli(e.alpha, "", "read", id, "--chunked", "--cursor", first); got.errCode() != contract.CodeCursorExpired {
		t.Fatal("stitched different data")
	}
}

func TestSearchRetryAfterFirstPage(t *testing.T) {
	e := newEnv(t, nil)
	long := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "cassowary " + strings.Repeat("x", 182), Body: strings.Repeat("z", 280), Depends: []contract.Ref{{Kind: "file", Path: "parser/cache.go"}}})[0]
	short := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "cassowary", Depends: []contract.Ref{{Kind: "file", Path: "parser/cache.go"}}})[0]
	first := e.search(e.alpha, "cassowary", "--limit", "1")
	if first.NextCursor == "" || len(first.Items) != 1 || first.Items[0].ID != short {
		t.Fatalf("bad setup: %+v", first)
	}
	second := e.search(e.alpha, "cassowary", "--limit", "1", "--cursor", first.NextCursor, "--max-bytes", "1024")
	if len(second.Items) != 0 || second.NextCursor != "" || second.MinBytes <= 1024 || second.Complete {
		t.Fatalf("bad retry: %+v", second)
	}
	var got contract.SearchResult
	recallMCP(t, t.Context(), stdioClient(t, e.alpha), "memory_search", contract.SearchRequest{Query: "cassowary", Limit: 1, Cursor: first.NextCursor, MaxBytes: second.MinBytes}, &got)
	if !got.Complete || len(got.Items) != 1 || got.Items[0].ID != long {
		t.Fatalf("retry skipped an ID: %+v", got)
	}
}
