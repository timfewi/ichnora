package cli

import (
	"bytes"
	"testing"
)

func TestReportLimitAndProjectCheck(t *testing.T) {
	var report reportBuffer
	payload := bytes.Repeat([]byte("x"), 2*reportLimit)
	if n, err := report.Write(payload); err != nil || n != len(payload) || report.buf.Len() != reportLimit+1 || report.report("fast").Status != "unavailable" {
		t.Fatal("report limit", n, err)
	}
	for _, args := range [][]string{{"checkflow", "--plan", "fast", "--json"}, {"checkflow", "watch", "--json"}, {"other", "fast", "--json"}} {
		if profile, structured := projectCheck(args); profile != "" || structured {
			t.Fatal("unexpected Checkflow recognition", args)
		}
	}
}
