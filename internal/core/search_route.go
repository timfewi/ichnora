package core

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/timfewi/ichnora/internal/contract"
)

const recallProbeTimeout = 250 * time.Millisecond

func (c *Core) searchLookup(ctx context.Context, db *sql.Tx, s Scope, primary *evaluator, req contract.SearchRequest, budget int, since, until string, compact *contextSearch) (*contract.SearchResult, error) {
	question := strings.TrimSpace(req.Question)
	req.Question = ""
	res, err := c.searchPage(ctx, db, s, primary, req, budget, since, until, compact)
	if err != nil || question == "" || req.Query == "" || req.View != "working" || req.Cursor != "" || !res.Complete {
		return res, err
	}
	probe, ref := planRecall(question, req.Query, res.Items)
	if probe.Query == "" {
		return res, nil
	}
	req.Query, req.View = probe.Query, probe.View
	probeCtx, cancel := context.WithTimeout(ctx, recallProbeTimeout)
	defer cancel()
	ev, err := c.evaluatorAt(probeCtx, db, primary.at)
	var extra *contract.SearchResult
	if err == nil {
		if compact != nil {
			selection := *compact
			selection.taskIndex = false
			selection.goal = searchTerms{}
			compact = &selection
		}
		extra, err = c.searchPage(probeCtx, db, s, ev, req, budget, since, until, compact)
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if probeCtx.Err() == context.DeadlineExceeded || errors.Is(err, errSearchTooBroad) || errors.Is(err, errNoWords) {
		return res, nil
	}
	if err != nil {
		return nil, err
	}
	primaryIDs := make(map[string]bool, len(res.Items))
	for _, item := range res.Items {
		primaryIDs[item.ID] = true
	}
	extra.Items = slices.DeleteFunc(extra.Items, func(item contract.Item) bool { return primaryIDs[item.ID] })
	if len(extra.Items) > 0 {
		res.Followup = &contract.SearchFollowup{Query: req.Query, View: req.View, ReferringClaimID: ref, Items: extra.Items, Complete: extra.Complete}
	}
	return res, nil
}

var pastQuestion = regexp.MustCompile(`(?i)\b(previously|formerly|used to be|before (the |this )?(change|migration|update)|previous (value|setting|version))\b`)
var namedTarget = regexp.MustCompile(`(?i)\b(?:recorded under|defined in|specified in|documented in) ["']?([\pL\pN][\pL\pN _-]{1,79})["']?(?:[.!?;]|$)`)

// Prefer identifiers across the entire goal, even beyond the FTS token limit.
// Keep original spelling for symbol ranking. The full goal remains available
// to ranking and to planRecall when these terms miss.
var objectiveIdentifier = regexp.MustCompile(`[\pL][\pN_]|[\pN_][\pL]|\p{Ll}\p{Lu}`)

func objectiveQuery(goal string) (query string, ranking searchTerms) {
	var identifiers, words []string
	var common string
	seen := make(map[string]bool)
	for _, word := range queryWords(goal) {
		parts, key := wordParts(word), foldText(word)
		if commonWord(word, parts) {
			common = word
			continue
		}
		identifier := len(parts) > 1 || objectiveIdentifier.MatchString(word)
		if identifier {
			key = "#" + key // an earlier plain spelling must not hide it
		}
		if len(parts) == 0 || seen[key] {
			continue
		}
		seen[key] = true
		if identifier {
			identifiers = append(identifiers, word)
		} else {
			words = append(words, word)
		}
	}
	switch {
	case len(identifiers) > 0:
		query = boundedTerms(identifiers)
	case len(words) > 0:
		query = boundedTerms(words)
	case strings.Contains(goal, hiddenClaim):
		query = hiddenClaim // valid, but finds nothing
	default:
		query = common // valid unless empty, but finds nothing
	}
	ranking = parseTerms(query + " " + goal)
	// Any identifier selects a claim. The remaining goal only ranks it, so a
	// common action does not widen the set.
	if len(identifiers) > 0 {
		ranking.need = 1
	}
	return query, ranking
}

func boundedTerms(words []string) string {
	size := 0
	for i, word := range words {
		if i == 8 || size+len(word) > 512 {
			return strings.Join(words[:i], " ")
		}
		size += len(word) + 1
	}
	return strings.Join(words, " ")
}

// planRecall uses only the question, initial query and items actually returned by MCP.
func planRecall(question, initial string, visible []contract.Item) (lookup contract.SearchRequest, referringID string) {
	if pastQuestion.MatchString(question) {
		return contract.SearchRequest{Query: initial, View: "history"}, ""
	}
	if len(visible) == 0 && question != initial {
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
	for _, w := range queryWords(initial) {
		seen[strings.ToLower(w)] = true
	}
	var words []string
	for _, w := range queryWords(question) {
		w = strings.ToLower(w)
		if len(w) < 3 || len(w) > 40 || seen[w] || commonWords[foldText(w)] {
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
