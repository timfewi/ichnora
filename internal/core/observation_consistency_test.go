package core

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/policy"
)

// A deterministic writer interleaving between two reads of one request.
// There is no state in which both predicates are true.
func TestMixedFileAndFieldObservations(t *testing.T) {
	root := t.TempDir()
	c := &Core{pol: policy.New([]string{root}, "")}
	const first = `{"port":80}`
	const second = `{"port":90}`
	write := func(path, data string) {
		if err := os.WriteFile(filepath.Join(root, path), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	file := contract.Ref{Kind: "file", Path: "config.json", SHA256: digestBytes([]byte(first))}
	field := contract.Ref{Kind: "json_field", Path: "./config.json", Field: "port", Value: "90"}
	for _, order := range []string{"file first", "field first", "evicted"} {
		t.Run(order, func(t *testing.T) {
			e := &evaluator{c: c, ctx: t.Context()}
			v := verdict{state: ApCurrent}
			switch order {
			case "file first":
				write(file.Path, first)
				e.dep(&v, root, file)
				write(file.Path, second)
				e.dep(&v, root, field)
			case "field first":
				write(file.Path, second)
				e.dep(&v, root, field)
				write(file.Path, first)
				e.dep(&v, root, file)
			case "evicted":
				write(file.Path, first)
				original := field
				original.Value = "80"
				e.dep(&v, root, original)
				for i := range 8 {
					other := original
					other.Path = fmt.Sprintf("other%d.json", i)
					write(other.Path, first)
					e.dep(&v, root, other)
				}
				write(file.Path, second)
				e.dep(&v, root, field)
			}
			if v.state == ApCurrent {
				t.Errorf("matched mutually exclusive states: %+v", v)
			}
		})
	}
}

func TestCaptureRejectsMixedFileVersions(t *testing.T) {
	root := t.TempDir()
	c := &Core{pol: policy.New([]string{root}, "")}
	s := Scope{Root: root}
	path := filepath.Join(root, "input.json")
	var cache sourceCache
	if err := os.WriteFile(path, []byte(`{"ok":false}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.prepareRef(s, "support", contract.Ref{Kind: "file", Path: "input.json"}, &cache); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"ok":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.prepareRef(s, "depends", contract.Ref{Kind: "json_field", Path: "./input.json", Field: "ok", Value: "true"}, &cache); err == nil {
		t.Fatal("capture mixed two versions")
	}
}

// Exercise the equivalence classes induced by the SQLite reference key.
// Each order must retain precisely the distinct conditions or reject both.
func FuzzCaptureReferenceIdentity(f *testing.F) {
	f.Add("one", "two", "a", "b")
	f.Add("same", "same", "same", "same")
	f.Add("one#two", "three", "a", "a")
	f.Fuzz(func(t *testing.T, left, right, fp1, fp2 string) {
		if len(left)+len(right)+len(fp1)+len(fp2) > 300 {
			t.Skip()
		}
		a := contract.Ref{Kind: "tabula", Card: "c" + left, Section: "s" + right, Fingerprint: "v" + fp1, Path: "file.go"}
		b := a
		b.Fingerprint = "v" + fp2
		collision := a
		collision.Card += "#s"
		collision.Section = "x"
		a2 := a
		a2.Section = "s#x"
		other := a
		other.Section += "!"
		for _, pair := range [][2]contract.Ref{{a, b}, {a2, collision}, {a, other}} {
			for i := range 2 {
				in := contract.ClaimInput{Kind: "decision", Title: "Fixture", Depends: []contract.Ref{pair[i], pair[1-i]}}
				got, err := (&Core{}).prepare(Scope{}, in, &sourceCache{})
				sameKey := pair[0].Card+"#"+pair[0].Section == pair[1].Card+"#"+pair[1].Section
				switch {
				case pair[0] == pair[1]:
					if err != nil || len(got.refs) != 1 || got.refs[0].detail != pair[0] {
						t.Fatalf("lost duplicate: %+v %v", got, err)
					}
				case sameKey:
					if err == nil {
						t.Fatal("conflict accepted")
					}
				default:
					if err != nil || len(got.refs) != 2 || got.refs[0].detail != pair[i] || got.refs[1].detail != pair[1-i] {
						t.Fatalf("lost condition: %+v %v", got, err)
					}
				}
			}
		}
	})
}

// Exhaust every transition of the dependency accumulator. The empty
// conjunction starts at current. A failed or unknown predicate cannot be
// undone by any later match, including one in a different worktree.
func TestDependencyConjunction(t *testing.T) {
	states := []string{ApCurrent, ApUnknown, ApStale, ApExpired, ApFuture}
	for i, prior := range states {
		for j, next := range states {
			v := assessed(prior, prior, prior)
			v.mark(next, next, next)
			wantMatch := prior == ApCurrent && next == ApCurrent
			if v.state != states[max(i, j)] || (v.comparison().Outcome == "match") != wantMatch {
				t.Errorf("%s then %s: %+v", prior, next, v)
			}
			reverse := assessed(next, next, next)
			reverse.mark(prior, prior, prior)
			if v.state != reverse.state {
				t.Errorf("order changed state for %s and %s", prior, next)
			}
			for k, last := range states {
				left := v
				left.mark(last, last, last)
				pair := assessed(next, next, next)
				pair.mark(last, last, last)
				right := assessed(prior, prior, prior)
				right.mark(pair.state, pair.code, "")
				if left.state != right.state || left.state != states[max(i, j, k)] {
					t.Errorf("grouping failed for %s, %s, %s", prior, next, last)
				}
			}
		}
	}
}

func TestWorkingRequiresActiveApplicableUncontestedClaim(t *testing.T) {
	for _, state := range []string{ApCurrent, ApUnknown, ApStale, ApExpired, ApFuture, ApDurable, ApUnchecked} {
		for _, status := range []string{"observed", "inferred", "disputed", "superseded", "invalidated", "unsupported"} {
			for _, conflicts := range []int{0, 1, 2} {
				working := classify(status, state, conflicts) == "working"
				eligible := (state == ApCurrent || state == ApDurable) && conflicts == 0 && (status == "observed" || status == "inferred")
				if working != eligible {
					t.Errorf("working=%t for %s %s conflicts=%d", working, status, state, conflicts)
				}
			}
		}
	}
}
