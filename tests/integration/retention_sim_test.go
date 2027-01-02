package integration

import (
	"testing"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/core"
)

func TestProjectRetentionRemovesSelectedSIMAttempts(t *testing.T) {
	e := newEnv(t, nil)
	alpha := e.enroll(e.alpha)
	e.enroll(e.beta)
	for _, workspace := range []string{e.alpha, e.beta} {
		e.must(workspace, "", "sim", "propose", "cache", "ttl", "--cause", "stale entry",
			"--change", "shorten TTL", "--prediction", "fixture cases pass", "--context", "synthetic cache suite")
	}
	query := func(workspace string) []contract.SimAttempt {
		t.Helper()
		var history contract.SimHistory
		e.must(workspace, "", "sim", "history", "cache").into(t, &history)
		return history.Attempts
	}
	var preview, applied core.RetentionResult
	e.must(e.root, "", "retention", "preview", "--selector", "project", "--target", alpha).into(t, &preview)
	if preview.Counts["sim_attempts"] != 1 || len(query(e.alpha)) != 1 {
		t.Fatalf("preview should count one attempt without removing it: %+v", preview)
	}
	e.must(e.root, "", "retention", "apply", "--selector", "project", "--target", alpha,
		"--confirm", preview.Confirm).into(t, &applied)
	if !applied.Applied || applied.Counts["sim_attempts"] != 1 {
		t.Fatalf("project retention did not report deleting one attempt: %+v", applied)
	}
	if got := query(e.alpha); len(got) != 0 {
		t.Fatalf("project retention left attempts: %+v", got)
	}
	if got := query(e.beta); len(got) != 1 || got[0].Attempt != "ttl" {
		t.Fatalf("project retention changed the other project's history: %+v", got)
	}
}
