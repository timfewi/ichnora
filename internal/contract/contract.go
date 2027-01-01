// Package contract defines the versioned request and response types shared by
// the service, CLI and MCP bridge, together with byte-budget encoding.
package contract

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	ReleaseVersion  = "0.35.2"
	Version         = "ichnora/2"
	EventEnvelope   = "ichnora.event/1"
	EnvironmentSpec = "ichnora.environment/1"

	MaxSocketResponse = 2 << 20
	DefaultBudget     = 8192
	MinBudget         = 1024
	MaxBudget         = 262144
	PreviewBytes      = 280
	BudgetUnit        = "UTF-8 bytes"

	// TimeFormat is fixed-width UTC, so stored timestamps sort lexically.
	TimeFormat = "2006-01-02T15:04:05.000000000Z07:00"
)

// Author reduces a client-supplied label to at most 64 printable characters.
func Author(s string) string {
	s = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._/@+-", r) {
			return r
		}
		return '-'
	}, strings.TrimSpace(s))
	return s[:min(len(s), 64)]
}

// Code is a documented protocol error code.
type Code string

const (
	CodeInvalid            Code = "invalid_request"
	CodeBudgetTooSmall     Code = "budget_too_small"
	CodeInsufficientBudget Code = "insufficient_budget"
	CodeForbidden          Code = "forbidden"
	CodeOutOfScope         Code = "out_of_scope"
	CodeNotFound           Code = "not_found"
	CodeConflict           Code = "conflict"
	CodeCursorExpired      Code = "cursor_expired"
	CodePolicyDenied       Code = "policy_denied"
	CodeBusy               Code = "busy"
	CodeStorageFull        Code = "storage_full"
	CodeUnavailable        Code = "service_unavailable"
	CodeInternal           Code = "internal"
	CodeInvalidStored      Code = "invalid_stored_data"
)

// ExitCode maps an error code to the CLI exit status documented in contract.md.
func ExitCode(c Code) int {
	switch c {
	case CodeInvalid, CodeBudgetTooSmall, CodeInsufficientBudget:
		return 2
	case CodeUnavailable:
		return 3
	case CodeForbidden, CodeOutOfScope, CodeNotFound, CodePolicyDenied:
		return 4
	case CodeConflict, CodeCursorExpired:
		return 5
	case CodeBusy, CodeStorageFull:
		return 6
	default:
		return 1
	}
}

// Error is a protocol error. Messages are fixed strings chosen by the core;
// they never contain request payloads or source content.
type Error struct {
	Code            Code   `json:"code"`
	Message         string `json:"message"`
	CurrentRevision int64  `json:"current_revision,omitempty"`
	MinBytes        int    `json:"min_bytes,omitempty"`
}

func (e *Error) Error() string { return string(e.Code) + ": " + e.Message }

// Errf builds a protocol error.
func Errf(code Code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// Role is an authority granted by the socket and optionally narrowed by the caller.
type Role string

const (
	RoleReader  Role = "reader"
	RoleCapture Role = "capture"
	RoleAdmin   Role = "admin"
)

// Response is the envelope of every operation.
type Response struct {
	Contract string `json:"contract"`
	OK       bool   `json:"ok"`
	Op       string `json:"op"`
	Result   any    `json:"result,omitempty"`
	Error    *Error `json:"error,omitempty"`
}

// Trimmable results drop their lowest-priority unit and record the omission.
type Trimmable interface {
	Trim() bool
}

// Budget validates a requested max_bytes, applying the default for zero.
func Budget(n int) (int, error) {
	switch {
	case n == 0:
		return DefaultBudget, nil
	case n < MinBudget:
		return 0, &Error{Code: CodeBudgetTooSmall, Message: "max_bytes is below the minimum representable response", MinBytes: MinBudget}
	case n > MaxBudget:
		return 0, Errf(CodeInvalid, "max_bytes exceeds %d", MaxBudget)
	}
	return n, nil
}

// Marshal encodes v without HTML escaping, so byte counts match what clients print.
func Marshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// Encode serializes a successful response within maxBytes (0 = unbounded),
// trimming whole units from a Trimmable result until it fits.
func Encode(op string, result any, maxBytes int) ([]byte, error) {
	out, err := FitResponse(op, result, maxBytes)
	if problem, ok := err.(*Error); ok {
		return Marshal(Response{Contract: Version, OK: false, Op: op, Error: problem})
	}
	return out, err
}

// FitResponse trims result in place and returns the successful envelope.
// Callers inspecting selection can distinguish an insufficient budget from
// a fitting preview without decoding a second envelope.
func FitResponse(op string, result any, maxBytes int) ([]byte, error) {
	resp := Response{Contract: Version, OK: true, Op: op, Result: result}
	const maxAttempts = 4096
	var lines *ResumeResult
	switch r := result.(type) {
	case *ResumeResult:
		lines = r
	case *RecoverResult:
		lines = r.ResumeResult
	case *HandoffComparison:
		lines = r.ResumeResult
	}
	if lines != nil && maxBytes > 0 && len(lines.Lines) > 0 {
		if err := lines.fitLines(resp, maxBytes); err != nil {
			return nil, err
		}
	}
	for attempt := 0; ; attempt++ {
		out, err := Marshal(resp)
		if err != nil {
			return nil, err
		}
		if maxBytes <= 0 || len(out) <= maxBytes {
			return out, nil
		}
		// If even the first item does not fit, report the size of this
		// one-item response, accounting for the new max_bytes digit count.
		// The caller can retry at the same offset without skipping an item.
		if page, ok := result.(*SearchResult); ok && page.Followup == nil && len(page.Items) == 1 {
			need := retryBytes(len(out), page.Budget.MaxBytes)
			page.MinBytes = need
			if need > MaxBudget {
				page.Recovery = "narrow the query or request a compact projection"
			}
		}
		if page, ok := result.(interface{ retrySize(int) }); ok {
			page.retrySize(len(out))
		}
		t, ok := result.(Trimmable)
		if !ok || attempt >= maxAttempts || !t.Trim() {
			return nil, &Error{Code: CodeInsufficientBudget, Message: "result skeleton exceeds max_bytes", MinBytes: len(out)}
		}
	}
}

func retryBytes(size, budget int) int {
	base := size - len(strconv.Itoa(budget))
	need := size
	for base+len(strconv.Itoa(need)) > need {
		need = base + len(strconv.Itoa(need))
	}
	return need
}

// EncodeError serializes a failure.
func EncodeError(op string, e *Error) []byte {
	out, _ := Marshal(Response{Contract: Version, OK: false, Op: op, Error: e})
	return out
}

// Seconds shortens a stored TimeFormat timestamp to whole seconds for output.
// Storage keeps full precision for ordering; other values pass unchanged.
func Seconds(s string) string {
	if len(s) == len("2006-01-02T15:04:05.000000000Z") && s[19] == '.' && s[len(s)-1] == 'Z' {
		return s[:19] + "Z"
	}
	return s
}

// Truncate cuts s to at most n bytes at a UTF-8 boundary.
func Truncate(s string, n int) (string, bool) {
	if len(s) <= n {
		return s, false
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut], true
}

// UnambiguousObject rejects duplicate fields before encoding/json can
// silently merge or replace them. Token decodes escaped member names.
// UseNumber keeps this pass independent of numeric precision and range.
func UnambiguousObject(data []byte) bool {
	if !utf8.Valid(data) || !json.Valid(data) {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	if first, err := d.Token(); err != nil || first != json.Delim('{') || !uniqueMembers(d, true, false) {
		return false
	}
	_, err := d.Token()
	return err == io.EOF
}

func uniqueMembers(d *json.Decoder, object, literalKeys bool) bool {
	seen := map[string]bool{}
	for d.More() {
		var key string
		if object {
			tok, err := d.Token()
			name, ok := tok.(string)
			if err != nil || !ok {
				return false
			}
			key = name
			if !literalKeys {
				// Struct fields match case-insensitively, including Unicode
				// aliases for ASCII letters in protocol field names.
				key = strings.ToUpper(strings.ToLower(name))
			}
			if seen[key] {
				return false
			}
			seen[key] = true
		}
		value, err := d.Token()
		if err != nil {
			return false
		}
		switch value {
		case json.Delim('{'):
			// Map keys are literal paths or IDs, not Go field names.
			if !uniqueMembers(d, true, key == "FILES" || key == "EXPECTED_REVISIONS" || key == "VERSIONS") {
				return false
			}
		case json.Delim('['):
			if !uniqueMembers(d, false, false) {
				return false
			}
		}
	}
	_, err := d.Token()
	return err == nil
}

// Decode reads one bounded JSON request with unique, known fields.
func Decode(r io.Reader, v any) error {
	var raw bytes.Buffer
	dec := json.NewDecoder(io.TeeReader(r, &raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return Errf(CodeInvalid, "request is not valid JSON for this operation")
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return Errf(CodeInvalid, "trailing data after request")
	}
	if !UnambiguousObject(raw.Bytes()) {
		return Errf(CodeInvalid, "request must be a UTF-8 JSON object with unique fields")
	}
	return nil
}

// fitLines sizes an exact prefix without re-encoding a shrinking tail.
// Count the same encoder's escapes and separators as the final envelope.
// Only the omitted count and the literal true/false vary in the header.
func (r *ResumeResult) fitLines(resp Response, budget int) error {
	// The response can wrap r, so measure its header in place.
	full := *r
	r.Lines, r.Complete, r.Omitted = r.Lines[:0], false, 0
	header, err := Marshal(resp)
	*r = full
	if err != nil {
		return err
	}
	size := len(header) - 1 // remove the single zero of omitted_budget
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	for i, line := range r.Lines {
		buf.Reset()
		if err := enc.Encode(line); err != nil {
			return err
		}
		size += buf.Len() - 1 // discard the trailing newline
		if i > 0 {
			size++
		}
		remaining := len(r.Lines) - i - 1
		total := size + len(strconv.Itoa(r.Omitted+remaining))
		if remaining == 0 && r.Complete {
			total--
		}
		if total > budget {
			r.Omitted += remaining + 1
			r.Lines = r.Lines[:i]
			r.Complete = false
			break
		}
	}
	return nil
}
