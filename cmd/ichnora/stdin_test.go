package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/timfewi/ichnora/internal/contract"
)

func TestDecodeStdinJSONAcceptsExactLimit(t *testing.T) {
	const prefix, suffix = `{"value":"`, `"}`
	input := prefix + strings.Repeat("x", stdinJSONLimit-len(prefix)-len(suffix)) + suffix
	if len(input) != stdinJSONLimit {
		t.Fatalf("input length = %d, want %d", len(input), stdinJSONLimit)
	}
	var got struct {
		Value string `json:"value"`
	}
	if err := decodeStdinJSON(strings.NewReader(input), &got); err != nil {
		t.Fatalf("decode at limit: %v", err)
	}
	if len(got.Value) != stdinJSONLimit-len(prefix)-len(suffix) {
		t.Fatalf("decoded value length = %d", len(got.Value))
	}
}

func TestRunRejectsOversizedCaptureAndCheckpointJSON(t *testing.T) {
	tests := []struct {
		name string
		args []string
		body string
	}{
		{name: "capture", args: []string{"capture"}, body: `{"claims":[]}`},
		{name: "checkpoint", args: []string{"task", "checkpoint", "task-id", "--checkpoint-stdin"}, body: `{"objective":"checkpoint"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := tt.body + strings.Repeat(" ", stdinJSONLimit-len(tt.body)+1)
			if len(input) != stdinJSONLimit+1 {
				t.Fatalf("input length = %d, want %d", len(input), stdinJSONLimit+1)
			}
			var stdout, stderr bytes.Buffer
			if code := run(tt.args, strings.NewReader(input), &stdout, &stderr); code != 2 {
				t.Fatalf("run exit code = %d, want 2; stdout=%s stderr=%s", code, stdout.String(), stderr.String())
			}
			var response contract.Response
			if err := json.Unmarshal(stdout.Bytes(), &response); err != nil {
				t.Fatalf("decode response: %v; output=%s", err, stdout.String())
			}
			if response.Error == nil || response.Error.Code != contract.CodeInvalid {
				t.Fatalf("response error = %+v, want invalid_request", response.Error)
			}
		})
	}
}
