package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/core"
)

func TestExecutionWaitAdmission(t *testing.T) {
	s := New(new(core.Core), nil)
	for range maxJobRequests {
		s.jobSlots <- struct{}{}
		s.sem <- struct{}{}
	}
	ctx := context.WithValue(t.Context(), peerKey{}, peer{uid: os.Getuid(), cwd: func() string { return "/fixture" }})
	// Invalid bodies let us distinguish admission from a busy rejection
	// without opening a service or database.
	for _, tc := range []struct {
		op   string
		want contract.Code
	}{
		{"jobs", contract.CodeBusy},
		{"track", contract.CodeInvalid},
		{"status", contract.CodeInvalid},
	} {
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v2/"+tc.op, strings.NewReader("{"))
		w := httptest.NewRecorder()
		s.handle(w, r, map[contract.Role]bool{contract.RoleCapture: true, contract.RoleReader: true}, nil, false)
		var env contract.Response
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil || env.Error == nil || env.Error.Code != tc.want {
			t.Fatal(tc.op, w.Body.String(), err)
		}
	}
	if len(s.sem) != maxJobRequests || len(s.jobSlots) != maxJobRequests {
		t.Fatal("admission slot leaked")
	}
}

func TestExecutionCompletionBurst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := New(new(core.Core), nil)
		// 24 waiters and 8 simultaneous completions. A further job query
		// can take a job slot but must wait for one completion to leave.
		for range 24 {
			s.jobSlots <- struct{}{}
		}
		for range maxInFlight {
			s.sem <- struct{}{}
		}
		ctx := context.WithValue(t.Context(), peerKey{}, peer{uid: os.Getuid(), cwd: func() string { return "/fixture" }})
		call := func(ctx context.Context, op string) int {
			r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v2/"+op, strings.NewReader("{"))
			w := httptest.NewRecorder()
			s.handle(w, r, map[contract.Role]bool{contract.RoleReader: true}, nil, false)
			return w.Code
		}
		start := time.Now()
		if call(ctx, "status") != http.StatusServiceUnavailable || time.Since(start) != 0 {
			t.Fatal("ordinary request queued")
		}
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		if call(cancelled, "jobs") != http.StatusServiceUnavailable || time.Since(start) != 0 {
			t.Fatal("cancelled request queued")
		}
		if call(ctx, "jobs") != http.StatusServiceUnavailable || time.Since(start) != 200*time.Millisecond {
			t.Fatal("job admission was not bounded")
		}
		time.AfterFunc(50*time.Millisecond, func() { <-s.sem })
		if call(ctx, "jobs") != http.StatusOK || len(s.sem) != maxInFlight-1 || len(s.jobSlots) != 24 {
			t.Fatal("missed free slot or leaked admission capacity")
		}
	})
}
