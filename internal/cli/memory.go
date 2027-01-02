//go:build (linux && !android) || (darwin && !ios)

package cli

import (
	"flag"
	"fmt"
	"strings"

	"github.com/timfewi/ichnora/internal/contract"
)

func (c *command) context() int {
	var req contract.ContextRequest
	c.flags.StringVar(&req.Objective, "objective", "", "preview goal instead of query and question")
	var files list
	c.flags.StringVar(&req.Mode, "mode", "", "working_set or shortlist (default preview)")
	inputs := c.flags.Bool("inputs-stdin", false, "read working_set observations and proposal as JSON")
	c.flags.BoolVar(&req.Brief, "brief", false, "prefer titles for working claims in a preview")
	c.flags.BoolVar(&req.Explain, "explain", false, "show preview selection and omissions without content")
	c.flags.StringVar(&req.TaskID, "task", "", "explicit task ID to preview without resuming")
	c.flags.StringVar(&req.Question, "question", "", "optional fuller question for one local lookup")
	c.flags.Var(&files, "file", "project-relative path to prioritize (repeatable)")
	pos, ok := c.parse()
	if !ok {
		return 2
	}
	req.Query, req.Files, req.MaxBytes = strings.Join(pos, " "), files, c.maxBytes
	if *inputs {
		if err := decodeStdinJSON(c.stdin, &req.PacketInputs); err != nil {
			fmt.Fprintln(c.stdout, string(contract.EncodeError("context", err.(*contract.Error))))
			return 2
		}
	}
	return c.call(false, "context", req)
}

func (c *command) search() int {
	var req contract.SearchRequest
	var kinds, files list
	c.flags.StringVar(&req.FileFilter, "file-filter", "", "exact local reference path")
	c.flags.StringVar(&req.Projection, "projection", "", "compact for IDs and verdicts")
	c.flags.StringVar(&req.View, "view", "", "working|history|all|review")
	c.flags.StringVar(&req.Question, "question", "", "optional question for one targeted local lookup")
	c.flags.StringVar(&req.DerivedFrom, "derived-from", "", "direct derivatives of a visible claim")
	c.flags.StringVar(&req.TaskID, "task", "", "task filter")
	c.flags.StringVar(&req.SessionID, "session", "", "session filter")
	c.flags.Var(&kinds, "kind", "kind filter (repeatable)")
	c.flags.Var(&files, "file", "file relevance (repeatable)")
	c.flags.StringVar(&req.Since, "since", "", "RFC 3339 lower bound")
	c.flags.StringVar(&req.Until, "until", "", "RFC 3339 upper bound")
	c.flags.IntVar(&req.Limit, "limit", 0, "results per page")
	c.flags.StringVar(&req.Cursor, "cursor", "", "next_cursor from a previous page")
	pos, ok := c.parse()
	if !ok {
		return 2
	}
	req.Query, req.Kinds, req.Files, req.MaxBytes = strings.Join(pos, " "), kinds, files, c.maxBytes
	return c.call(false, "search", req)
}

func (c *command) read() int {
	var req contract.ReadRequest
	c.flags.BoolVar(&req.Chunked, "chunked", false, "read one record as successive UTF-8 fragments")
	c.flags.StringVar(&req.Cursor, "cursor", "", "next_cursor from a chunked read")
	pos, ok := c.parse()
	if !ok {
		return 2
	}
	req.IDs, req.MaxBytes = pos, c.maxBytes
	return c.call(false, "read", req)
}

func (c *command) timeline() int {
	var req contract.TimelineRequest
	c.flags.StringVar(&req.KnownAt, "known-at", "", "recording cutoff (RFC 3339)")
	c.flags.StringVar(&req.ValidAt, "valid-at", "", "effective time (RFC 3339)")
	c.flags.IntVar(&req.Limit, "limit", 0, "history entries per page")
	c.flags.StringVar(&req.Cursor, "cursor", "", "next_cursor from the previous page")
	pos, ok := c.parse()
	if !ok || len(pos) != 1 {
		return 2
	}
	req.ID, req.MaxBytes = pos[0], c.maxBytes
	return c.call(false, "timeline", req)
}

func (c *command) evidence() int {
	var lines int
	c.flags.IntVar(&lines, "lines", 0, "excerpt lines")
	pos, ok := c.parse()
	if !ok || len(pos) != 1 {
		return 2
	}
	return c.call(false, "evidence", contract.EvidenceRequest{ID: pos[0], ExcerptLines: lines, MaxBytes: c.maxBytes})
}

func (c *command) capture() int {
	if _, ok := c.parse(); !ok {
		return 2
	}
	var req contract.CaptureRequest
	if err := decodeStdinJSON(c.stdin, &req); err != nil {
		fmt.Fprintln(c.stdout, string(contract.EncodeError("capture", err.(*contract.Error))))
		return 2
	}
	return c.call(false, "capture", req)
}

func (c *command) update() int {
	var req contract.UpdateRequest
	var revision int64
	c.flags.Int64Var(&revision, "expected-revision", 0, "claim revision precondition")
	c.flags.StringVar(&req.RequestID, "request-id", "", "unique retry key")
	c.flags.StringVar(&req.Status, "status", "", "disputed|invalidated")
	c.flags.StringVar(&req.Reason, "reason", "", "reason")
	pos, ok := c.parse()
	if !ok || len(pos) != 1 {
		return 2
	}
	req.ID = pos[0]
	c.flags.Visit(func(f *flag.Flag) {
		if f.Name == "expected-revision" {
			req.ExpectedRevision = &revision
		}
	})
	return c.call(false, "update", req)
}
