package contract

import (
	"strings"
	"testing"
)

func TestStoredWorkingSet(t *testing.T) {
	digest := strings.Repeat("a", 64)
	ref := `{"id":"a","fidelity":"exact","path":"in","start":1,"end":2,"sha256":"` + digest + `"}`
	valid := `{"working_set":{"step":"fix","required":[` + ref + `]}}`
	if cp, err := StoredCheckpoint(valid); err != nil || cp.WorkingSet == nil || cp.WorkingSet.Required[0].SHA256 != digest {
		t.Fatal("lost measured checkpoint")
	}
	if _, err := StoredCheckpoint(`{"retired":"old","next_action":"continue"}`); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		`{"working_set":null}`, `{"working_set":{"clear":true}}`, `{"working_set":{"step":"fix","required":[null]}}`,
		strings.Replace(valid, ref, ref+","+ref, 1), strings.Replace(valid, digest, "", 1), strings.Replace(valid, `"in"`, `"../out"`, 1),
		strings.Replace(valid, `"start":1`, `"start":0`, 1), strings.Replace(valid, `"id":`, `"body":"file","id":`, 1),
		strings.Replace(valid, `"step":`, `"st\u0065p":"other","step":`, 1),
	} {
		if _, err := StoredCheckpoint(bad); err == nil {
			t.Errorf("accepted damaged working_set: %s", bad)
		}
	}
}
