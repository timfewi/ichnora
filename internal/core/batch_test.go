package core

import (
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/timfewi/ichnora/internal/contract"
)

func TestRepeatedReferenceValidation(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := db.Exec(statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE TABLE refs (claim_id, role, kind, ref, detail, root, state, lost_reason)")
	exec("CREATE TABLE events (id, turn_id, flags, invalid)")
	exec("CREATE TABLE turns (id, invalid)")
	digest := strings.Repeat("a", 64)
	detail := `{"kind":"file","path":"parser.go","sha256":"` + digest + `"}`
	root := contract.MeasuredPrefix + "parser.go@" + digest
	exec(`INSERT INTO refs VALUES
		('a','depends','file','parser.go',?,?,'ok',''),
		('b','depends','file','parser.go',?,?,'lost','removed')`, detail, root, detail, root)
	const ids = `["a","b"]`
	var rows []refRow
	err = readRefs(t.Context(), db, ids, func(_ string, row refRow) { rows = append(rows, row) })
	if err != nil || len(rows) != 2 || rows[0].Detail.SHA256 != digest || rows[0].Detail != rows[1].Detail ||
		rows[0].State != "ok" || rows[1].State != "lost" || rows[1].Lost != "removed" {
		t.Fatalf("unexpected rows %+v, error %v", rows, err)
	}
	for _, change := range []string{
		"root = 'measured:invalid'",
		`detail = '{"kind":"file",' || substr(detail, 2)`,
		"kind = 'ast'",
		"ref = 'other.go'",
		"role = 'invalid'",
	} {
		exec("UPDATE refs SET " + change + " WHERE claim_id = 'b'")
		err := readRefs(t.Context(), db, ids, func(string, refRow) {})
		var stored *contract.Error
		if !errors.As(err, &stored) || stored.Code != contract.CodeInvalidStored {
			t.Fatalf("%s: expected invalid stored data, got %v", change, err)
		}
		exec("UPDATE refs SET role='depends', kind='file', ref='parser.go', detail=?, root=? WHERE claim_id='b'", detail, root)
	}
}
