package integration

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/timfewi/ichnora/internal/cli"
	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/core"
)

func TestOfflineQueryTokens(t *testing.T) {
	t.Setenv("ICHNORA_SOCKET", "/no/service")
	call := func(args ...string) result {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := cli.Run(append([]string{"tokenize"}, args...), strings.NewReader(""), &stdout, &stderr)
		r := result{Code: code, Raw: stdout.String()}
		if err := json.Unmarshal(stdout.Bytes(), &r); err != nil {
			t.Fatalf("tokenize: %v %s", err, stderr.String())
		}
		return r
	}
	query := "What cache_ttl does the résumé use? Résumé clm_0123456789abcdef01234567"
	r := call(query)
	var terms []core.QueryToken
	r.into(t, &terms)
	if !r.OK || r.Code != 0 || len(terms) != 2 || terms[0].Key != "cache_ttl" || !terms[0].Identifier || terms[1].Word != "résumé" || terms[1].Key != "resum" || strings.Contains(r.Raw, "clm_") {
		t.Fatalf("unexpected terms: %s", r.Raw)
	}
	r = call("--objective", query)
	r.into(t, &terms)
	if len(terms) != 1 || terms[0].Word != "cache_ttl" {
		t.Fatalf("objective selection: %s", r.Raw)
	}
	if r = call("why is this"); string(r.Result) != "[]" {
		t.Fatal(r.Raw)
	}
	var words []string
	for i := range 40 {
		words = append(words, fmt.Sprintf("field_%02d", i))
	}
	many := strings.Join(words, " ")
	call(many).into(t, &terms)
	if len(terms) != 32 {
		t.Fatalf("expected 32 terms, got %d", len(terms))
	}
	for _, tc := range []struct {
		args []string
		code contract.Code
	}{
		{[]string{strings.Repeat("ü", 257)}, contract.CodeInvalid},
		{[]string{"--objective", strings.Repeat("a", 2049)}, contract.CodeInvalid},
		{[]string{string([]byte{0xff})}, contract.CodeInvalid},
		{[]string{"--max-bytes", "1024", many}, contract.CodeInsufficientBudget},
		{[]string{"--max-bytes", "1", "word"}, contract.CodeBudgetTooSmall},
	} {
		if r = call(tc.args...); r.Code != 2 || r.errCode() != tc.code {
			t.Fatalf("expected %s, got %s", tc.code, r.Raw)
		}
	}
}
