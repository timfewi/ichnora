package integration

import (
	"github.com/timfewi/ichnora/internal/contract"
	"slices"
	"testing"
)

func TestRoutedRecallFixtures(t *testing.T) {
	for _, c := range slices.Concat(recallCases, recallHoldouts) {
		t.Run(c.name, func(t *testing.T) {
			cs, ids := setupRecall(t, c.claims)
			visible := make(map[string]contract.Item)
			recallFetch(t, t.Context(), cs, recallLookup{Query: c.initial}, visible, c.question)
			score := scoreRecall(recallExpectedIDs(c.want, ids), recallExpectedIDs(c.want, ids), visible, c.previous)
			if score.supported != (len(c.probes) <= 1) {
				t.Fatalf("unexpected source coverage with one routed MCP call: %+v", score)
			}
		})
	}
}
