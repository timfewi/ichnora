package contract

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// InvalidStoredData deliberately carries no payload or source path.
func InvalidStoredData() *Error {
	return Errf(CodeInvalidStored, "stored data cannot be interpreted safely; verify the database or restore a known good backup")
}

type ProgressRef struct {
	Path   string `json:"path,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
}

// DecodeStoredObject rejects null and scalar values. Older snapshots can
// include retired fields, so only request decoding rejects unknown fields.
func DecodeStoredObject[T any](s string) (T, error) {
	var value T
	if !UnambiguousObject([]byte(s)) || json.Unmarshal([]byte(s), &value) != nil {
		return value, InvalidStoredData()
	}
	return value, nil
}

func StoredProgress(s string) (ProgressRef, error) {
	p, err := DecodeStoredObject[ProgressRef](s)
	if err != nil || (p.Path == "") != (p.SHA256 == "") || p.SHA256 != "" && !isDigest(p.SHA256) {
		return ProgressRef{}, InvalidStoredData()
	}
	return p, nil
}

// Lexical comparisons and the SQL interval filters require fixed-width UTC.
// In particular an offset or a shorter fractional part can sort incorrectly.
func StoredTime(stamp string) error {
	if !strings.HasSuffix(stamp, "Z") || len(stamp) != len("2006-01-02T15:04:05.000000000Z") || stamp[19] != '.' {
		return InvalidStoredData()
	}
	if _, err := time.Parse(TimeFormat, stamp); err != nil {
		return InvalidStoredData()
	}
	return nil
}

func StoredValidity(from, end, due string) error {
	for _, stamp := range []string{from, end, due} {
		if stamp != "" {
			if err := StoredTime(stamp); err != nil {
				return err
			}
		}
	}
	if end != "" && from >= end {
		return InvalidStoredData()
	}
	return nil
}

// encoding/json decodes a null list member as the zero value. A damaged
// constraint or verification must not become an empty instruction.
func StoredCheckpoint(body string) (Checkpoint, error) {
	record, err := DecodeStoredObject[struct {
		Checkpoint
		Set json.RawMessage `json:"working_set"`
	}](body)
	if err != nil {
		return Checkpoint{}, err
	}
	cp := record.Checkpoint
	if record.Set != nil {
		var set WorkingSet
		if Decode(bytes.NewReader(record.Set), &set) != nil || set.Validate(true) != nil {
			return Checkpoint{}, InvalidStoredData()
		}
		cp.WorkingSet = &set
	}
	for _, list := range [][]string{cp.Constraints, cp.Completed, cp.Remaining, cp.Blockers, cp.Decisions} {
		if slices.ContainsFunc(list, func(v string) bool { return strings.TrimSpace(v) == "" }) {
			return Checkpoint{}, InvalidStoredData()
		}
	}
	for _, v := range cp.Verification {
		if strings.TrimSpace(v.Check) == "" || (v.Outcome != "passed" && v.Outcome != "failed" && v.Outcome != "skipped") {
			return Checkpoint{}, InvalidStoredData()
		}
	}
	return cp, nil
}

// MeasuredPrefix marks file roots whose digest was verified at capture.
// Earlier file and AST roots could contain a caller-supplied digest.
const MeasuredPrefix = "measured:"

// DecodeRef accepts empty legacy metadata for ID-based support. In
// particular, no missing dependency may silently turn into a match.
func DecodeRef(role, kind, key, detail, root string) (Ref, error) {
	r, err := DecodeStoredObject[Ref](detail)
	if err != nil {
		return Ref{}, err
	}
	if role == "support" && strings.TrimSpace(detail) == "{}" {
		switch kind {
		case "event", "turn", "claim", "checkpoint", "check", "external":
			r.Kind, r.Ref = kind, key
		}
	}
	if r.Kind != kind || key == "" || role != "support" && role != "depends" {
		return Ref{}, InvalidStoredData()
	}
	if value, measured := strings.CutPrefix(root, MeasuredPrefix); measured {
		path, ok := strings.CutSuffix(value, "@"+r.SHA256)
		if !ok || !isDigest(r.SHA256) || !filepath.IsLocal(path) || path == "." || filepath.Clean(path) != path {
			return Ref{}, InvalidStoredData()
		}
		switch kind {
		case "file", "ast", "json_field", "attempt":
		default:
			return Ref{}, InvalidStoredData()
		}
	}
	valid := false
	switch kind {
	case "file", "ast":
		want := r.Path
		if kind == "ast" && r.Symbol != "" {
			want += "#" + r.Symbol
		}
		valid = r.Path != "" && r.SHA256 != "" && key == want && (role == "support" || isDigest(r.SHA256))
	case "json_field":
		b, _ := json.Marshal([]string{r.Path, r.Field})
		literal := strings.TrimSpace(r.Value)
		valid = r.Path != "" && r.Field != "" && isDigest(r.SHA256) && json.Valid([]byte(literal)) && literal[0] != '[' && literal[0] != '{' && string(b) == key
	case "tabula":
		valid = r.Card != "" && r.Section != "" && r.Fingerprint != "" && key == r.Card+"#"+r.Section
	case "environment":
		valid = role == "depends" && r.Epoch == key
	case "revision":
		valid = role == "depends" && r.Value == key
	case "attempt":
		problem, attempt, _ := strings.Cut(r.Ref, "/")
		valid = role == "support" && r.Ref == key && problem != "" && attempt != "" && r.Path != "" && isDigest(r.SHA256)
	case "event", "turn", "claim", "checkpoint":
		valid = role == "support" && r.Ref == key
	case "check", "external":
		valid = role == "support" && r.Ref+r.Locator == key
	}
	if !valid {
		return Ref{}, InvalidStoredData()
	}
	return r, nil
}

func isDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// StoredList rejects null members, which encoding/json otherwise replaces
// with empty strings. An empty array is a valid, explicit list.
func StoredList(raw string) ([]string, error) {
	var members []*string
	if !utf8.ValidString(raw) || json.Unmarshal([]byte(raw), &members) != nil || members == nil {
		return nil, InvalidStoredData()
	}
	list := make([]string, len(members))
	for i, member := range members {
		if member == nil {
			return nil, InvalidStoredData()
		}
		list[i] = *member
	}
	return list, nil
}

// A legacy turn has a single plain source root. Newer records may retain
// several independent event or native message identities as a JSON list.
const MaxTurnRoots = 200

func TurnRoots(root string) ([]string, error) {
	if len(root) > MaxTurnRoots*128 {
		return nil, InvalidStoredData()
	}
	roots, err := StoredList(root)
	if err != nil || len(roots) == 0 || len(roots) > MaxTurnRoots {
		return nil, InvalidStoredData()
	}
	for _, item := range roots {
		prefix, key, _ := strings.Cut(item, ":")
		if len(item) > 128 || key == "" || prefix != "message" && prefix != "event" {
			return nil, InvalidStoredData()
		}
	}
	return roots, nil
}
