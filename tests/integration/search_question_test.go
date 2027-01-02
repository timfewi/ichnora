package integration

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/timfewi/ichnora/internal/contract"
)

func searchQuestionMCP(t *testing.T, cs *mcp.ClientSession, req contract.SearchRequest) (contract.SearchResult, int) {
	t.Helper()
	var found contract.SearchResult
	raw := recallMCP(t, t.Context(), cs, "memory_search", req, &found)
	budget := req.MaxBytes
	if budget == 0 {
		budget = contract.DefaultBudget
	}
	if len(raw) > budget || found.Budget.MaxBytes != budget {
		t.Fatalf("memory_search returned %d bytes, advertised %d, want budget %d", len(raw), found.Budget.MaxBytes, budget)
	}
	return found, len(raw)
}

func TestMemorySearchQuestion(t *testing.T) {
	for _, c := range recallCases {
		t.Run(c.name, func(t *testing.T) {
			cs, claimIDs := setupRecall(t, c.claims)
			req := contract.SearchRequest{Query: c.initial}
			plain, plainBytes := searchQuestionMCP(t, cs, req)
			if plain.Followup != nil {
				t.Fatalf("search without a question returned a followup: %+v", plain.Followup)
			}
			var wantIDs []string
			for _, key := range c.initialSources {
				wantIDs = append(wantIDs, claimIDs[key])
			}
			if !slices.Equal(sortedRecall(ids(plain.Items)), sortedRecall(wantIDs)) {
				t.Fatalf("initial items %v, want %v", ids(plain.Items), wantIDs)
			}

			req.Question = c.question
			routed, _ := searchQuestionMCP(t, cs, req)
			extra := routed.Followup
			routed.Followup = nil
			if !reflect.DeepEqual(routed, plain) {
				t.Fatalf("routing changed the initial search result:\nplain: %+v\nrouted: %+v", plain, routed)
			}
			if len(c.probes) == 0 {
				if extra != nil {
					t.Fatalf("unexpected followup: %+v", extra)
				}
				return
			}
			if extra == nil || extra.Query == "" {
				t.Fatal("missing followup lookup")
			}
			var source, group, ref string
			switch c.name {
			case "paraphrase":
				source, group = "ledger", "working"
				if strings.EqualFold(extra.Query, c.initial) {
					t.Fatalf("empty initial search was retried without expansion: %q", extra.Query)
				}
			case "two-sources":
				source, group, ref = "cap", "working", claimIDs["sample"]
				if !strings.EqualFold(extra.Query, c.probes[0].Query) {
					t.Fatalf("query %q, want the target named by the initial item: %q", extra.Query, c.probes[0].Query)
				}
			case "history":
				source, group = "old", "history"
				if extra.Query != c.initial {
					t.Fatalf("historical lookup changed the query to %q", extra.Query)
				}
			default:
				t.Fatalf("no followup expectation for %q", c.name)
			}
			item := find(extra.Items, claimIDs[source])
			if extra.View != group || extra.ReferringClaimID != ref || item == nil || item.Group != group {
				t.Fatalf("want %s item %s via ref %q, got %+v", group, claimIDs[source], ref, extra)
			}

			if c.name == "two-sources" {
				t.Run("initial-evidence-wins-budget", func(t *testing.T) {
					req.MaxBytes = max(contract.MinBudget, plainBytes)
					req.Question = ""
					smallPlain, _ := searchQuestionMCP(t, cs, req)
					if find(smallPlain.Items, ref) == nil {
						t.Fatal("small-budget baseline must contain the referring claim")
					}
					req.Question = c.question
					smallRouted, _ := searchQuestionMCP(t, cs, req)
					if !reflect.DeepEqual(smallPlain, smallRouted) {
						t.Fatalf("followup displaced initial evidence:\nplain: %+v\nrouted: %+v", smallPlain, smallRouted)
					}
				})
			}
		})
	}
}

func TestSearchQuestionFollowupScopeAndLimit(t *testing.T) {
	e := newEnv(t, nil)
	alpha := e.enroll(e.alpha)
	e.enroll(e.beta)
	local := e.captureIDs(e.alpha,
		contract.ClaimInput{Kind: "observation", Title: "Almanac edition one"},
		contract.ClaimInput{Kind: "observation", Title: "Almanac edition two"})
	foreign := e.captureIDs(e.beta, contract.ClaimInput{Kind: "observation", Title: "Almanac foreign edition"})[0]

	args := []string{"unindexed", "--question", "Which almanac?"}
	all := e.search(e.alpha, args...)
	if all.Scope.ProjectID != alpha || len(all.Items) != 0 || all.Followup == nil {
		t.Fatalf("expected an empty initial page and an in-scope expanded lookup, got %+v", all)
	}
	if got := ids(all.Followup.Items); !slices.Equal(sortedRecall(got), sortedRecall(local)) {
		t.Fatalf("followup IDs %v, want only %v (foreign ID %s)", got, local, foreign)
	}
	limited := e.search(e.alpha, append(args, "--limit", "1")...)
	if limited.Followup == nil || len(limited.Followup.Items) != 1 || limited.Followup.Items[0].ID != all.Followup.Items[0].ID {
		t.Fatalf("limit=1 did not preserve the first scoped followup item: %+v", limited.Followup)
	}
}
