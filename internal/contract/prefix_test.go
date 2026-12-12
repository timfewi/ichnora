package contract

import (
	"bytes"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestResumePrefixMatchesWholeUnitTrimming(t *testing.T) {
	for _, n := range []int{1, 9, 10, 11, 101, 504} {
		original := ResumeResult{Task: Task{Title: strings.Repeat("ü", 98)}, NextAction: strings.Repeat("ü", 310), Authority: "review", Complete: true, Totals: map[string]int{"constraint": n}}
		for i := range n {
			original.Lines = append(original.Lines, Line{Section: "constraint", Text: strings.Repeat("ä\n<>&\"\u2028", 1+i%6)})
		}
		for _, budget := range []int{1024, 1025, 1337, 2048, 8192, 262144} {
			fast, slow := original, original
			got, err := Encode("resume", &fast, budget)
			if err != nil {
				t.Fatal(err)
			}
			for {
				want, err := Marshal(Response{Contract: Version, OK: true, Op: "resume", Result: &slow})
				if err != nil {
					t.Fatal(err)
				}
				if len(want) <= budget {
					if !bytes.Equal(got, want) || !utf8.Valid(got) {
						t.Fatalf("n=%d budget=%d got %d lines want %d", n, budget, len(fast.Lines), len(slow.Lines))
					}
					break
				}
				if !slow.Trim() {
					t.Fatal("unrepresentable fixture")
				}
			}
		}
	}
}

func BenchmarkResumePrefix(b *testing.B) {
	for _, n := range []int{200, 504, 5000, 10000} {
		r := ResumeResult{Lines: make([]Line, n), Complete: true}
		for i := range r.Lines {
			r.Lines[i] = Line{Section: "constraint", Text: strings.Repeat("前提", 24)}
		}
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				copy := r
				data, err := Encode("resume", &copy, 8192)
				if err != nil || len(data) > 8192 {
					b.Fatal("bad encoding")
				}
			}
		})
	}
}
func TestPageRetryBoundaries(t *testing.T) {
	oversized := SearchResult{Items: []Item{{ID: "large", Title: strings.Repeat("x", MaxBudget)}}, Complete: true, Budget: BudgetInfo{MaxBytes: MaxBudget}}
	data, err := Encode("search", &oversized, MaxBudget)
	if err != nil || len(data) > MaxBudget || oversized.Complete || oversized.MinBytes <= MaxBudget || oversized.Recovery == "" || oversized.NextCursor != "" || oversized.Omitted.Budget != 1 {
		t.Fatal("no recovery for an unrepresentable result")
	}
	full := TimelineResult{Page: Page{Total: 1, Complete: true, Budget: BudgetInfo{MaxBytes: 1024}}, Entries: []TimelineEntry{{Action: "created", ID: "one"}}, Assertions: []Assertion{{Title: strings.Repeat("ü", 400)}}}
	r := full
	raw, err := Encode("timeline", &r, 1024)
	if err != nil || len(raw) > 1024 || r.Complete || r.AssertionsOmitted != 1 || r.MinBytes <= 1024 || r.NextCursor != "" {
		t.Fatalf("invalid assertion recovery: %s", raw)
	}
	full.Budget.MaxBytes = r.MinBytes
	got, err := Encode("timeline", &full, r.MinBytes)
	if err != nil || len(got) != r.MinBytes || !full.Complete || full.AssertionsOmitted != 0 {
		t.Fatalf("inexact retry size: %d != %d", len(got), r.MinBytes)
	}
}
