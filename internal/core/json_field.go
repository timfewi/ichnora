package core

import (
	"bytes"
	"encoding/json"
	"io"
	"path/filepath"
	"unicode/utf8"

	"github.com/timfewi/ichnora/internal/contract"
)

type documentKey struct{ root, path string }
type fieldValue struct {
	literal   string
	duplicate bool
}
type fileCheck struct {
	digest, resolved string
	err              error
}
type jsonDocument struct {
	fields map[string]fieldValue
	fileCheck
}

// Keep the first digest per source for the request, even after evicting
// a parsed document. Only eight documents (at most 1 MiB each) stay parsed.
type sourceCache struct {
	files   map[documentKey]fileCheck
	entries map[documentKey]jsonDocument
	keys    [8]documentKey
	next    int
}

// A file and its JSON predicates must describe the same bytes. Track both
// the declared path and the target of the policy-checked descriptor.
func (cache *sourceCache) record(key documentKey, f fileCheck) fileCheck {
	if cache.files == nil {
		cache.files = make(map[documentKey]fileCheck)
	}
	if f.err == nil {
		target := documentKey{key.root, f.resolved}
		for _, k := range []documentKey{key, target} {
			if prior, ok := cache.files[k]; ok && (prior.err != nil || prior.digest != f.digest || prior.resolved != f.resolved) {
				return fileCheck{err: contract.Errf(contract.CodeInvalid, "source changed during evaluation")}
			}
		}
		cache.files[target] = f
	}
	cache.files[key] = f
	return f
}

func (cache *sourceCache) file(c *Core, root, path string) fileCheck {
	key := documentKey{root, filepath.Clean(path)}
	if f, ok := cache.files[key]; ok {
		return f
	}
	file, err := c.pol.OpenSource(root, path)
	if err != nil {
		return cache.record(key, fileCheck{err: err})
	}
	resolved, err := filepath.Rel(root, file.Name())
	if err != nil {
		file.Close()
		return cache.record(key, fileCheck{err: contract.Errf(contract.CodeInvalid, "invalid file path")})
	}
	digest, err := digestFile(file)
	if err != nil {
		return cache.record(key, fileCheck{err: contract.Errf(contract.CodeInvalid, "file cannot be digested")})
	}
	return cache.record(key, fileCheck{digest: digest, resolved: resolved})
}

func (cache *sourceCache) document(c *Core, root, path string) jsonDocument {
	key := documentKey{root, filepath.Clean(path)}
	if doc, ok := cache.entries[key]; ok {
		return doc
	}
	doc := c.readDocument(root, path)
	if doc.digest != "" {
		if f := cache.record(key, doc.fileCheck); f.err != nil {
			doc = jsonDocument{fileCheck: f}
		}
	}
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
		return jsonDocument{fileCheck: fileCheck{err: err}}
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
	resolved, err := filepath.Rel(root, file.Name())
	if err != nil {
		return jsonDocument{}
	}
	return jsonDocument{fields: fields, fileCheck: fileCheck{digest: digestBytes(data), resolved: resolved}}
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

func (c *Core) prepareField(root, role string, r contract.Ref, cache *sourceCache) (preparedRef, error) {
	if r.Field == "" || len(r.Field) > 200 {
		return preparedRef{}, contract.Errf(contract.CodeInvalid, "json_field needs a key of 1 to 200 bytes")
	}
	value, ok := jsonScalar([]byte(r.Value))
	if !ok {
		return preparedRef{}, contract.Errf(contract.CodeInvalid, "json_field value must be a JSON scalar literal")
	}
	doc := cache.document(c, root, r.Path)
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
	return preparedRef{role: role, kind: r.Kind, detail: r, ref: mustJSON([]string{r.Path, r.Field}), root: measuredRoot(doc.resolved, doc.digest), state: "ok"}, nil
}

type fieldQuery struct{ root, path, field, value string }
type fieldResult struct{ state, code, reason string }

func (e *evaluator) fieldDependency(v *verdict, root string, r contract.Ref) {
	key := fieldQuery{root, filepath.Clean(r.Path), r.Field, r.Value}
	result, ok := e.fieldResults[key]
	if !ok {
		doc := e.files.document(e.c, root, r.Path)
		result.state, result.code, result.reason = doc.check(r.Field, r.Value)
		// Evidence renders each direct comparison again after evaluating
		// all premises. Keep its original outcome across document eviction.
		if e.fieldResults != nil && len(e.fieldResults) < maxSearchCandidates {
			e.fieldResults[key] = result
		}
	}
	v.mark(result.state, result.code, result.reason+": "+r.Path+" / "+r.Field)
}
