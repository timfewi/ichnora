package core

import (
	"bytes"
	"encoding/json"
	"io"
	"unicode/utf8"

	"github.com/timfewi/ichnora/internal/contract"
)

type documentKey struct{ root, path string }
type fieldValue struct {
	literal   string
	duplicate bool
}
type jsonDocument struct {
	fields map[string]fieldValue
	digest string
	err    error
}

// Keep only the most recent documents, each from at most 1 MiB of input.
type documentCache struct {
	entries map[documentKey]jsonDocument
	keys    [8]documentKey
	next    int
}

func (cache *documentCache) document(c *Core, root, path string) jsonDocument {
	key := documentKey{root, path}
	if doc, ok := cache.entries[key]; ok {
		return doc
	}
	doc := c.readDocument(root, path)
	if cache.entries == nil {
		cache.entries = make(map[documentKey]jsonDocument)
	}
	delete(cache.entries, cache.keys[cache.next])
	cache.entries[key] = doc
	cache.keys[cache.next] = key
	cache.next = (cache.next + 1) % len(cache.keys)
	return doc
}

func jsonScalar(raw []byte) (string, bool) {
	raw = bytes.TrimSpace(raw)
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return "", false
	}
	return decodedScalar(raw)
}

func decodedScalar(raw []byte) (string, bool) {
	if raw[0] == '[' || raw[0] == '{' {
		return "", false
	}
	if raw[0] == '"' {
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return "", false
		}
		return mustJSON(value), true
	}
	return string(raw), true
}

func (c *Core) readDocument(root, path string) jsonDocument {
	if root == "" {
		return jsonDocument{}
	}
	file, err := c.pol.OpenSource(root, path)
	if err != nil {
		return jsonDocument{err: err}
	}
	defer file.Close()
	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || len(data) > limit || !utf8.Valid(data) {
		return jsonDocument{}
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return jsonDocument{}
	}
	fields := make(map[string]fieldValue)
	var raw json.RawMessage
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok || decoder.Decode(&raw) != nil {
			return jsonDocument{}
		}
		if key == "" || len(key) > 200 {
			continue
		}
		if _, seen := fields[key]; seen {
			fields[key] = fieldValue{duplicate: true}
			continue
		}
		literal, _ := decodedScalar(raw)
		fields[key] = fieldValue{literal: literal}
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		return jsonDocument{}
	}
	if _, err := decoder.Token(); err != io.EOF {
		return jsonDocument{}
	}
	return jsonDocument{fields: fields, digest: digestBytes(data)}
}

func (doc jsonDocument) check(key, want string) (string, string, string) {
	field, ok := doc.fields[key]
	switch {
	case doc.fields == nil:
		return ApUnknown, "field_unavailable", "JSON field cannot be read"
	case !ok:
		return ApStale, "field_missing", "JSON field missing"
	case field.duplicate:
		return ApUnknown, "field_ambiguous", "JSON field occurs more than once"
	case field.literal == "":
		return ApStale, "field_type_changed", "JSON field is not scalar"
	case field.literal != want:
		return ApStale, "field_changed", "JSON field changed"
	default:
		return ApCurrent, "field_matched", "JSON field matched"
	}
}

func (c *Core) prepareField(root, role string, r contract.Ref, fields *documentCache) (preparedRef, error) {
	if r.Field == "" || len(r.Field) > 200 {
		return preparedRef{}, contract.Errf(contract.CodeInvalid, "json_field needs a key of 1 to 200 bytes")
	}
	value, ok := jsonScalar([]byte(r.Value))
	if !ok {
		return preparedRef{}, contract.Errf(contract.CodeInvalid, "json_field value must be a JSON scalar literal")
	}
	doc := fields.document(c, root, r.Path)
	if doc.err != nil {
		return preparedRef{}, doc.err
	}
	if state, _, _ := doc.check(r.Field, value); state != ApCurrent {
		return preparedRef{}, contract.Errf(contract.CodeInvalid, "JSON field does not match the declared value")
	}
	if r.SHA256 != "" && r.SHA256 != doc.digest {
		return preparedRef{}, contract.Errf(contract.CodeInvalid, "JSON file digest differs from the observed file")
	}
	r.SHA256, r.Value = doc.digest, value
	return preparedRef{role: role, kind: r.Kind, detail: r, ref: mustJSON([]string{r.Path, r.Field}), root: "file:" + r.Path + "@" + doc.digest, state: "ok"}, nil
}

func (e *evaluator) fieldDependency(v *verdict, root string, r contract.Ref) {
	doc := e.fields.document(e.c, root, r.Path)
	state, code, reason := doc.check(r.Field, r.Value)
	v.mark(state, code, reason+": "+r.Path+" / "+r.Field)
}
