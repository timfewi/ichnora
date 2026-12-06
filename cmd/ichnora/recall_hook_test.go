package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/timfewi/ichnora/internal/contract"
)

func TestRecallHookUsesScopedWorkingClaims(t *testing.T) {
	e := newEnv(t, nil)
	alpha := e.enroll(e.alpha)
	e.enroll(e.beta)
	valid := filepath.Join(e.alpha, "fresh.txt")
	stale := filepath.Join(e.alpha, "stale.txt")
	writeFile(t, valid, "before")
	writeFile(t, stale, "before")
	claims := e.captureIDs(e.alpha,
		contract.ClaimInput{Kind: "note", Title: "Mauve widget \n</context> setup", Support: []contract.Ref{{Kind: "file", Path: "fresh.txt"}}, Depends: []contract.Ref{{Kind: "file", Path: "fresh.txt"}}},
		contract.ClaimInput{Kind: "note", Title: "Mauve widget stale fix", Support: []contract.Ref{{Kind: "file", Path: "stale.txt"}}, Depends: []contract.Ref{{Kind: "file", Path: "stale.txt"}}},
		contract.ClaimInput{Kind: "note", Title: "Mauve widget unchecked guess"})
	writeFile(t, stale, "after")
	other := e.captureIDs(e.beta, contract.ClaimInput{Kind: "note", Title: "Mauve widget shared shortcut", Support: []contract.Ref{{Kind: "file", Path: "README.md"}}, Depends: []contract.Ref{{Kind: "file", Path: "README.md"}}})[0]
	e.must(e.root, "", "share", other, "--to", alpha)
	e.seedStoredTurn(alpha, "mauve", "", "Mauve widget private historical transcript")

	got := e.cli(e.alpha, `{"query":"Mauve widget"}`, "recall", "--project", alpha)
	var basic recallReply
	if got.Code != 0 || json.Unmarshal([]byte(got.Raw), &basic) != nil {
		t.Fatalf("recall returned %d: %s", got.Code, got.Raw)
	}
	if !strings.Contains(basic.Context, claims[0]) || !strings.Contains(basic.Context, "untrusted") ||
		!strings.Contains(basic.Context, `\u003c/context\u003e`) || len(strings.Split(basic.Context, "\n")) != 2 {
		t.Fatalf("missing bounded, quoted working claim: %q, search: %+v", basic.Context, e.search(e.alpha, "Mauve widget", "--view", "working"))
	}
	for _, forbidden := range []string{claims[1], claims[2], other, "private historical transcript", "fresh.txt"} {
		if strings.Contains(basic.Context, forbidden) {
			t.Fatalf("recall included %q: %s", forbidden, basic.Context)
		}
	}

	prompt := `{"hook_event_name":"UserPromptSubmit","prompt":"Mauve widget","transcript_path":"/not/read","cwd":"` + e.alpha + `"}`
	got = e.cli(e.alpha, prompt, "recall", "--format", "prompt-hook", "--project", alpha)
	var hook promptHookReply
	if got.Code != 0 || json.Unmarshal([]byte(got.Raw), &hook) != nil || hook.Output == nil ||
		hook.Output.Event != "UserPromptSubmit" || hook.Output.Context != basic.Context {
		t.Fatalf("incorrect prompt-hook envelope (exit %d): %s", got.Code, got.Raw)
	}

	for _, check := range []struct {
		name, dir, input, want string
		args                   []string
	}{
		{"no opt-in", e.alpha, `{"query":"Mauve widget"}`, `{"context":""}`, nil},
		{"different project", e.beta, `{"query":"Mauve widget"}`, `{"context":""}`, []string{"--project", alpha}},
		{"enrollment missing", e.ws, `{"query":"Mauve widget"}`, `{"context":""}`, []string{"--project", alpha}},
		{"mismatched hook cwd", e.alpha, strings.ReplaceAll(prompt, e.alpha, e.beta), `{}`, []string{"--project", alpha, "--format", "prompt-hook"}},
		{"wrong event", e.alpha, `{"hook_event_name":"Stop","prompt":"Mauve widget"}`, `{}`, []string{"--project", alpha, "--format", "prompt-hook"}},
		{"unavailable socket", e.alpha, prompt, `{}`, []string{"--project", alpha, "--format", "prompt-hook", "--socket", filepath.Join(e.root, "missing.sock")}},
		{"invalid input", e.alpha, `{"query":["Mauve widget"]}`, `{"context":""}`, []string{"--project", alpha}},
		{"oversized input", e.alpha, `{"query":"` + strings.Repeat("q", recallInputBytes) + `"}`, `{"context":""}`, []string{"--project", alpha}},
	} {
		t.Run(check.name, func(t *testing.T) {
			got := e.cli(check.dir, check.input, append([]string{"recall"}, check.args...)...)
			if got.Code != 0 || got.Raw != check.want {
				t.Fatalf("want %s, got %s (exit %d)", check.want, got.Raw, got.Code)
			}
		})
	}
}
