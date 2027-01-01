package server

import (
	"context"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/timfewi/ichnora/internal/contract"
)

// A header narrows the roles of a socket and never adds one.
func TestRoleHeaderOnlyNarrows(t *testing.T) {
	both := map[contract.Role]bool{contract.RoleReader: true, contract.RoleCapture: true}
	reader := map[contract.Role]bool{contract.RoleReader: true, contract.RoleCapture: false}
	for _, c := range []struct {
		granted      map[contract.Role]bool
		header, want string
	}{
		{both, "", "capture reader"},
		{both, "reader", "reader"},
		{both, " capture , reader,reader", "capture reader"},
		{both, "admin", ""},
		{both, "reader,admin,unknown", "reader"},
		{both, ",", ""},
		{both, "Reader", ""},
		{reader, "", "reader"},
		{reader, "reader,capture,admin", "reader"},
	} {
		ctx := context.WithValue(t.Context(), peerKey{}, peer{uid: os.Getuid(), cwd: func() string { return "/" }})
		r, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://ichnora/v2/status", nil)
		if err != nil {
			t.Fatal(err)
		}
		if c.header != "" {
			r.Header.Set(RoleHeader, c.header)
		}
		caller, ok := callerFor(r, c.granted)
		var got []string
		for _, role := range slices.Sorted(maps.Keys(caller.Roles)) {
			got = append(got, string(role))
		}
		if !ok || strings.Join(got, " ") != c.want {
			t.Errorf("header %q on %v: roles %v, want %q", c.header, c.granted, got, c.want)
		}
	}
}
