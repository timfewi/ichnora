package contract

import (
	"encoding/json"
	"strings"
	"testing"
)

// Trimming always terminates and the encoded response fits or is reported.
func TestEncodeTerminatesAndFits(t *testing.T) {
	res := &ResumeResult{NextAction: strings.Repeat("ß", 500), Authority: strings.Repeat("a", 900),
		Task: Task{Title: strings.Repeat("T", 200)}, Lines: make([]Line, 40)}
	out, err := Encode("resume", res, MinBudget)
	if err != nil || len(out) > MinBudget || !json.Valid(out) {
		t.Fatalf("encode: %d bytes, %v", len(out), err)
	}
	var env Response
	json.Unmarshal(out, &env)
	if !env.OK || res.Complete {
		t.Fatalf("expected a trimmed, incomplete success: %s", out)
	}
	if !strings.HasSuffix(res.NextAction, "…") || len(res.NextAction) != 99 {
		t.Fatalf("next action shortened to %d bytes", len(res.NextAction))
	}
}

func TestBudgetBounds(t *testing.T) {
	if n, err := Budget(0); err != nil || n != DefaultBudget {
		t.Fatal("default budget")
	}
	if _, err := Budget(MinBudget - 1); err == nil || err.(*Error).MinBytes != MinBudget {
		t.Fatal("below minimum must report the minimum")
	}
	if _, err := Budget(MaxBudget + 1); err == nil {
		t.Fatal("above maximum must be invalid")
	}
}

func TestDecodeRejectsTrailingData(t *testing.T) {
	type request struct {
		Value string `json:"value"`
	}
	tests := []struct {
		name    string
		input   string
		wantErr bool
	}{
		{name: "whitespace", input: "{\"value\":\"ok\"} \n\t"},
		{name: "second value", input: `{"value":"ok"} {}`, wantErr: true},
		{name: "trailing garbage", input: `{"value":"ok"} trailing`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got request
			err := Decode(strings.NewReader(tt.input), &got)
			if (err != nil) != tt.wantErr {
				t.Fatalf("Decode error = %v, wantErr %t", err, tt.wantErr)
			}
		})
	}
}

func TestEncodeTrimsLargeResumeResult(t *testing.T) {
	res := &ResumeResult{Lines: make([]Line, 5000)}
	for i := range res.Lines {
		res.Lines[i] = Line{Section: "section", Text: "value"}
	}

	out, err := Encode("resume", res, MinBudget)
	if err != nil || len(out) > MinBudget || !json.Valid(out) {
		t.Fatalf("encode: %d bytes, %v", len(out), err)
	}
	if res.Omitted <= 4096 || res.Complete {
		t.Fatalf("expected more than 4096 trimmed lines and an incomplete result: omitted=%d complete=%t", res.Omitted, res.Complete)
	}
}

func TestSecondsShortensStoredTimes(t *testing.T) {
	for in, want := range map[string]string{
		"2026-12-05T22:36:20.527415550Z": "2026-12-05T22:36:20Z",
		"2026-12-05T22:36:20Z":           "2026-12-05T22:36:20Z",
		"":                               "",
	} {
		if got := Seconds(in); got != want {
			t.Errorf("Seconds(%q) = %q, want %q", in, got, want)
		}
	}
}
