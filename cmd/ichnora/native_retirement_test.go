package main

import (
	"testing"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/server"
)

func TestRetiredNativeEntryPointsRejectRequests(t *testing.T) {
	e := newEnv(t, nil)
	for _, args := range [][]string{
		{"hook", "claude"}, {"import", "preview"}, {"reconcile"},
		{"enroll", e.alpha, "--collect"}, {"enroll", e.alpha, "--recall"},
		{"policy", e.alpha, "--harness", "claude"},
	} {
		if out := e.cli(e.root, "{}", args...); out.Code != 2 {
			t.Fatalf("retired CLI invocation %v returned exit %d: %s", args, out.Code, out.Raw)
		}
	}
	admin := server.Client{Socket: e.cfg.AdminSocket}
	for _, op := range []string{"hook", "import_preview", "import_apply", "reconcile"} {
		if _, err := admin.Call(t.Context(), op, map[string]any{}); err == nil || err.Code != contract.CodeInvalid {
			t.Fatalf("retired owner socket operation %s returned %v", op, err)
		}
	}
}
