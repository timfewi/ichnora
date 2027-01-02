package integration

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/timfewi/ichnora/internal/contract"
)

type cardAssessment struct {
	recallScore
	formatFailure      bool
	followupFailure    bool
	unsupportedCurrent int
}

func assessCard(decision json.RawMessage, want recallAnswer, visible map[string]contract.Item, previous []string) cardAssessment {
	answer, followup, err := parseRecallDecision(decision)
	if err != nil {
		return cardAssessment{formatFailure: true}
	}
	if followup != nil {
		return cardAssessment{followupFailure: true}
	}
	result := cardAssessment{recallScore: scoreRecall(answer, want, visible, previous)}
	for key, actual := range answer {
		if actual.Status == "current" && want[key].Status != "current" {
			result.unsupportedCurrent++
		}
	}
	return result
}

func (short cardAssessment) regresses(full cardAssessment) bool {
	return full.correct && !short.correct || full.supported && !short.supported ||
		short.staleAsCurrent > full.staleAsCurrent || short.unsupportedCurrent > full.unsupportedCurrent || short.formatFailure && !full.formatFailure || short.followupFailure && !full.followupFailure
}

func runCardRecall(t *testing.T, runner, skill string) {
	t.Helper()
	model := ""
	labels := [2]string{"full", "short"}
	var totalInput, finalSupported [2]int
	regressions, completed := 0, 0
	cases := slices.Concat(recallCases, recallHoldouts)
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cs, ids := setupRecall(t, c.claims)
			visible := make(map[string]contract.Item)
			want := recallExpectedIDs(c.want, ids)
			lookups := append([]recallLookup{{Query: c.initial}}, c.probes...)
			if len(lookups) > 1+recallFollowups {
				t.Fatal("too many scripted probes")
			}
			dirs := [2]string{t.TempDir(), t.TempDir()}
			var history [2][]recallExchange
			var inputTokens, outputTokens [2]int
			for round, lookup := range lookups {
				raw, _ := recallFetch(t, t.Context(), cs, lookup, visible, "")
				full, short := pairedRecallViews(t, raw, c.claims, ids)
				views := [2]json.RawMessage{full, short}
				var scores [2]cardAssessment
				for j := range views {
					arm := (i + round + j) % 2
					history[arm] = append(history[arm], recallExchange{Lookup: lookup, Result: views[arm]})
					input := recallInput{Task: c.question, Skill: skill, Results: history[arm]}
					reply := recallSolver(t, runner, dirs[arm], input)
					if model == "" {
						model = reply.Model
					}
					if reply.Model != model || reply.Calls != 1 {
						t.Fatalf("expected one call to %s, got %d to %s", model, reply.Calls, reply.Model)
					}
					inputTokens[arm] += reply.Input
					outputTokens[arm] += reply.Output
					score := assessCard(reply.Decision, want, visible, c.previous)
					scores[arm] = score
					if round == len(lookups)-1 && score.supported {
						finalSupported[arm]++
					}
					t.Logf("arm=%s round=%d correct=%t correct_with_sources=%t stale_as_current=%d unsupported_as_current=%d format_failure=%t followup_failure=%t missing_required_sources=%d evidence_failure=%t input_tokens=%d output_tokens=%d decision=%s", labels[arm], round+1, score.correct, score.supported, score.staleAsCurrent, score.unsupportedCurrent, score.formatFailure, score.followupFailure, missingRecallSources(want, visible), score.correct && !score.supported, reply.Input, reply.Output, reply.Decision)
				}
				if scores[1].regresses(scores[0]) {
					regressions++
					t.Logf("short regression at round %d", round+1)
				}
			}
			t.Logf("rounds=%d full_input_tokens=%d short_input_tokens=%d full_output_tokens=%d short_output_tokens=%d", len(lookups), inputTokens[0], inputTokens[1], outputTokens[0], outputTokens[1])
			completed++
			for arm := range totalInput {
				totalInput[arm] += inputTokens[arm]
			}
		})
	}
	if !t.Failed() && completed == len(cases) {
		candidate := finalSupported[0] > 0 && finalSupported[1] >= finalSupported[0] && regressions == 0 && totalInput[1] < totalInput[0]
		t.Logf("model=%s full_supported=%d short_supported=%d regressed_rounds=%d full_input_tokens=%d short_input_tokens=%d input_tokens_saved=%d candidate=%t", model, finalSupported[0], finalSupported[1], regressions, totalInput[0], totalInput[1], totalInput[0]-totalInput[1], candidate)
	}
}

func TestCardAssessmentRejectsCheaperWrongAnswers(t *testing.T) {
	want := recallAnswer{"tension": {Status: "unknown"}}
	supported := assessCard(json.RawMessage(`{"answer":[{"key":"tension","status":"unknown","values":[],"sources":[]}],"followup":null}`), want, nil, nil)
	unsafe := assessCard(json.RawMessage(`{"answer":[{"key":"tension","status":"current","values":["62"],"sources":[]}],"followup":null}`), want, nil, nil)
	invalid := assessCard(json.RawMessage(`{"followup":{"query":"more"}}`), want, nil, nil)
	if !supported.supported || unsafe.unsupportedCurrent != 1 || !unsafe.regresses(supported) || !invalid.formatFailure || !invalid.regresses(supported) || supported.regresses(supported) {
		t.Fatalf("full=%+v unsafe=%+v invalid=%+v", supported, unsafe, invalid)
	}
}
