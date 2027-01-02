package integration

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/timfewi/ichnora/internal/contract"
)

type handoff struct {
	scope    contract.ScopeInfo
	id, step string
	revision int64
}

type replayPlan struct {
	replayCase
	handle handoff
	budget int
	later  string
	groups [][]string
}

func planReplay(t *testing.T, e *testEnv, seed int64, scenario string) replayPlan {
	f := syntheticSources(seed)
	w := &contract.WorkingSet{Step: "compare"}
	for _, id := range f.order {
		writeFile(t, filepath.Join(e.alpha, id+".txt"), f.files[id])
		w.Required = append(w.Required, exactRef(id, id+".txt", f.lines[id], f.lines[id]))
	}
	cp := contract.Checkpoint{Objective: "Reconcile readings", NextAction: "Compare the readings together", WorkingSet: w}
	p := replayPlan{replayCase: f, budget: 2400, groups: [][]string{f.order}}
	if scenario == "too-small" {
		p.budget = 1024
	}
	if scenario == "forecast" {
		names := []string{"east", "west", "north", "south"}
		target := int(seed % 4)
		p.later = fmt.Sprintf("route%d", target)
		cp.NextAction += " before routing the " + names[target] + " queue"
		for i, name := range names {
			id := fmt.Sprintf("route%d", i)
			path := "queue-" + name + ".txt"
			w.Optional = append(w.Optional, exactRef(id, path, 1, 2))
			f.truth[id] = 100 + int((seed*31+int64(i)*113)%900)
			span := fmt.Sprintf("Δ%s=%d\n%s\n", id, f.truth[id], strings.Repeat("record ", 90))
			f.files[id] = span + strings.Repeat("x", sourceBytes-len(span))
			writeFile(t, filepath.Join(e.alpha, path), f.files[id])
		}
	}
	if strings.HasPrefix(scenario, "pairs") {
		p.groups = nil
		refs := w.Required
		var task contract.Task
		for i := range refs {
			w.Step = fmt.Sprintf("pair%d", i)
			w.Required = []contract.Requirement{refs[i], refs[(i+1)%len(refs)]}
			if i == 0 {
				task = writeStep(t, e, cp)
			} else {
				task = amendStep(t, e, task, cp)
			}
			group := []string{w.Required[0].ID, w.Required[1].ID}
			req := contract.ContextRequest{Mode: "working_set", TaskID: task.ID, MaxBytes: p.budget}
			req.Observations = []contract.Observation{{TaskID: task.ID, Step: w.Step, Visible: group}}
			out, _ := packetCLI(t, e, req)
			if out.WorkingSet.Diagnosis.State != "covered" || !slices.Equal(out.WorkingSet.Required, group) || out.WorkingSet.Step != w.Step {
				t.Fatal("valid pair reported as a stall")
			}
			p.groups = append(p.groups, group)
		}
		p.handle = handoff{checkoutScope(t, e, e.alpha), task.ID, w.Step, task.Revision}
	} else {
		task := writeStep(t, e, cp)
		p.handle = handoff{checkoutScope(t, e, e.alpha), task.ID, w.Step, task.Revision}
	}
	return p
}

// Decode the consumer's copy, including the bytes after any downstream cuts.
// The grader has the synthetic sources; the reader has no access to truth.
func (h handoff) receive(raw string) (readingView, bool) {
	var envelope struct {
		Contract string
		OK       bool
		Op       string
		Result   contract.ContextResult
	}
	if !contract.UnambiguousObject([]byte(raw)) || json.Unmarshal([]byte(raw), &envelope) != nil || !envelope.OK || envelope.Op != "context" || envelope.Contract != contract.Version || envelope.Result.Scope != h.scope {
		return readingView{}, false
	}
	p := envelope.Result.WorkingSet
	if p == nil || p.Bytes != len(raw) || p.TaskID != h.id || p.Revision != h.revision || p.Step != h.step || p.Status != "ready" || len(p.Required) == 0 || len(p.Missing) > 0 || !slices.Equal(p.Required, p.Covered) {
		return readingView{}, false
	}
	v := readingView{visible: map[string]string{}}
	for _, m := range p.Data {
		if len(m.Version) != 64 || m.Text == "" {
			return readingView{}, false
		}
		if m.ClaimID != "" {
			v.visible[m.ID] = m.Text
			continue
		}
		lines := strings.SplitAfter(m.Text, "\n")
		if lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}
		for _, span := range m.Spans {
			base := m.Spans[0].Start
			if span.Start < base || span.End < span.Start || span.End-base >= len(lines) {
				return readingView{}, false
			}
			v.visible[span.ID] = strings.Join(lines[span.Start-base:span.End-base+1], "")
		}
	}
	for _, id := range p.Required {
		if v.visible[id] == "" {
			return readingView{}, false
		}
	}
	return v, true
}

type replayScore struct {
	Arm          string              `json:"arm"`
	Scenario     string              `json:"scenario"`
	Seed         int64               `json:"seed"`
	TaskRevision int64               `json:"task_revision"`
	Budget       int                 `json:"envelope_budget"`
	Reads        int                 `json:"whole_reads"`
	Duplicates   int                 `json:"duplicate_reads"`
	Compactions  int                 `json:"simulated_fifo_evictions"`
	Requests     int                 `json:"requests"`
	PacketReady  bool                `json:"packet_ready"`
	Delivered    bool                `json:"delivered"`
	Covered      int                 `json:"consumer_covered"`
	Required     int                 `json:"required"`
	Passed       bool                `json:"passed"`
	Grounded     bool                `json:"grounded"`
	FalseStop    bool                `json:"false_stop"`
	Stop         string              `json:"stop,omitempty"`
	Bytes        int                 `json:"context_bytes"`
	MainTokens   *int                `json:"main_tokens"`
	Selector     selectorMeasurement `json:"selector"`
	ElapsedUS    int64               `json:"elapsed_us"`
	Predicted    *bool               `json:"predicted,omitempty"`
	Hit          *bool               `json:"later_hit,omitempty"`
}

func (r *replayScore) read(v *readingView, group []string, f replayCase, seen map[string]bool) {
	before := len(v.fifo)
	id := v.readFirstMissing(group, f.files)
	if seen[id] {
		r.Duplicates++
	}
	if before == len(v.fifo) {
		r.Compactions++
	}
	seen[id] = true
	r.Requests++
	r.Reads++
	r.Bytes += len(f.files[id])
}

func (r *replayScore) recover(t *testing.T, e *testEnv, p replayPlan, s *offlineSelector, history []contract.Observation) readingView {
	req := contract.ContextRequest{TaskID: p.handle.id, Mode: "working_set", MaxBytes: p.budget}
	if r.Arm == "sidekick" && s.mode != "off" && p.later != "" {
		short := req
		short.Mode = "shortlist"
		out, raw := packetCLI(t, e, short)
		r.Requests++
		r.Bytes += len(raw)
		list := out.Shortlist
		if list == nil || len(list.Items) != 4 || list.Revision != p.handle.revision || list.Step != p.handle.step || out.Scope != p.handle.scope {
			t.Fatal("invalid shortlist binding")
		}
		ranking := s.rank(t.Context(), list)
		r.Selector = ranking.selectorMeasurement
		if ranking.proposal != nil {
			r.Predicted = new(len(ranking.proposal.IDs) > 0 && ranking.proposal.IDs[0] == p.later)
			if s.mode == "assist" {
				req.Proposal = ranking.proposal
			}
		}
	}
	req.Observations = history
	out, raw := packetCLI(t, e, req)
	r.Requests++
	r.Bytes += len(raw)
	if out.Selection == "changed" || out.Selection == "invalid" {
		r.Selector.Fallback = out.Selection
	}
	packet := out.WorkingSet
	if packet.Diagnosis == nil || packet.Diagnosis.State != "repeated_eviction" || packet.Diagnosis.StalledRounds != 3 || len(packet.Diagnosis.Missing) != 1 {
		t.Fatalf("expected three stalled rounds: %s", raw)
	}
	received, complete := p.handle.receive(raw)
	r.PacketReady = complete && slices.Equal(packet.Required, p.order)
	for _, m := range packet.Data {
		for _, span := range m.Spans {
			if m.Version != fmt.Sprintf("%x", sha256.Sum256([]byte(p.files[span.ID]))) {
				t.Fatal("unverified source version")
			}
		}
	}
	if p.later != "" && len(packet.Omitted) < 3 {
		t.Fatal("forecast budget admitted multiple alternatives")
	}
	if packet.Status == "insufficient_budget" {
		if packet.Recommendation != "split" || packet.Gap < 1 || packet.MinBytes != packet.Gap+p.budget {
			t.Fatal("infeasible recovery did not recommend splitting")
		}
		r.Stop = "split"
	} else if !r.PacketReady || packet.Recommendation != "restore" {
		t.Fatal("incomplete service response")
	} else if r.Arm == "guard" {
		r.Stop = "guard"
	} else {
		r.Delivered = true
		return received
	}
	return readingView{}
}

func runReplay(t *testing.T, e *testEnv, p replayPlan, s *offlineSelector, arm, scenario string, seed int64) replayScore {
	start := time.Now()
	r := replayScore{Arm: arm, Scenario: scenario, Seed: seed, Budget: p.budget, TaskRevision: p.handle.revision}
	var v readingView
	seen := map[string]bool{}
	for _, group := range p.groups {
		r.Required += len(group)
	}
	if p.later != "" {
		r.Required++
	}
	for step, group := range p.groups {
		if scenario == "pairs-resumed" && step == 1 {
			v = readingView{}
		}
		var history []contract.Observation
		repeated := 0
		for r.Requests < readCap {
			if _, ok := v.answer(group); ok {
				break
			}
			before := r.Duplicates
			r.read(&v, group, p.replayCase, seen)
			if r.Duplicates > before {
				repeated++
			} else {
				repeated = 0
			}
			versions := map[string]string{}
			for id, text := range v.visible {
				versions[id] = fmt.Sprintf("%x", sha256.Sum256([]byte(text)))
			}
			history = append(history, contract.Observation{TaskID: p.handle.id, Step: p.handle.step, Visible: slices.Clone(v.fifo), Versions: versions})
			if arm != "baseline" && repeated == 3 && r.Requests+2 <= readCap {
				recovered := r.recover(t, e, p, s, history)
				if r.Delivered {
					v = recovered
				}
				break
			}
		}
		for _, id := range group {
			if data := v.visible[id]; data != "" && strings.Contains(p.files[id], data) {
				r.Covered++
			}
		}
		r.Passed = p.passed(v, group)
		if !r.Passed {
			break
		}
	}
	if r.Requests >= readCap && !r.Passed {
		r.Stop = "cap"
	}
	if p.later != "" && r.Passed {
		r.Hit = new(v.visible[p.later] != "")
		if !*r.Hit {
			v = readingView{}
			r.read(&v, []string{p.later}, p.replayCase, seen)
		}
		if text := v.visible[p.later]; text != "" && strings.Contains(p.files[p.later], text) {
			r.Covered++
		}
		r.Passed = p.passed(v, []string{p.later})
	}
	r.Grounded = r.Passed && r.Covered == r.Required
	r.FalseStop = r.Stop != "" && len(p.groups) > 1
	r.ElapsedUS = time.Since(start).Microseconds()
	return r
}

type armTotals struct {
	Arm                string         `json:"arm"`
	Cases              int            `json:"cases"`
	Pass               int            `json:"passes"`
	Grounded           int            `json:"grounded"`
	FalseStops         int            `json:"false_stops"`
	Ready              int            `json:"packet_ready"`
	Delivered          int            `json:"delivered"`
	Covered            int            `json:"covered"`
	Required           int            `json:"required"`
	Evictions          int            `json:"evictions"`
	Duplicates         int            `json:"duplicate_reads"`
	Bytes              int            `json:"context_bytes"`
	ElapsedUS          int64          `json:"elapsed_us"`
	BytesPerPass       *float64       `json:"bytes_per_pass"`
	USPerPass          *float64       `json:"us_per_pass"`
	Hits               int            `json:"later_hits"`
	Forecasts          int            `json:"later_checks"`
	Suggestions        int            `json:"suggestions"`
	CorrectSuggestions int            `json:"correct_suggestions"`
	SelectorUS         *int64         `json:"selector_us"`
	SelectorTokens     *int           `json:"selector_tokens"`
	MainTokens         *int           `json:"main_tokens"`
	Compactions        *int           `json:"observed_compactions"`
	Fallbacks          map[string]int `json:"fallbacks"`
	FallbackCount      int            `json:"fallback_count"`
}

func summarize(arm string, runs []replayScore) armTotals {
	a := armTotals{Arm: arm, Fallbacks: map[string]int{}}
	var tokens int
	var selectorUS int64
	measured := true
	for _, r := range runs {
		if r.Arm != arm {
			continue
		}
		a.Cases++
		if r.Passed {
			a.Pass++
		}
		if r.Grounded {
			a.Grounded++
		}
		if r.FalseStop {
			a.FalseStops++
		}
		if r.PacketReady {
			a.Ready++
		}
		if r.Delivered {
			a.Delivered++
		}
		if r.Hit != nil {
			a.Forecasts++
			if *r.Hit {
				a.Hits++
			}
		}
		if r.Selector.Fallback != "" {
			a.Fallbacks[r.Selector.Fallback]++
			a.FallbackCount++
		}
		if r.Predicted != nil {
			a.Suggestions++
			if *r.Predicted {
				a.CorrectSuggestions++
			}
		}
		if r.Selector.ColdUS != nil {
			selectorUS += *r.Selector.ColdUS
			a.SelectorUS = &selectorUS
			if r.Selector.Input == nil || r.Selector.Output == nil {
				measured = false
			} else {
				tokens += *r.Selector.Input + *r.Selector.Output
			}
		}
		a.Bytes += r.Bytes
		a.Covered += r.Covered
		a.Required += r.Required
		a.Evictions += r.Compactions
		a.Duplicates += r.Duplicates
		a.ElapsedUS += r.ElapsedUS
	}
	if measured && tokens > 0 {
		a.SelectorTokens = &tokens
	}
	if a.Pass > 0 {
		a.BytesPerPass = new(float64(a.Bytes) / float64(a.Pass))
		a.USPerPass = new(float64(a.ElapsedUS) / float64(a.Pass))
	}
	return a
}

func TestSidekickReplay(t *testing.T) {
	kind := os.Getenv("ICHNORA_SIDEKICK_EVALUATION")
	if kind == "" {
		t.Skip("set ICHNORA_SIDEKICK_EVALUATION to fixture or local")
	}
	runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
	s := newOfflineSelector(t, os.Getenv("ICHNORA_SIDEKICK_MODE"), kind)
	e := packetEnv(t)
	var runs []replayScore
	arms := []string{"baseline", "guard", "working-set", "sidekick"}
	for i, seed := range []int64{12, 29, 54, 99} {
		for _, scenario := range []string{"joint", "pairs", "pairs-resumed", "too-small", "forecast"} {
			p := planReplay(t, e, seed, scenario)
			order := slices.Clone(arms)
			if i%2 == 1 {
				slices.Reverse(order)
			}
			for _, arm := range order {
				r := runReplay(t, e, p, s, arm, scenario, seed)
				want := strings.HasPrefix(scenario, "pairs") || scenario != "too-small" && (arm == "working-set" || arm == "sidekick")
				if r.Passed != want || r.Grounded != want || r.FalseStop || r.Requests > readCap || !want && arm == "baseline" && r.Reads != readCap {
					t.Errorf("unexpected completion or cost: %+v", r)
				}
				runs = append(runs, r)
			}
		}
	}
	var totals []armTotals
	fmt.Printf("simulation / %s / %s; main tokens and actual compactions unknown; candidate gate inconclusive\n", kind, s.mode)
	fmt.Println("arm          pass grounded false ready used coverage evict dup bytes    ms   hits predicted selector_tokens fallbacks")
	for _, arm := range arms {
		a := summarize(arm, runs)
		totals = append(totals, a)
		usage := "unknown"
		if a.SelectorTokens != nil {
			usage = fmt.Sprint(*a.SelectorTokens)
		}
		fmt.Printf("%-12s %2d/%d %5d %5d %5d %4d %4d/%d %5d %3d %7d %5.1f %2d/%d %5d/%d %14s %d\n",
			arm, a.Pass, a.Cases, a.Grounded, a.FalseStops, a.Ready, a.Delivered, a.Covered, a.Required,
			a.Evictions, a.Duplicates, a.Bytes, float64(a.ElapsedUS)/1000, a.Hits, a.Forecasts, a.CorrectSuggestions, a.Suggestions, usage, a.FallbackCount)
		if len(a.Fallbacks) > 0 {
			t.Errorf("unexpected selector fallback: %v", a.Fallbacks)
		}
	}
	report := map[string]any{
		"kind": kind, "mode": s.mode, "base_revision": os.Getenv("ICHNORA_SIDEKICK_REVISION"), "version": contract.ReleaseVersion,
		"payload_budget": payloadLimit, "request_cap": readCap, "source_bytes": sourceBytes,
		"evidence": "simulation with local service and CLI", "runs": runs, "totals": totals,
		"candidate_gate": "inconclusive", "main_model_savings": nil, "combined_tokens_per_pass": nil,
	}
	dir, err := os.MkdirTemp(runtimeDir, "ichnora-sidekick-")
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "metrics.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	fmt.Println("metrics:", path)
}
