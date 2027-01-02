package integration

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

//go:embed testdata/recall-decision.schema.json
var recallDecisionSchema []byte

var resolvedRecallDecision = resolveEvaluationSchema(recallDecisionSchema)

func resolveEvaluationSchema(data []byte) *jsonschema.Resolved {
	var schema jsonschema.Schema
	if err := json.Unmarshal(data, &schema); err != nil {
		panic(err)
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		panic(err)
	}
	return resolved
}

func decodeEvaluationDecision(raw json.RawMessage, schema *jsonschema.Resolved, into any) error {
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return err
	}
	if err := schema.Validate(value); err != nil {
		return err
	}
	return json.Unmarshal(raw, into)
}

func parseRecallDecision(raw json.RawMessage) (recallAnswer, *recallLookup, error) {
	var decision struct {
		Answer []struct {
			Key string `json:"key"`
			recallFact
		} `json:"answer"`
		Followup *recallLookup `json:"followup"`
	}
	if err := decodeEvaluationDecision(raw, resolvedRecallDecision, &decision); err != nil {
		return nil, nil, err
	}
	if (decision.Answer == nil) == (decision.Followup == nil) {
		return nil, nil, errors.New("expected exactly one answer or follow-up")
	}
	if decision.Followup != nil {
		return nil, decision.Followup, nil
	}
	answer := make(recallAnswer, len(decision.Answer))
	for _, field := range decision.Answer {
		if _, duplicate := answer[field.Key]; duplicate || strings.TrimSpace(field.Key) == "" {
			return nil, nil, fmt.Errorf("invalid or duplicate answer key %q", field.Key)
		}
		answer[field.Key] = field.recallFact
	}
	return answer, nil, nil
}

func TestRecallDecisionSchema(t *testing.T) {
	const fact = `{"key":"mode","status":"conflict","values":["amber","cobalt"],"sources":["ops","qa"]}`
	const answer = `{"answer":[` + fact + `],"followup":null}`
	const followup = `{"answer":null,"followup":{"question":"What was the old mode?","query":"mode","view":"history","id":""}}`
	got, lookup, err := parseRecallDecision(json.RawMessage(answer))
	if err != nil || lookup != nil || got["mode"].Status != "conflict" || len(got["mode"].Sources) != 2 {
		t.Fatalf("answer=%+v follow-up=%+v error=%v", got, lookup, err)
	}
	got, lookup, err = parseRecallDecision(json.RawMessage(followup))
	if err != nil || got != nil || lookup == nil || lookup.View != "history" {
		t.Fatalf("answer=%+v follow-up=%+v error=%v", got, lookup, err)
	}
	for name, raw := range map[string]string{
		"truncated":          answer[:len(answer)-1],
		"extra key":          strings.Replace(answer, `"followup":null`, `"followup":null,"debug":true`, 1),
		"missing key":        strings.Replace(answer, `,"followup":null`, "", 1),
		"wrong key case":     strings.Replace(answer, `"answer"`, `"Answer"`, 1),
		"unknown status":     strings.Replace(answer, `"conflict"`, `"maybe"`, 1),
		"null citations":     strings.Replace(answer, `["ops","qa"]`, `null`, 1),
		"repeated fact":      `{"answer":[` + fact + `,` + fact + `],"followup":null}`,
		"no decision":        `{"answer":null,"followup":null}`,
		"ambiguous decision": strings.Replace(followup, `"answer":null`, `"answer":[`+fact+`]`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, err := parseRecallDecision(json.RawMessage(raw)); err == nil {
				t.Fatal("accepted an invalid decision")
			}
		})
	}
}
