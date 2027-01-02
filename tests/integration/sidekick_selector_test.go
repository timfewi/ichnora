package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/timfewi/ichnora/internal/contract"
)

type selectorInput struct {
	Task      string `json:"task"`
	Shortlist struct {
		Items []contract.Candidate `json:"items"`
	} `json:"shortlist"`
}

type selectorMeasurement struct {
	Model    string `json:"model,omitempty"`
	Calls    *int   `json:"model_calls"`
	Input    *int   `json:"input_tokens"`
	Output   *int   `json:"output_tokens"`
	ColdUS   *int64 `json:"cold_us"`
	WarmUS   *int64 `json:"warm_us"`
	Fallback string `json:"fallback,omitempty"`
}

type selectorResult struct {
	selectorMeasurement
	proposal *contract.Proposal
}

type offlineSelector struct {
	mode, runner, home string
	mu                 sync.Mutex
	serial             sync.Mutex
	active             string
	cancel             context.CancelFunc
	last               *selectorResult
	snapshot           string
}

func newOfflineSelector(t *testing.T, mode, kind string) *offlineSelector {
	t.Helper()
	s := &offlineSelector{mode: mode, home: t.TempDir()}
	if !slices.Contains([]string{"off", "shadow", "assist"}, mode) {
		t.Fatal("expected off, shadow or assist")
	}
	switch kind {
	case "fixture":
	case "local":
		if runtime.GOOS != "linux" || mode == "off" {
			t.Fatal("local evaluation requires Linux and shadow or assist")
		}
		s.runner = contextSelectorExecutable(t, "ICHNORA_CONTEXT_SELECTOR_RUNNER")
		info, err := os.Stat(s.runner)
		if err != nil || !info.Mode().IsRegular() {
			t.Fatal("selector must be an executable file")
		}
	default:
		t.Fatal("unknown selection source")
	}
	return s
}

// An intentionally simple protocol control. It knows neither fixture labels
// nor the later grader and never reports token usage as measured inference.
func fixtureRanking(input []byte) ([]byte, error) {
	var in selectorInput
	if err := contract.Decode(bytes.NewReader(input), &in); err != nil {
		return nil, err
	}
	ids := []string{}
	for _, item := range in.Shortlist.Items {
		for word := range strings.FieldsSeq(in.Task) {
			if strings.Contains(item.Description, "-"+word+".") {
				ids = append(ids, item.ID)
				break
			}
		}
	}
	return json.Marshal(map[string]any{"model": "fixture", "model_calls": 1, "decision": map[string]any{"ids": ids}})
}

const selectorOutputLimit = 8192

type cappedOutput struct {
	buf      bytes.Buffer
	overflow bool
}

func (b *cappedOutput) Write(p []byte) (int, error) {
	if len(p) > selectorOutputLimit-b.buf.Len() {
		b.overflow = true
		return 0, errors.New("selector output limit")
	}
	return b.buf.Write(p)
}

func runOfflineSelector(ctx context.Context, runner, home string, input []byte) ([]byte, string) {
	self, err := os.Executable()
	if err != nil {
		return nil, "launcher"
	}
	cmd := exec.CommandContext(ctx, self, "-test.run=^TestSidekickWorker$", "--", runner)
	var stdout cappedOutput
	cmd.Stdin, cmd.Stdout = bytes.NewReader(input), &stdout
	err = runFixtureCommand(cmd, home, []string{"HOME=" + home, "TMPDIR=" + home, "LANG=C", "LC_ALL=C", "PATH=" + home})
	switch {
	case stdout.overflow:
		return nil, "excessive_output"
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return nil, "timeout"
	case ctx.Err() != nil:
		return nil, "cancelled"
	case err != nil:
		return nil, "runner_failed"
	}
	return stdout.buf.Bytes(), ""
}

func parseRanking(raw []byte, list *contract.Shortlist, fixture bool) selectorResult {
	var result selectorResult
	result.Fallback = "invalid_envelope"
	var reply recallOutput
	if len(raw) > selectorOutputLimit || contract.Decode(bytes.NewReader(raw), &reply) != nil || strings.TrimSpace(reply.Model) == "" || len(reply.Model) > 120 || reply.Calls != 1 {
		return result
	}
	if !fixture {
		if reply.Model == "fixture" || reply.Input < 1 || reply.Output < 1 || reply.Input > 1<<30 || reply.Output > 1<<30 {
			result.Fallback = "missing_usage"
			return result
		}
		result.Calls, result.Input, result.Output = &reply.Calls, &reply.Input, &reply.Output
	}
	result.Model = reply.Model
	result.Fallback = "invalid_decision"
	var decision struct {
		IDs []string `json:"ids"`
	}
	if !contract.UnambiguousObject(reply.Decision) || decodeEvaluationDecision(reply.Decision, resolvedContextSelector, &decision) != nil || decision.IDs == nil {
		return result
	}
	available := map[string]bool{}
	for _, item := range list.Items {
		available[item.ID] = true
	}
	for _, id := range decision.IDs {
		if !available[id] {
			return result
		}
		delete(available, id)
	}
	result.Fallback = ""
	result.proposal = &contract.Proposal{Snapshot: list.Snapshot, IDs: decision.IDs}
	return result
}

// Serial, one-shot calls. An identical snapshot reuses only the ID decision.
func (s *offlineSelector) rank(ctx context.Context, list *contract.Shortlist) selectorResult {
	s.mu.Lock()
	if s.cancel != nil && list.Snapshot != s.active {
		s.cancel()
	}
	s.active = list.Snapshot
	s.mu.Unlock()
	s.serial.Lock()
	defer s.serial.Unlock()
	if s.mode == "off" || len(list.Items) == 0 {
		return selectorResult{}
	}
	s.mu.Lock()
	if ctx.Err() != nil || s.active != list.Snapshot {
		s.mu.Unlock()
		return selectorResult{selectorMeasurement: selectorMeasurement{Fallback: "cancelled"}}
	}
	call, cancel := context.WithTimeout(ctx, 8*time.Second)
	s.cancel = cancel
	s.mu.Unlock()
	defer cancel()
	if s.last != nil && s.snapshot == list.Snapshot {
		return *s.last
	}
	in := selectorInput{Task: list.Objective + "\n" + list.NextAction}
	in.Shortlist.Items = list.Items
	input, err := json.Marshal(in)
	if err != nil || len(input) > 32768 {
		return selectorResult{selectorMeasurement: selectorMeasurement{Fallback: "input_limit"}}
	}
	start := time.Now()
	var raw []byte
	var r selectorResult
	if s.runner == "" {
		raw, err = fixtureRanking(input)
		if err != nil {
			r.Fallback = "fixture_failed"
		}
	} else {
		raw, r.Fallback = runOfflineSelector(call, s.runner, s.home, input)
	}
	if r.Fallback == "" {
		r = parseRanking(raw, list, s.runner == "")
	}
	r.ColdUS = new(time.Since(start).Microseconds())
	if errors.Is(call.Err(), context.Canceled) {
		r.Fallback, r.proposal = "cancelled", nil
		return r
	}
	s.snapshot, s.last = list.Snapshot, &r
	return r
}

func TestSidekickProtocol(t *testing.T) {
	list := &contract.Shortlist{Snapshot: "current", Objective: "Compare", NextAction: "Use red queue", Items: []contract.Candidate{{ID: "first", Description: "queue-blue.txt"}, {ID: "second", Description: "queue-red.txt"}}}
	for _, mode := range []string{"off", "shadow", "assist"} {
		s := newOfflineSelector(t, mode, "fixture")
		r := s.rank(t.Context(), list)
		if mode == "off" {
			if r.proposal != nil || r.ColdUS != nil {
				t.Fatal("off invoked selector")
			}
		} else if r.Fallback != "" || !slices.Equal(r.proposal.IDs, []string{"second"}) || s.rank(t.Context(), list).proposal != r.proposal {
			t.Fatalf("bad fixture decision: %+v", r)
		}
	}
	s := newOfflineSelector(t, "assist", "fixture")
	obsolete, cancel := context.WithCancel(t.Context())
	defer cancel()
	s.active, s.cancel = "previous", cancel
	if next := s.rank(t.Context(), list); obsolete.Err() == nil || next.proposal == nil {
		t.Fatal("superseded selection not cancelled")
	}
	if late := s.rank(obsolete, list); late.Fallback != "cancelled" || late.proposal != nil {
		t.Fatal("cancelled handoff used a cached selection")
	}
	good := `{"model":"test","model_calls":1,"input_tokens":2,"output_tokens":1,"decision":{"ids":["first"]}}`
	for _, bad := range []string{
		`{}`, strings.Replace(good, `"first"`, `"missing"`, 1), strings.Replace(good, `"first"`, `"first","first"`, 1),
		strings.Replace(good, `"ids":`, `"ids":[],"ids":`, 1), strings.Replace(good, `"ids":`, `"text":"edited","ids":`, 1),
		strings.Replace(good, `"model_calls":1`, `"model_calls":2`, 1), strings.Replace(good, `"input_tokens":2`, `"input_tokens":0`, 1),
		strings.Replace(good, `"model":`, `"extra":1,"model":`, 1), strings.Replace(good, `["first"]`, `null`, 1),
	} {
		if r := parseRanking([]byte(bad), list, false); r.proposal != nil || r.Fallback == "" {
			t.Fatal("bad decision admitted")
		}
	}
	if runtime.GOOS != "linux" {
		return
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ script, want string }{
		{fmt.Sprintf(`test -z "${ICHNORA_SOCKET:-}" && test "$HOME" = "$PWD" && printf '%%s' '%s'`, good), ""},
		{`printf '%09000d' 1`, "excessive_output"},
		{`exit 7`, "runner_failed"},
		{`while :; do :; done`, "timeout"},
	} {
		home := t.TempDir()
		runner := filepath.Join(home, "fixture")
		if err := os.WriteFile(runner, []byte("#!"+sh+"\n"+tc.script+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
		timeout := 5 * time.Second
		if tc.want == "timeout" {
			timeout = 100 * time.Millisecond
		}
		ctx, cancel := context.WithTimeout(t.Context(), timeout)
		raw, reason := runOfflineSelector(ctx, runner, home, nil)
		cancel()
		if reason != tc.want || reason == "" && string(raw) != good {
			t.Fatalf("runner: %q, want %q", reason, tc.want)
		}
	}
}
