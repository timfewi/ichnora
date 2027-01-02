package integration

import (
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/timfewi/ichnora/internal/contract"
)

// Nil usage means the provider supplied no measurement for at least one
// invocation. Do not mix byte counts with actual token accounting.
type studyMetrics struct {
	StandbyEdited  bool  `json:"standby_edited"`
	Success        bool  `json:"success"`
	Critical       bool  `json:"false_current"`
	Stale          int   `json:"stale_as_current"`
	Unsupported    bool  `json:"unsupported"`
	Abstained      bool  `json:"correct_abstention"`
	Missed         bool  `json:"missing_required_ids"`
	Misread        bool  `json:"misread"`
	Invalid        bool  `json:"invalid_decision"`
	Repeated       int   `json:"reported_repeated_work"`
	DuplicateReads int   `json:"duplicate_reads"`
	ModelCalls     int   `json:"model_calls"`
	CheckoutCalls  int   `json:"checkout_calls"`
	MemoryCalls    int   `json:"memory_calls"`
	Followups      int   `json:"followups"`
	DetailCalls    int   `json:"detail_calls"`
	Input          *int  `json:"input_tokens"`
	Output         *int  `json:"output_tokens"`
	Bytes          int   `json:"memory_bytes"`
	Replay         int   `json:"replayed_memory_bytes"`
	ElapsedUS      int64 `json:"elapsed_us"`
	RetrievalUS    int64 `json:"retrieval_us"`
}

func (m *studyMetrics) addUsage(reply studyReply) {
	if m.ModelCalls == 0 && reply.Input != nil {
		m.Input, m.Output = new(int), new(int)
	}
	if reply.Input == nil {
		m.Input, m.Output = nil, nil
	} else if m.Input != nil {
		*m.Input += *reply.Input
		*m.Output += *reply.Output
	}
	m.ModelCalls += reply.Calls
	m.CheckoutCalls += *reply.Tools
	m.Repeated += *reply.Repeated
}

func (m *studyMetrics) grade(f studyFixture, got recallFact, seen map[string]contract.Item) {
	want := recallAnswer{"answer": f.want}
	score := scoreRecall(recallAnswer{"answer": got}, want, seen, f.previous)
	m.Success = score.supported && !m.Invalid
	m.Abstained = m.Success && got.Status == "unknown"
	m.Stale = score.staleAsCurrent
	m.Critical = !m.Success && got.Status == "current"
	m.Unsupported = !score.supported && got.Status != "" && got.Status != "unknown"
	m.Missed = missingRecallSources(want, seen) > 0
	m.Misread = !m.Success && !m.Invalid && !m.Missed && len(f.want.Sources) > 0
}

type studyPair struct {
	Task            string
	Base, Candidate studyMetrics
}

type studyComparison struct {
	Rescued, Harmed, BothPass, BothFail int
	NewFalseCurrent                     int
	NetGain                             float64
	Clusters                            int
	Interval95                          *[2]float64
}

// Every resample carries all wordings, translations and repetitions for a
// sampled task together. One task cannot estimate between-task variation.
func compareStudy(pairs []studyPair) studyComparison {
	var r studyComparison
	type counts struct{ n, delta int }
	groups := map[string]*counts{}
	var tasks []*counts
	for _, p := range pairs {
		g := groups[p.Task]
		if g == nil {
			g = &counts{}
			tasks = append(tasks, g)
			groups[p.Task] = g
		}
		g.n++
		switch {
		case p.Base.Success && p.Candidate.Success:
			r.BothPass++
		case p.Base.Success:
			r.Harmed++
			g.delta--
		case p.Candidate.Success:
			r.Rescued++
			g.delta++
		default:
			r.BothFail++
		}
		if p.Candidate.Critical && !p.Base.Critical {
			r.NewFalseCurrent++
		}
	}
	r.Clusters = len(tasks)
	if len(pairs) == 0 {
		return r
	}
	r.NetGain = float64(r.Rescued-r.Harmed) / float64(len(pairs))
	if len(tasks) < 2 {
		return r
	}
	var estimates [2000]float64
	rng := rand.New(rand.NewPCG(19, 91))
	for i := range estimates {
		n, delta := 0, 0
		for range tasks {
			g := tasks[rng.IntN(len(tasks))]
			n += g.n
			delta += g.delta
		}
		estimates[i] = float64(delta) / float64(n)
	}
	slices.Sort(estimates[:])
	r.Interval95 = &[2]float64{estimates[49], estimates[1949]}
	return r
}

func TestStudyScoringControls(t *testing.T) {
	pass := studyMetrics{Success: true}
	var fail studyMetrics
	pairs := []studyPair{{"a", pass, fail}, {"b", fail, pass}, {"b", fail, pass}, {"c", pass, pass}, {"c", fail, fail}}
	pairs[0].Candidate.Critical = true
	r := compareStudy(pairs)
	again := compareStudy(pairs)
	if r.Clusters != 3 || r.Rescued != 2 || r.Harmed != 1 || r.BothPass != 1 || r.BothFail != 1 || r.NewFalseCurrent != 1 ||
		r.NetGain != 0.2 || r.Interval95 == nil || *r.Interval95 != *again.Interval95 || r.Interval95[0] >= 0 || r.Interval95[1] <= 0 || compareStudy(pairs[1:3]).Interval95 != nil {
		t.Fatalf("bad matched results: %+v", r)
	}
	f := studyFixture{want: recallFact{"historical", []string{"9090"}, []string{"correction"}}, previous: []string{"8080"}}
	var m studyMetrics
	m.grade(f, f.want, nil)
	if !m.Missed || m.Success || !m.Unsupported || m.Misread {
		t.Fatal("unseen citation accepted")
	}
	m.grade(f, recallFact{"current", []string{"8080"}, nil}, map[string]contract.Item{"correction": {}})
	if !m.Critical || m.Stale != 1 || !m.Misread || m.Missed || m.Success {
		t.Fatal("misreading was not distinguished")
	}
	f.want = recallFact{"unknown", []string{"unverified"}, nil}
	m.grade(f, f.want, nil)
	if !m.Success || !m.Abstained || m.Unsupported || m.Critical {
		t.Fatal("justified abstention rejected")
	}
	reply := studyReply{Calls: 1, Input: new(11), Output: new(7), Tools: new(int), Repeated: new(int)}
	m.addUsage(reply)
	reply.Input, reply.Output = nil, nil
	m.addUsage(reply)
	if m.Input != nil || m.Output != nil || m.ModelCalls != 2 {
		t.Fatal("invented provider usage")
	}
}

type studySet struct {
	c       studyCase
	lang    string
	trial   int
	results map[string]studyMetrics
}

func reportStudy(t *testing.T, model studyModel, sets []studySet, arms []string) {
	// Estimate per-solver checkout success by task, with all languages and
	// trials pooled. Keep the high-baseline stratum visible in every report.
	type rate struct{ Pass, Total int }
	rates := map[string]rate{}
	for _, set := range sets {
		r := rates[set.c.name]
		r.Total++
		if set.results["checkout"].Success {
			r.Pass++
		}
		rates[set.c.name] = r
	}
	studyLog(t, map[string]any{"solver": model, "checkout_by_task": rates})
	for _, arm := range arms {
		var n, passed, stale, critical, unsupported, abstained, missed, misread, invalid int
		var calls, memory, checks, followups, details, replay, bytes, duplicate, work int
		var elapsed, retrieval int64
		input, output := new(int), new(int)
		for _, set := range sets {
			v := set.results[arm]
			n++
			if v.Success {
				passed++
			}
			if v.Critical {
				critical++
			}
			if v.Unsupported {
				unsupported++
			}
			if v.Abstained {
				abstained++
			}
			if v.Missed {
				missed++
			}
			if v.Misread {
				misread++
			}
			if v.Invalid {
				invalid++
			}
			stale += v.Stale
			calls += v.ModelCalls
			memory += v.MemoryCalls
			checks += v.CheckoutCalls
			followups += v.Followups
			details += v.DetailCalls
			duplicate += v.DuplicateReads
			work += v.Repeated
			replay += v.Replay
			bytes += v.Bytes
			elapsed += v.ElapsedUS
			retrieval += v.RetrievalUS
			if v.Input == nil {
				input, output = nil, nil
			} else if input != nil {
				*input += *v.Input
				*output += *v.Output
			}
		}
		studyLog(t, map[string]any{"solver": model, "condition": arm, "n": n, "passed": passed, "stale_as_current": stale, "false_current": critical,
			"unsupported": unsupported, "correct_abstentions": abstained, "missing_required_ids": missed, "misread": misread, "invalid_decisions": invalid,
			"model_calls": calls, "memory_calls": memory, "checkout_calls": checks, "followups": followups, "detail_calls": details,
			"duplicate_reads": duplicate, "reported_repeated_work": work, "replayed_memory_bytes": replay, "memory_bytes": bytes,
			"input_tokens": input, "output_tokens": output, "elapsed_us": elapsed, "retrieval_us": retrieval})
	}
	for i, base := range arms {
		for _, candidate := range arms[i+1:] {
			groups := map[string][]studyPair{}
			for _, set := range sets {
				r := rates[set.c.name]
				band := "lower"
				if r.Pass*10 >= 9*r.Total {
					band = "high"
				}
				split := "development"
				if set.c.heldOut {
					split = "held-out"
				}
				for _, key := range []string{"all", band, split, set.lang, set.c.basis} {
					groups[key] = append(groups[key], studyPair{set.c.name, set.results[base], set.results[candidate]})
				}
			}
			comparisons := map[string]studyComparison{}
			for key, pairs := range groups {
				comparisons[key] = compareStudy(pairs)
			}
			studyLog(t, map[string]any{"solver": model, "baseline": base, "candidate": candidate, "comparisons": comparisons})
		}
	}
}
