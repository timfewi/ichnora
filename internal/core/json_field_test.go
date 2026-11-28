package core

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/policy"
)

func TestFieldChecksUseOneSnapshotPerWorktreeAndRequest(t *testing.T) {
	c := &Core{pol: policy.New(nil, nil, "")}
	a, b := t.TempDir(), t.TempDir()
	write := func(root, contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, "settings.json"), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(a, `{"first":1,"second":2}`)
	write(b, `{"first":1,"second":3}`)
	ev := evaluator{c: c}
	check := func(root, key, value, want string) {
		t.Helper()
		v := verdict{state: ApCurrent}
		ev.fieldDependency(&v, root, contract.Ref{Path: "settings.json", Field: key, Value: value})
		if v.state != want {
			t.Fatalf("%s: %+v, want %s", key, v, want)
		}
	}
	check(a, "first", "1", ApCurrent)
	write(a, `{"first":0,"second":0}`)
	check(a, "second", "2", ApCurrent)
	check(b, "second", "2", ApStale)
	ev = evaluator{c: c}
	check(a, "second", "2", ApStale)
}
