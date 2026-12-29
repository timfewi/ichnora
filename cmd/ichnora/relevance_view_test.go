package main

import (
	"slices"
	"testing"

	"github.com/timfewi/ichnora/internal/contract"
)

func TestRelevanceKeepsUsableAndConflictingClaims(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	for _, file := range []string{"old.txt", "now.txt"} {
		writeFile(t, e.alpha+"/"+file, "before\n")
	}
	claim := func(title, file string, contradicts ...string) string {
		ref := []contract.Ref{{Kind: "file", Path: file}}
		return e.captureIDs(e.alpha, contract.ClaimInput{Kind: "observation", Title: title, Support: ref, Depends: ref, Contradicts: contradicts})[0]
	}
	stale := claim("Harbor crane sensor calibration", "old.txt")
	weaker := claim("Crane operators work in pairs", "now.txt")
	writeFile(t, e.alpha+"/old.txt", "after\n")
	got := e.search(e.alpha, "harbor crane sensor calibration")
	if !slices.Equal(ids(got.Items), []string{weaker}) || got.Omitted.Stale != 1 || got.Items[0].WeakMatch {
		t.Fatalf("a stale claim %s displaced a usable one: %+v", stale, got)
	}

	limit := claim("Pump pressure limit is six bar", "now.txt")
	partner := claim("The relief valve opens at nine bar", "now.txt", limit)
	single := claim("Pump rooms are locked", "now.txt")
	got = e.search(e.alpha, "pump pressure limit bar")
	found := ids(got.Items)
	if len(found) != 2 || !slices.Contains(found, limit) || got.Omitted.Weak != 1 || !slices.Contains(found, partner) || slices.Contains(found, single) {
		t.Fatalf("want the strong claim, its weak conflict partner and one omission: %+v", got)
	}
	all := ids(e.search(e.alpha, "pump pressure limit bar", "--view", "all").Items)
	if !slices.Contains(all, single) {
		t.Fatalf("view all must list weak matches: %v", all)
	}
}
