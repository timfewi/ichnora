package integration

import (
	"fmt"
	"slices"
	"strings"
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

func TestSingleWordMatches(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	writeFile(t, e.alpha+"/now.txt", "here\n")
	ref := []contract.Ref{{Kind: "file", Path: "now.txt"}}
	id := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "observation", Title: "Tokens rotate at night",
		Body: "The scheduler writes them.", Support: ref, Depends: ref})[0]
	recalled := func(query string) bool {
		return strings.Contains(e.cli(e.alpha, `{"query":"`+query+`"}`, "recall").Raw, id)
	}
	// Two topic words and one hit in the text: an explicit search shows it.
	got := e.search(e.alpha, "scheduler timeout")
	if len(got.Items) != 1 || !got.Items[0].WeakMatch || recalled("scheduler timeout") {
		t.Fatalf("a single word in the text must stay weak: %+v", got.Items)
	}
	for _, flag := range []string{"--file", "--file-filter"} {
		got = e.search(e.alpha, "scheduler timeout", flag, "now.txt")
		if len(got.Items) != 1 || got.Items[0].WeakMatch {
			t.Fatalf("%s: a claim about the given file is no coincidence: %+v", flag, got.Items)
		}
	}
	if got := e.search(e.alpha, "token timeout"); len(got.Items) != 1 || got.Items[0].WeakMatch || !recalled("token timeout") {
		t.Fatalf("a word in the title is enough: %+v", got.Items)
	}
	hidden := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "observation", Title: "See clm_0123456789abcdef01234567",
		Body: "It names a gateway.", Support: ref, Depends: ref})[0]
	if got := e.search(e.alpha, "gateway unavailable timeout"); len(got.Items) != 1 || got.Items[0].ID != hidden || !got.Items[0].WeakMatch {
		t.Fatalf("the replacement of a hidden ID must not match: %+v", got.Items)
	}
	for _, query := range []string{"them", "the at", "what is it", "don't"} {
		if got := e.search(e.alpha, query); len(got.Items) != 0 || !got.Complete || recalled(query) {
			t.Fatalf("common words %q selected %+v", query, got.Items)
		}
	}
	for _, query := range []string{strings.Repeat("x", 65), "___"} {
		if r := e.cli(e.alpha, "", "search", query, "--file-filter", "now.txt"); r.errCode() != contract.CodeInvalid {
			t.Fatalf("query %q has no searchable word: %s", query, r.Raw)
		}
	}
	e.captureIDs(e.alpha, contract.ClaimInput{Kind: "observation", Title: "Tokens expire", Support: ref, Depends: ref})
	e.captureIDs(e.alpha, contract.ClaimInput{Kind: "observation", Title: "Rotation interval",
		Body: "The interval is documented in " + strings.Repeat("x", 70) + ".", Support: ref, Depends: ref})
	if got := e.search(e.alpha, "interval", "--question", "Which interval applies?"); len(got.Items) != 1 || got.Followup != nil {
		t.Fatalf("a follow-up without a searchable word must be left out: %+v", got)
	}
	page := e.search(e.alpha, "tokens", "--limit", "1")
	if page.NextCursor == "" {
		t.Fatalf("expected a second page: %+v", page)
	}
	if r := e.cli(e.alpha, "", "search", "them", "--limit", "1", "--cursor", page.NextCursor); r.errCode() != contract.CodeCursorExpired && r.errCode() != contract.CodeInvalid {
		t.Fatalf("common words accept the cursor of another query: %s", r.Raw)
	}
	if got := e.search(e.alpha, "what is it", "--file-filter", "now.txt"); len(got.Items) != 4 {
		t.Fatalf("a file selection must not depend on common words: %+v", got.Items)
	}
}

func TestContextWeighsReferencesAndObjective(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	capture := func(title, body string, ref contract.Ref) string {
		return e.captureIDs(e.alpha, contract.ClaimInput{Kind: "observation", Title: title, Body: body,
			Support: []contract.Ref{ref}, Depends: []contract.Ref{ref}})[0]
	}
	writeFile(t, e.alpha+"/note.txt", "here\n")
	writeFile(t, e.alpha+"/first.txt", "here\n")
	note, first := contract.Ref{Kind: "file", Path: "note.txt"}, contract.Ref{Kind: "file", Path: "first.txt"}
	full := capture("Overview", "The alpha beta gamma delta omega", note)
	file := capture("Entry point", "It uses alpha", first)
	symbol := capture("Cache entries", "One per socket", contract.Ref{Kind: "ast", Path: "parser/cache.go", Symbol: "Key"})
	socket := capture("Limits", "The socket has a timeout", note)
	preview := func(args ...string) []string {
		t.Helper()
		var got contract.ContextResult
		e.must(e.alpha, "", append([]string{"context"}, args...)...).into(t, &got)
		var ids []string
		if got.Context != nil {
			for _, item := range got.Context.Items {
				ids = append(ids, item.ID)
			}
		}
		return ids
	}
	// The objective counts once, so a claim about a given file still leads.
	if got := preview("--objective", "alpha beta gamma delta omega", "--file", "first.txt"); !slices.Equal(got, []string{file, full}) {
		t.Errorf("a claim about the given file must lead: %v", got)
	}
	// The identifiers that select claims must also rank them in a long goal.
	filler := make([]string, 32)
	for i := range filler {
		filler[i] = fmt.Sprintf("topic%c%c", 'a'+i/8, 'a'+i%8)
	}
	all := capture("Identifiers", "It sets one_a two_b three_c four_d", note)
	some := capture("Mixture", "It sets one_a two_b for "+filler[0], note)
	goal := strings.Join(filler, " ") + " one_a two_b three_c four_d"
	if got := preview("--objective", goal); !slices.Equal(got, []string{all, some}) {
		t.Errorf("the claim with every identifier must lead: %v", got)
	}
	one := capture("First machine", "Widget42 gateway retry timeout", note)
	two := capture("Second machine", "Queue17 Disk99", note)
	if got := preview("--objective", "Widget42 Queue17 Disk99 gateway retry timeout"); !slices.Equal(got, []string{one, two}) {
		t.Errorf("the whole objective must decide the relevance: %v", got)
	}
	// Common words must not push a symbol out of the query.
	if got := preview(strings.Repeat("the ", 32) + "Key socket timeout"); !slices.Equal(got, []string{symbol, socket}) {
		t.Errorf("a claim about a named symbol must stay: %v", got)
	}
	// A word beyond the term limit names no symbol either.
	if got := preview("socket timeout " + strings.Join(filler[:30], " ") + " Key"); slices.Contains(got, symbol) || !slices.Contains(got, socket) {
		t.Errorf("a word beyond the limit must have no effect: %v", got)
	}
	if got := preview("keys socket timeout " + strings.Join(filler[:29], " ") + " Key"); slices.Contains(got, symbol) {
		t.Errorf("another form of the symbol must not count: %v", got)
	}
	if got := preview("keys socket timeout Key"); !slices.Contains(got, symbol) {
		t.Errorf("a repeated term still names the symbol: %v", got)
	}
	if got := preview("[unavailable] gateway retry disks"); !slices.Equal(got, []string{one}) {
		t.Errorf("unexpected claims for a query with a placeholder: %v", got)
	}
	exact := capture("Handler", "It calls FooBar", note)
	capture("Deployment fix", "It fixes the deployment", note)
	if got := preview("--objective", "fix foobar FooBar deployment"); !slices.Equal(got, []string{exact}) {
		t.Errorf("a plain spelling must not hide the identifier: %v", got)
	}
	number := capture("Case _123_456", "It stays open", note)
	if got := preview("--objective", "_123_456 gateway timeout"); !slices.Equal(got, []string{number}) {
		t.Errorf("a name made of numbers is an identifier too: %v", got)
	}
	secret := "clm_0123456789abcdef01234567"
	capture("AlphaBeta gateway", "It follows "+secret, note)
	guess := preview("--objective", secret+" AlphaZeta gateway")
	if other := preview("--objective", "clm_fedcba987654321001234567 AlphaZeta gateway"); !slices.Equal(guess, other) {
		t.Errorf("a hidden ID must not change the result: %v, %v", guess, other)
	}
	other := "clm_fedcba987654321001234567"
	for _, id := range []string{secret, "the " + secret} {
		if got := e.search(e.alpha, id, "--file-filter", "note.txt"); len(got.Items) != 0 {
			t.Errorf("a hidden ID must not list a file's claims: %+v", got.Items)
		}
	}
	var task contract.ResumeResult
	e.must(e.alpha, "{}", "task", "create", "--title", "Machines", "--checkpoint-stdin").into(t, &task)
	e.captureIDs(e.alpha, contract.ClaimInput{Kind: "observation", Title: "Third machine", TaskID: task.Task.ID,
		Support: []contract.Ref{note}, Depends: []contract.Ref{note}})
	for _, goal := range []string{secret, "the " + secret, secret + " the"} {
		if got := preview("--objective", goal, "--task", task.Task.ID); len(got) != 0 {
			t.Errorf("%s: a hidden ID must not list a task's claims: %v", goal, got)
		}
	}
	if got := preview("--objective", "the", "--task", task.Task.ID); len(got) != 1 {
		t.Errorf("common words must list the task's claims: %v", got)
	}
	if got := preview("--objective", secret+other+secret); len(got) != 0 {
		t.Errorf("joined hidden IDs must find nothing: %v", got)
	}
	for _, rest := range [][]string{{"Key", " socket timeout"}, {"--objective", "Key", " socket timeout"}} {
		ask := func(id string) []string {
			n := len(rest) - 2
			return preview(append(slices.Clone(rest[:n]), rest[n]+id+rest[n+1])...)
		}
		if got, want := ask(secret), ask("[unavailable]"); !slices.Equal(got, want) || !slices.Contains(got, symbol) {
			t.Errorf("%v: a symbol joined to a hidden ID must stay: %v, %v", rest, got, want)
		}
	}
	for _, id := range []string{secret, other} {
		capture("Widget77 "+strings.Replace(id, "_", " ", 1), "It is spelled out", note)
	}
	many := strings.Repeat("clm_ID ", 9)
	for _, goal := range []string{"Widget77 clm_ID", many + "Widget77", "clm_ID"} {
		first := preview("--objective", strings.ReplaceAll(goal, "clm_ID", secret))
		second := preview("--objective", strings.ReplaceAll(goal, "clm_ID", other))
		if !slices.Equal(first, second) || (goal == "clm_ID") != (len(first) == 0) {
			t.Errorf("%s: a hidden ID must not rank claims: %v, %v", goal, first, second)
		}
	}
	joined := "clm_111111111111111111111111"
	for _, title := range []string{"port" + joined + " " + secret, "portable port" + joined + " " + secret} {
		capture(title, "It has two references", note)
	}
	capture("Override __new__"+joined+" "+secret, "It has two references", note)
	for _, args := range [][]string{{"port "}, {"--objective", "port "}, {"__new__ "}} {
		ask := func(id string) []string {
			return preview(append(slices.Clone(args[:len(args)-1]), args[len(args)-1]+id)...)
		}
		if guess, other := ask(secret), ask("clm_fedcba987654321001234567"); !slices.Equal(guess, other) {
			t.Errorf("%v: a word joined to an ID must not reveal another one: %v, %v", args, guess, other)
		}
	}
}
