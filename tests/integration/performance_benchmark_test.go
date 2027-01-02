package integration

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/timfewi/ichnora/internal/contract"
)

func syntheticBenchmarkEnv(b *testing.B, withTask bool) (*testEnv, string) {
	b.Helper()
	e := newEnv(b, nil)
	e.enroll(e.alpha)
	writeFile(b, filepath.Join(e.alpha, "parser.go"), "package parser\n\nfunc Parse(input string) string { return input }\n")
	depends := []contract.Ref{{Kind: "file", Path: "parser.go"}}
	var taskID string
	if withTask {
		checkpoint, err := json.Marshal(contract.Checkpoint{Objective: "benchmark resume", Remaining: []string{"verify synthetic decisions"}})
		if err != nil {
			b.Fatal(err)
		}
		r := e.must(e.alpha, string(checkpoint), "task", "create", "--title", "Synthetic benchmark task", "--checkpoint-stdin")
		var task contract.TaskResult
		r.into(b, &task)
		taskID = task.Task.ID
	}
	claims := make([]contract.ClaimInput, 200)
	for i := range claims {
		claims[i] = contract.ClaimInput{Kind: "decision", Title: "Parser cache decision " + itoaT(int64(i)),
			Body: "Synthetic benchmark evidence: parser cache decisions are scoped to this fixture.", TaskID: taskID, Depends: depends}
	}
	for start := 0; start < len(claims); start += 20 {
		end := start + 20
		if end > len(claims) {
			end = len(claims)
		}
		e.captureIDs(e.alpha, claims[start:end]...)
	}
	return e, taskID
}

// BenchmarkSyntheticSearch measures a full in-process CLI search over the
// Unix-socket service using only synthetic claim records.
func BenchmarkSyntheticSearch(b *testing.B) {
	e, _ := syntheticBenchmarkEnv(b, false)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r := e.cli(e.alpha, "", "search", "parser cache", "--max-bytes", "8192")
		if r.Code != 0 || !r.OK {
			b.Fatalf("synthetic search failed: %s", r.Raw)
		}
	}
}

// BenchmarkSyntheticResume measures task reconstruction and byte-budget
// trimming over 200 synthetic claims.
func BenchmarkSyntheticResume(b *testing.B) {
	e, taskID := syntheticBenchmarkEnv(b, true)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r := e.cli(e.alpha, "", "resume", taskID, "--max-bytes", "8192")
		if r.Code != 0 || !r.OK {
			b.Fatalf("synthetic resume failed: %s", r.Raw)
		}
	}
}
