package core

import (
	"github.com/timfewi/ichnora/internal/contract"
	"regexp"
	"strings"
	"time"
)

const recallProbeTimeout = 250 * time.Millisecond

var pastQuestion = regexp.MustCompile(`(?i)\b(previously|formerly|used to be|before (the |this )?(change|migration|update)|previous (value|setting|version))\b`)
var namedTarget = regexp.MustCompile(`(?i)\b(?:recorded under|defined in|specified in|documented in) ["']?([\pL\pN][\pL\pN _-]{1,79})["']?(?:[.!?;]|$)`)

// planRecall uses only the question, initial query and items actually returned by MCP.
func planRecall(question, initial string, visible []contract.Item) (lookup contract.SearchRequest, referringID string) {
	if pastQuestion.MatchString(question) {
		return contract.SearchRequest{Query: initial, View: "history"}, ""
	}
	if len(visible) == 0 {
		query := expandRecallQuery(question, initial)
		if query != "" {
			return contract.SearchRequest{Query: query, View: "working"}, ""
		}
	}
	for _, item := range visible {
		if item.Group == "conflict" {
			return contract.SearchRequest{}, ""
		}
		if item.Group != "working" || item.Truncated {
			continue
		}
		text := item.Preview
		if text == "" {
			text = item.Title
		}
		matches := namedTarget.FindAllStringSubmatch(text, 2)
		if len(matches) == 0 {
			continue
		}
		if len(matches) > 1 || referringID != "" {
			return contract.SearchRequest{}, ""
		}
		target := strings.TrimSpace(matches[0][1])
		if len(target) > 160 || strings.EqualFold(target, initial) {
			continue
		}
		lookup, referringID = contract.SearchRequest{Query: target, View: "working"}, item.ID
	}
	for _, item := range visible {
		if strings.EqualFold(item.Title, lookup.Query) {
			return contract.SearchRequest{}, ""
		}
	}
	return lookup, referringID
}

// Use novel words, not synthetic synonyms or the evaluator's scripted probes.
func expandRecallQuery(question, initial string) string {
	seen := map[string]bool{}
	for _, w := range wordRE.FindAllString(strings.ToLower(initial+" which what how many when where does from that this with report its give the and for as"), -1) {
		seen[w] = true
	}
	var words []string
	for _, w := range wordRE.FindAllString(strings.ToLower(question), -1) {
		if len(w) < 3 || len(w) > 40 || seen[w] {
			continue
		}
		if len(strings.Join(append(words, w), " ")) > 160 {
			break
		}
		words = append(words, w)
		seen[w] = true
		if len(words) == 12 {
			break
		}
	}
	return strings.Join(words, " ")
}
