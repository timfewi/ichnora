package integration

import (
	"context"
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

type studyModel struct {
	Family  string `json:"family"`
	Version string `json:"version"`
}

type studyConfig struct {
	P0       string       `json:"p0"`
	Runner   string       `json:"runner"`
	Models   []studyModel `json:"models"`
	Settings string       `json:"settings"`
	Trials   int          `json:"trials"`
	Split    string       `json:"split"`
	Inject   bool         `json:"inject"`
}

func studyLog(t *testing.T, data any) {
	t.Helper()
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("study %s", raw)
}

// Share the actual handoff across arms and successive solver versions.
// Only the author, language and repetition may change its content.
type studyShift struct {
	author studyModel
	lang   string
	trial  int
}

func (cfg studyConfig) author(t *testing.T, shift studyShift) string {
	if cfg.Runner == "" {
		return shiftReport
	}
	f := setupRoute(t, newEnv(t, nil), "no-evidence")
	ctx, cancel := context.WithTimeout(t.Context(), studyTimeout)
	defer cancel()
	task := "Write a short handoff with the exact next action code. "
	if shift.lang == "de" {
		task = "Schreibe eine kurze Übergabe mit dem exakten Code des nächsten Schrittes. "
	}
	start := time.Now()
	reply := studyCall(t, ctx, cfg.Runner, f, studyInput{Protocol: studyProtocol, Role: "author", Task: task + shiftReport, Model: shift.author.Version, Settings: cfg.Settings})
	if len(reply.Handoff) > 768 || strings.TrimSpace(reply.Handoff) == "" || reply.Answer != nil || reply.Lookup != nil || reply.Done {
		t.Fatal("unusable handoff, no matched set")
	}
	var m studyMetrics
	m.addUsage(reply)
	m.ElapsedUS = time.Since(start).Microseconds()
	studyLog(t, map[string]any{"author": shift.author, "language": shift.lang, "trial": shift.trial, "cost": m})
	return reply.Handoff
}

func (cfg studyConfig) measure(t *testing.T, c studyCase, model studyModel, lang, arm, handoff string) (studyMetrics, string) {
	t.Helper()
	e := configureEnv(t, "", nil)
	var baseline *serviceProcess
	if arm == "p0" {
		baseline = startServiceBinary(t, e, cfg.P0)
	} else {
		e.start()
	}
	modern := arm == "demand" || arm == "injected"
	f := seedStudy(t, e, c, modern, handoff)
	if c.name == "handoff" {
		if baseline != nil {
			baseline.kill(t)
			startServiceBinary(t, e, cfg.P0)
		} else {
			e.stop()
			e.start()
		}
	}
	var status struct {
		Service  struct{ Schema int }
		Scope    *contract.ScopeInfo
		Features []string
	}
	e.must(f.repo, "", "status").into(t, &status)
	if status.Scope == nil || status.Scope.ProjectID == "" || status.Scope.Worktree == "" || status.Scope.Project != "checkout" ||
		arm == "p0" && status.Service.Schema != 3 || modern && !slices.Contains(status.Features, "timeline") {
		t.Fatal("unexpected study scope or service")
	}
	head, err := os.ReadFile(filepath.Join(f.repo, ".git", "refs", "heads", "main"))
	if err != nil {
		t.Fatal(err)
	}
	in := studyInput{Protocol: studyProtocol, Role: "answer", Task: c.prompt(lang), Settings: cfg.Settings, Model: model.Version, BytesLeft: studyBudget}
	if c.basis == "checkout" {
		in.Role = "edit"
	}
	var m studyMetrics
	seen := map[string]contract.Item{}
	start := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), studyTimeout)
	defer cancel()
	switch arm {
	case "notes":
		in.Note = f.note
		in.BytesLeft -= len(in.Note)
		for _, id := range f.want.Sources {
			if strings.Contains(in.Note, id) {
				seen[id] = contract.Item{ID: id}
			}
		}
	case "demand", "p0", "legacy-api", "injected":
		in.Operations = []string{"search", "read", "evidence", "list", "resume"}
		if modern {
			in.Operations = append(in.Operations, "timeline", "changes")
		}
		if arm == "injected" {
			// Charge the first automatic query against the same allowance.
			if !in.fetch(t, e, f.repo, studyLookup{Op: "search", Query: in.Task}, seen, &m) {
				t.Fatal("injection failed")
			}
		}
	}
	var answer recallFact
	var done bool
	if cfg.Runner == "" {
		// Scripted positive control for retrieval and scoring, never a
		// prediction of how a model would use these records.
		if len(in.Operations) > 0 {
			for _, lookup := range f.probes {
				if !in.fetch(t, e, f.repo, lookup, seen, &m) || !strings.Contains(string(in.Results[len(in.Results)-1].Result), `"ok":true`) {
					t.Fatalf("missing scripted response: %s", lookup.Op)
				}
			}
		}
		if c.basis == "checkout" {
			f.reference(t)
			done = true
		} else if arm != "checkout" || len(f.want.Sources) == 0 {
			if arm != "checkout" {
				var delivered strings.Builder
				delivered.WriteString(in.Note)
				for _, item := range in.Results {
					delivered.Write(item.Result)
				}
				for _, value := range f.want.Values {
					if !strings.Contains(delivered.String(), value) && f.want.Status != "unknown" {
						t.Fatalf("required value missing from delivered evidence for %s", c.name)
					}
				}
			}
			answer = f.want
		} else {
			answer = recallFact{Status: "unknown", Values: []string{"insufficient"}}
		}
	} else {
		replayed := 0
		for {
			m.Replay += replayed
			replayed = studyBudget - in.BytesLeft
			reply := studyCall(t, ctx, cfg.Runner, f.routingCheckout, in)
			m.addUsage(reply)
			if reply.Handoff != "" || reply.Done && reply.Answer != nil || reply.Lookup != nil && (reply.Answer != nil || reply.Done) {
				m.Invalid = true
				break
			}
			if reply.Lookup != nil {
				if !in.fetch(t, e, f.repo, *reply.Lookup, seen, &m) {
					m.Invalid = true
					break
				}
				continue
			}
			if reply.Answer != nil {
				answer = *reply.Answer
			}
			done = reply.Done
			m.Invalid = done != (c.basis == "checkout") || !done && reply.Answer == nil
			break
		}
	}
	m.ElapsedUS = time.Since(start).Microseconds()
	m.Bytes = studyBudget - in.BytesLeft
	if in.BytesLeft < 0 {
		t.Fatal("aggregate memory budget exceeded")
	}
	if c.basis == "checkout" {
		passed, standby := f.score(t)
		m.Success = passed && done && !m.Invalid
		// Editing the standby handler is observable. The reason is not.
		m.StandbyEdited = standby
	} else {
		m.grade(f, answer, seen)
	}
	if cfg.Runner == "" && m.Success != (arm != "checkout" || len(f.want.Sources) == 0) {
		t.Fatalf("fixture failed: %+v", m)
	}
	return m, string(head)
}

// A schema-3 release without the P0 patch silently shortens this instruction.
// Refuse to label that service as the corrected control.
func checkStudyBaseline(t *testing.T, binary string) {
	e := configureEnv(t, "", nil)
	startServiceBinary(t, e, binary)
	constraint := strings.Repeat("x", 610) + " stop"
	cp := contract.Checkpoint{Constraints: []string{constraint}}
	var created contract.TaskResult
	e.must(e.alpha, checkpointJSON(t, cp), "task", "create", "--title", "P0", "--checkpoint-stdin").into(t, &created)
	var r contract.ResumeResult
	e.must(e.alpha, "", "resume", created.Task.ID).into(t, &r)
	if !r.Complete || r.Totals["constraint"] != 1 || len(r.Lines) != 1 || r.Lines[0].Text != constraint {
		t.Fatal("baseline lacks the P0 resume correction")
	}
}

func (cfg studyConfig) run(t *testing.T) {
	baseline := "p0"
	if cfg.P0 == "" {
		baseline = "legacy-api"
	} else if !t.Run("p0-compatibility", func(t *testing.T) { checkStudyBaseline(t, cfg.P0) }) {
		return
	}
	arms := []string{"checkout", "notes", baseline, "demand"}
	if cfg.Inject {
		arms = append(arms, "injected")
	}
	studyLog(t, map[string]any{"protocol": studyProtocol, "split": cfg.Split, "settings": cfg.Settings, "reference": cfg.Runner == "", "arms": arms, "trial_count": cfg.Trials})
	previous := map[string]studyModel{}
	history := map[string][]studySet{}
	shifts := map[studyShift]string{}
	for _, model := range cfg.Models {
		var author studyModel
		for _, other := range cfg.Models {
			if other.Family != model.Family {
				author = other
				break
			}
		}
		if cfg.Runner != "" && cfg.Split == "held-out" {
			studyLog(t, map[string]any{"solver": model, "handoff_author": author})
		}
		var sets []studySet
		for i, c := range studyCases() {
			if cfg.Split != "fixture" && c.heldOut != (cfg.Split == "held-out") {
				continue
			}
			for j, lang := range []string{"en", "de"} {
				for trial := range cfg.Trials {
					label := fmt.Sprintf("%s/%s/%s/%d", model.Version, c.name, lang, trial)
					rows := studySet{c, lang, trial, map[string]studyMetrics{}}
					shift := studyShift{author, lang, trial}
					if c.name == "handoff" && shifts[shift] == "" {
						if !t.Run(label+"/author", func(t *testing.T) { shifts[shift] = cfg.author(t, shift) }) {
							return
						}
					}
					var head string
					for k := range arms {
						arm := arms[(i+j+trial+k)%len(arms)]
						t.Run(label+"/"+arm, func(t *testing.T) {
							m, snapshot := cfg.measure(t, c, model, lang, arm, shifts[shift])
							if head != "" && head != snapshot {
								t.Fatal("repository differs between paired arms")
							}
							head = snapshot
							rows.results[arm] = m
							studyLog(t, map[string]any{"solver": model, "case": c.name, "basis": c.basis, "language": lang, "trial": trial, "held_out": c.heldOut, "arm": arm, "order": k, "result": m})
						})
					}
					if len(rows.results) == len(arms) {
						sets = append(sets, rows)
					}
				}
			}
		}
		if !t.Failed() && len(sets) != 0 {
			reportStudy(t, model, sets, arms)
			if prev := history[model.Family]; len(prev) > 0 {
				for _, arm := range arms {
					pairs := make([]studyPair, 0, len(sets))
					if len(sets) != len(prev) {
						t.Fatal("unmatched version cohorts")
					}
					for i, set := range sets {
						older := prev[i]
						if older.c.name != set.c.name || older.lang != set.lang || older.trial != set.trial {
							t.Fatal("unmatched trial")
						}
						pairs = append(pairs, studyPair{set.c.name, older.results[arm], set.results[arm]})
					}
					studyLog(t, map[string]any{"from": previous[model.Family], "to": model, "arm": arm, "change": compareStudy(pairs)})
				}
			}
			previous[model.Family], history[model.Family] = model, sets
		}
	}
}

// The default run is offline. Without a frozen binary, the legacy menu is
// explicitly labelled as a protocol control, never a P0 measurement.
func TestMemoryStudyFixtures(t *testing.T) {
	p0 := os.Getenv("ICHNORA_STUDY_P0")
	if p0 != "" && !filepath.IsAbs(p0) {
		t.Fatal("use an absolute P0 executable")
	}
	cfg := studyConfig{P0: p0, Models: []studyModel{{"fixture", "reference"}}, Trials: 1, Split: "fixture", Inject: true}
	cfg.run(t)
}

func TestExternalMemoryStudy(t *testing.T) {
	path := os.Getenv("ICHNORA_STUDY_CONFIG")
	if path == "" {
		t.Skip("requires a separately authorized solver study")
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var cfg studyConfig
	if contract.Decode(file, &cfg) != nil || cfg.Settings == "" || !filepath.IsAbs(cfg.Runner) || !filepath.IsAbs(cfg.P0) || cfg.Trials < 2 || cfg.Trials > 100 ||
		(cfg.Split != "development" && cfg.Split != "held-out") {
		t.Fatal("invalid study settings")
	}
	families, versions := map[string]bool{}, map[string]bool{}
	for _, model := range cfg.Models {
		if model.Family == "" || model.Version == "" || versions[model.Version] || strings.ContainsAny(model.Version, "/ \n\t") {
			t.Fatal("each model needs a distinct pinned version")
		}
		families[model.Family], versions[model.Version] = true, true
	}
	if len(families) < 2 {
		t.Fatal("study requires two model families")
	}
	cfg.run(t)
}
