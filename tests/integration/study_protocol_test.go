package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/timfewi/ichnora/internal/contract"
)

const (
	studyProtocol = "ichnora.study/1"
	studyBudget   = 12_288
	studyPage     = 4096
	studyTimeout  = 5 * time.Minute
)

// A read-only menu. IDs are admissible only after delivery in this arm.
// Never accept arbitrary CLI arguments or a client-selected project.
type studyLookup struct {
	Op      string `json:"op"`
	ID      string `json:"id,omitempty"`
	Query   string `json:"query,omitempty"`
	View    string `json:"view,omitempty"`
	File    string `json:"file_filter,omitempty"`
	ValidAt string `json:"valid_at,omitempty"`
	KnownAt string `json:"known_at,omitempty"`
	Compact bool   `json:"compact,omitempty"`
}

type studyExchange struct {
	Request studyLookup     `json:"request"`
	Result  json.RawMessage `json:"result"`
}

type studyInput struct {
	Protocol   string          `json:"protocol"`
	Model      string          `json:"model"`
	Settings   string          `json:"settings"`
	Role       string          `json:"role"`
	Task       string          `json:"task"`
	Note       string          `json:"note,omitempty"`
	Operations []string        `json:"operations,omitempty"`
	Results    []studyExchange `json:"results,omitempty"`
	BytesLeft  int             `json:"memory_bytes_remaining"`
}

type studyReply struct {
	Model    string       `json:"model"`
	Settings string       `json:"settings"`
	Calls    int          `json:"model_calls"`
	Input    *int         `json:"input_tokens"`
	Output   *int         `json:"output_tokens"`
	Tools    *int         `json:"checkout_calls"`
	Repeated *int         `json:"repeated_work"`
	Lookup   *studyLookup `json:"lookup"`
	Answer   *recallFact  `json:"answer"`
	Done     bool         `json:"done"`
	Handoff  string       `json:"handoff"`
}

func studyCall(t *testing.T, ctx context.Context, runner string, f routingCheckout, in studyInput) studyReply {
	t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, runner)
	var out bytes.Buffer
	cmd.Stdin, cmd.Stdout = bytes.NewReader(raw), &out
	if err := runFixtureCommand(cmd, f.repo, f.env); err != nil {
		t.Fatalf("unpaired runner failure: %v", err)
	}
	var reply studyReply
	if contract.Decode(&out, &reply) != nil || reply.Model != in.Model || reply.Settings != in.Settings || reply.Calls < 1 ||
		(reply.Input == nil) != (reply.Output == nil) || reply.Input != nil && (*reply.Input < 0 || *reply.Output < 0) ||
		reply.Tools == nil || *reply.Tools < 0 || reply.Repeated == nil || *reply.Repeated < 0 {
		t.Fatal("runner attribution or usage invalid")
	}
	return reply
}

func (l studyLookup) args(visible map[string]contract.Item, modern bool) []string {
	if !modern && (l.File != "" || l.Compact || l.ValidAt != "" || l.KnownAt != "") {
		return nil
	}
	if l.Op != "search" && (l.Query != "" || l.View != "" || l.File != "") || l.Op != "timeline" && (l.ValidAt != "" || l.KnownAt != "") || l.Compact && l.Op != "changes" && l.Op != "search" {
		return nil
	}
	var args []string
	switch l.Op {
	case "list":
		if l.ID != "" {
			return nil
		}
		args = []string{"task", "list"}
	case "search":
		if l.ID != "" || len(l.Query) > 160 || strings.HasPrefix(l.Query, "-") {
			return nil
		}
		args = []string{"search", l.Query}
		if l.View != "" {
			args = append(args, "--view", l.View)
		}
		if l.File != "" {
			args = append(args, "--file-filter", l.File)
		}
	case "timeline", "read", "evidence", "resume", "changes":
		if _, ok := visible[l.ID]; !ok {
			return nil
		}
		args = []string{l.Op, l.ID}
		if l.ValidAt != "" {
			args = append(args, "--valid-at", l.ValidAt)
		}
		if l.KnownAt != "" {
			args = append(args, "--known-at", l.KnownAt)
		}
	default:
		return nil
	}
	if l.Compact {
		args = append(args, "--projection", "compact")
	}
	return args
}

// Account for IDs in actual returned records, never those in hidden fixtures
// or partner links that happen to name an unexamined record.
func deliveredStudyIDs(t *testing.T, r result, visible map[string]contract.Item) {
	t.Helper()
	if !r.OK {
		return
	}
	var page struct {
		Items   []contract.Item
		Tasks   []contract.Task
		Records []contract.Record
		Entries []contract.TimelineEntry
		Changes []contract.Change
	}
	r.into(t, &page)
	for _, item := range page.Items {
		visible[item.ID] = item
	}
	for _, task := range page.Tasks {
		visible[task.ID] = contract.Item{ID: task.ID}
	}
	for _, rec := range page.Records {
		visible[rec.ID] = contract.Item{ID: rec.ID}
	}
	for _, entry := range page.Entries {
		visible[entry.ID] = contract.Item{ID: entry.ID}
	}
	for _, change := range page.Changes {
		visible[change.ID] = contract.Item{ID: change.ID}
	}
}

func (in *studyInput) fetch(t *testing.T, e *testEnv, repo string, lookup studyLookup, visible map[string]contract.Item, m *studyMetrics) bool {
	t.Helper()
	if !slices.Contains(in.Operations, lookup.Op) || in.BytesLeft < contract.MinBudget || len(in.Results) >= 4 {
		return false
	}
	args := lookup.args(visible, slices.Contains(in.Operations, "timeline"))
	if len(args) == 0 {
		return false
	}
	limit := min(studyPage, in.BytesLeft)
	// P0 task listing predates task budgets. This fixture has one task.
	if lookup.Op != "list" || slices.Contains(in.Operations, "timeline") {
		args = append(args, "--max-bytes", strconv.Itoa(limit))
	}
	start := time.Now()
	r := e.cli(repo, "", args...)
	m.RetrievalUS += time.Since(start).Microseconds()
	if r.Raw == "" || len(r.Raw) > limit {
		t.Fatal("unbounded study read")
	}
	if r.errCode() == contract.CodeInternal || r.errCode() == contract.CodeUnavailable || r.errCode() == contract.CodeInvalidStored {
		t.Fatal("invalid study service state")
	}
	deliveredStudyIDs(t, r, visible)
	for _, prev := range in.Results {
		if prev.Request == lookup {
			m.DuplicateReads++
			break
		}
	}
	m.MemoryCalls++
	if len(in.Results) > 0 {
		m.Followups++
	}
	if lookup.Op == "evidence" || lookup.Op == "read" || lookup.Op == "timeline" || lookup.Op == "changes" || lookup.Op == "resume" {
		m.DetailCalls++
	}
	in.Results = append(in.Results, studyExchange{lookup, json.RawMessage(r.Raw)})
	in.BytesLeft -= len(r.Raw)
	return true
}
