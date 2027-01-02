package integration

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func recallEnvelope(t *testing.T, raw string) map[string]any {
	t.Helper()
	var envelope map[string]any
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&envelope); err != nil {
		t.Fatalf("decode recall response: %v", err)
	}
	return envelope
}

func marshalRecallView(t *testing.T, envelope map[string]any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(envelope)
	if err != nil {
		t.Fatalf("encode recall response: %v", err)
	}
	return data
}

func pairedRecallViews(t *testing.T, raw string, claims []recallClaim, ids map[string]string) (full, short json.RawMessage) {
	t.Helper()
	envelope := recallEnvelope(t, raw)
	full = marshalRecallView(t, envelope)
	byID := make(map[string]recallClaim, len(claims))
	for _, claim := range claims {
		if id := ids[claim.key]; id != "" {
			byID[id] = claim
		}
	}
	result, _ := envelope["result"].(map[string]any)
	items, _ := result["items"].([]any)
	for _, entry := range items {
		item, _ := entry.(map[string]any)
		if truncated, present := item["truncated"]; present && truncated != false {
			continue
		}
		id, _ := item["id"].(string)
		claim, known := byID[id]
		if known && item["preview"] == claim.body && claim.shortPreview != "" {
			item["preview"] = claim.shortPreview
		}
	}
	return full, marshalRecallView(t, envelope)
}

func TestRecallPreviewPreservesSearchResponse(t *testing.T) {
	const raw = `{
		"op":"search", "contract":"test", "ok":true, "result":{
			"scope":{"project_id":"prj_test","worktree":"main"}, "complete":false,
			"items":[
				{"id":"turn_unrelated","group":"source","preview":"Source turn"},
				{"id":"clm_cap","preview":"At most 3 firings per unique event key.",
				 "group":"working","status":"active","applicability":"current",
				 "provenance":{"support":2},"neighbors":["clm_b","clm_a"]}
			], "totals":{"sources":1,"working":3},"omitted":{"budget":2},
			"budget":{"max_bytes":2048,"unit":"UTF-8 bytes"},"next_cursor":"next",
			"future_field":9007199254740993
		}}`
	var claims []recallClaim
	for _, c := range recallCases {
		claims = append(claims, c.claims...)
	}
	full, short := pairedRecallViews(t, raw, claims, map[string]string{"cap": "clm_cap"})
	if !reflect.DeepEqual(recallEnvelope(t, raw), recallEnvelope(t, string(full))) || !bytes.Contains(full, []byte("9007199254740993")) {
		t.Fatalf("full view changed the search response: %s", full)
	}
	const original = `"preview":"At most 3 firings per unique event key."`
	const scoped = `"preview":"Max 3 firings per unique event key."`
	want := bytes.Replace(full, []byte(original), []byte(scoped), 1)
	if bytes.Equal(full, short) || !bytes.Equal(want, short) {
		t.Fatalf("expected only the shorter, per-key preview to differ: %s", short)
	}
}

func TestRecallPreviewDoesNotExpandPartialResults(t *testing.T) {
	claims := []recallClaim{
		{key: "job", body: "For paper selection, see Plover register.", shortPreview: "Select paper via Plover register."},
		{key: "register", body: "Paper designation: H17.", shortPreview: "Paper code: H17."},
	}
	ids := map[string]string{"job": "clm_job", "register": "clm_register"}
	const raw = `{"ok":true,"op":"search","result":{
		"items":[
			{"id":"clm_job","preview":"For paper selection, see Plover register.","truncated":true},
			{"id":"clm_job","preview":"For paper selection, see"},
			{"id":"clm_job","preview":"Paper designation: H17."},
			{"id":"clm_other","preview":"For paper selection, see Plover register."}
		],"followup":{"items":[{"id":"clm_job","preview":"For paper selection, see Plover register."}]}
	}}`
	full, short := pairedRecallViews(t, raw, claims, ids)
	if !bytes.Equal(full, short) {
		t.Fatalf("partial, mismatched, unknown, or nested result changed:\n%s\n%s", full, short)
	}
}

func TestRecallClaimPreviewsAreShorter(t *testing.T) {
	for _, c := range slices.Concat(recallCases, recallHoldouts) {
		for _, claim := range c.claims {
			if claim.shortPreview == "" || len(claim.shortPreview) >= len(claim.body) {
				t.Errorf("%s/%s: expected a shorter authored preview", c.name, claim.key)
			}
		}
	}
}
