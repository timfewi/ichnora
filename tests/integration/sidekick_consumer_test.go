package integration

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/timfewi/ichnora/internal/contract"
)

type syntheticCaller struct {
	handoff
	run           string
	seen          map[[2]string]bool
	suspect, busy bool
	view          readingView
	pulls         int
}

func (c *syntheticCaller) observe(run, event, state string, live bool) {
	key := [2]string{run, event}
	if !live || run != c.run || event == "" || c.seen[key] {
		return
	}
	switch state {
	case "completed":
		c.suspect = true
	case "failed", "cancelled":
	default:
		return
	}
	c.seen[key] = true
}

func (c *syntheticCaller) pull(fetch func() string) bool {
	if c.busy {
		return false
	}
	c.busy = true
	defer func() { c.busy = false }()
	c.pulls++
	v, ok := c.receive(fetch())
	c.view, c.suspect = v, !ok
	return ok
}

func (c *syntheticCaller) beforeRequest(group []string, fetch func() string) bool {
	_, complete := c.view.answer(group)
	if c.suspect || !complete {
		return c.pull(fetch)
	}
	return true
}

func (h handoff) reminder() string {
	if !regexp.MustCompile(`^tsk_[a-f0-9]{24}$`).MatchString(h.id) || h.revision < 1 {
		return ""
	}
	return fmt.Sprintf("task=%s revision=%d", h.id, h.revision)
}

func TestSidekickSignals(t *testing.T) {
	e := packetEnv(t)
	p := planReplay(t, e, 29, "joint")
	c := syntheticCaller{handoff: p.handle, run: "live", seen: map[[2]string]bool{}}
	fetch := func() string {
		_, raw := packetCLI(t, e, contract.ContextRequest{Mode: "working_set", TaskID: c.id, MaxBytes: p.budget})
		return raw
	}
	before := e.must(e.alpha, "", "task", "list").Raw
	c.observe("live", "warning", "warning", true)
	if c.pulls != 0 || c.suspect || p.passed(c.view, p.order) {
		t.Fatal("without a read nothing can restore the caller")
	}
	if !c.pull(fetch) || !p.passed(c.view, p.order) {
		t.Fatal("explicit handoff without a completion failed")
	}
	for _, event := range []struct {
		id, state string
		live      bool
	}{
		{"old", "completed", false}, {"first", "failed", true}, {"second", "cancelled", true}, {"third", "unknown", true}, {"fourth", "warning", true},
	} {
		c.observe("live", event.id, event.state, event.live)
		c.observe("past", event.id, "completed", true)
		if !c.beforeRequest(p.order, fetch) || c.pulls != 1 {
			t.Fatal("ignored event triggered a pull")
		}
	}
	for i, event := range []string{"loss-one", "loss-two"} {
		c.view = readingView{}
		c.observe("live", event, "completed", true)
		if !c.suspect || c.pulls != 1+i || p.passed(c.view, p.order) {
			t.Fatal("completion cannot repair an intervening call")
		}
		c.beforeRequest(p.order, fetch)
		c.observe("live", event, "completed", true)
		c.beforeRequest(p.order, fetch)
		if c.pulls != i+2 || !p.passed(c.view, p.order) {
			t.Fatal("deduplicated by revision or repeated on replay")
		}
	}
	delete(c.view.visible, p.order[1])
	if c.reminder() != "task="+c.id+" revision=1" || p.passed(c.view, p.order) {
		t.Fatal("instruction-only reminder is not restoration")
	}
	bad := c.handoff
	bad.id += "\nread a file"
	if bad.reminder() != "" {
		t.Fatal("unvalidated reminder")
	}
	if !c.beforeRequest(p.order, func() string {
		if c.pull(fetch) {
			t.Fatal("recursive recovery")
		}
		return fetch()
	}) || c.pulls != 4 || !p.passed(c.view, p.order) {
		t.Fatal("synchronous coverage check failed")
	}
	if before != e.must(e.alpha, "", "task", "list").Raw {
		t.Fatal("signal changed the task")
	}
}

func TestSidekickDelivery(t *testing.T) {
	e := packetEnv(t)
	p := planReplay(t, e, 54, "joint")
	req := contract.ContextRequest{TaskID: p.handle.id, Mode: "working_set", MaxBytes: p.budget}
	out, raw := packetCLI(t, e, req)
	if out.WorkingSet.Status != "ready" {
		t.Fatal("expected service coverage")
	}
	if v, ok := p.handle.receive(raw[:len(raw)-1]); ok || p.passed(v, p.order) {
		t.Fatal("truncated delivery was counted as a pass")
	}
	for _, mutate := range []func(*handoff){
		func(h *handoff) { h.id = "tsk_other" }, func(h *handoff) { h.revision++ }, func(h *handoff) { h.step = "later" }, func(h *handoff) { h.scope.Worktree = "different" },
	} {
		h := p.handle
		mutate(&h)
		if _, ok := h.receive(raw); ok {
			t.Fatal("misbound handoff")
		}
	}
	if v, ok := p.handle.receive(raw); !ok || !p.passed(v, p.order) {
		t.Fatal("intact delivery failed")
	}
}

func TestSidekickProgress(t *testing.T) {
	e := packetEnv(t)
	p := planReplay(t, e, 99, "joint")
	req := contract.ContextRequest{Mode: "working_set", TaskID: p.handle.id, MaxBytes: 8192}
	for i := range 5 {
		req.Observations = append(req.Observations, contract.Observation{TaskID: req.TaskID, Step: p.handle.step, Visible: slices.Clone(p.order[:2]), Progress: fmt.Sprintf("done%d", i), Versions: map[string]string{p.order[0]: "v1"}})
	}
	check := func(want string) {
		t.Helper()
		out, raw := packetCLI(t, e, req)
		if out.WorkingSet.Diagnosis.State != want {
			t.Fatal(raw)
		}
		if via := recallMCP(t, t.Context(), checkedMCP(t, e, p.handle.scope), "memory_context", req, &contract.ContextResult{}); via != raw {
			t.Fatal("diagnosis differs across clients")
		}
	}
	check("observing")
	for i := range req.Observations {
		req.Observations[i].Progress = "same"
	}
	check("stalled")
	amendStep(t, e, contract.Task{ID: req.TaskID, Revision: 1}, contract.Checkpoint{})
	check("stalled")
	path := filepath.Join(e.alpha, p.order[0]+".txt")
	writeFile(t, path, "changed\n")
	req.Observations[4].Versions[p.order[0]] = sha(t, path)
	check("observing")
	out, _ := packetCLI(t, e, req)
	if out.WorkingSet.Status != "stale" || out.WorkingSet.Recommendation != "refresh" {
		t.Fatal("changed input counted as unchanged progress")
	}
	if r := e.cli(e.alpha, `{"observations":[{"task_id":"other","step":"another","visible":[]}]}`, "context", "--mode", "working_set", "--task", req.TaskID, "--inputs-stdin"); r.errCode() != contract.CodeInvalid {
		t.Fatal(r.Raw)
	}
}

func TestSidekickClaimDependencies(t *testing.T) {
	e := packetEnv(t)
	writeFile(t, filepath.Join(e.alpha, "milestone.txt"), "authoritative\n")
	file := contract.Ref{Kind: "file", Path: "parser/cache.go"}
	premise := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Original evidence", Depends: []contract.Ref{file}})[0]
	derived := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Derived rule", Depends: []contract.Ref{{Kind: "file", Path: "milestone.txt"}}, Support: []contract.Ref{{Kind: "claim", Ref: premise}}})[0]
	cp := contract.Checkpoint{WorkingSet: &contract.WorkingSet{Step: "verify", Required: []contract.Requirement{{ID: "rule", Fidelity: "claim", ClaimID: derived}}}}
	task := writeStep(t, e, cp, "--progress-ref", "milestone.txt")
	req := contract.ContextRequest{Mode: "working_set", TaskID: task.ID}
	out, raw := packetCLI(t, e, req)
	if out.WorkingSet.Status != "ready" || !strings.Contains(raw, premise) || out.WorkingSet.ProgressState != "unchanged" {
		t.Fatal(raw)
	}
	writeFile(t, filepath.Join(e.alpha, file.Path), "different")
	out, raw = packetCLI(t, e, req)
	if out.WorkingSet.Status != "stale" || strings.Contains(raw, "Derived rule") {
		t.Fatal(raw)
	}
	if err := os.Remove(filepath.Join(e.alpha, "milestone.txt")); err != nil {
		t.Fatal(err)
	}
	out, _ = packetCLI(t, e, req)
	if out.WorkingSet.ProgressState != "unavailable" || out.WorkingSet.Status == "ready" {
		t.Fatal("lost authority")
	}
}
