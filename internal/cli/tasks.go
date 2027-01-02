//go:build (linux && !android) || (darwin && !ios)

package cli

import (
	"fmt"

	"github.com/timfewi/ichnora/internal/contract"
)

func (c *command) task() int {
	var req contract.TaskRequest
	c.flags.IntVar(&req.Limit, "limit", 0, "task list page size")
	c.flags.StringVar(&req.Cursor, "cursor", "", "task list continuation")
	c.flags.StringVar(&req.RequestID, "request-id", "", "unique retry key")
	var stdinJSON bool
	c.flags.StringVar(&req.Title, "title", "", "task title (create)")
	c.flags.StringVar(&req.ProgressRef, "progress-ref", "", "project-relative progress file (create)")
	c.flags.Int64Var(&req.ExpectedRevision, "expected-revision", 0, "revision precondition")
	c.flags.StringVar(&req.To, "to", "", "target state (transition)")
	c.flags.StringVar(&req.Reason, "reason", "", "transition reason")
	c.flags.BoolVar(&stdinJSON, "checkpoint-stdin", false, "read checkpoint JSON from stdin")
	pos, ok := c.parse()
	if !ok || len(pos) == 0 {
		fmt.Fprintln(c.stderr, "usage: ichnora task list|create|checkpoint TASK|transition TASK")
		return 2
	}
	req.Action = pos[0]
	if req.Action == "list" {
		req.MaxBytes = c.maxBytes
	}
	if len(pos) > 1 {
		req.TaskID = pos[1]
	}
	if stdinJSON {
		var cp contract.Checkpoint
		if err := decodeStdinJSON(c.stdin, &cp); err != nil {
			fmt.Fprintln(c.stdout, string(contract.EncodeError("task", err.(*contract.Error))))
			return 2
		}
		req.Checkpoint = &cp
	}
	return c.call(false, "task", req)
}

func (c *command) resume() int {
	pos, ok := c.parse()
	if !ok || len(pos) != 1 {
		return 2
	}
	return c.call(false, "resume", contract.ResumeRequest{TaskID: pos[0], MaxBytes: c.maxBytes})
}

func (c *command) recover() int {
	var req contract.RecoverRequest
	c.flags.BoolVar(&req.Latest, "latest", false, "propose the only unfinished task of this worktree")
	c.flags.StringVar(&req.TaskID, "task", "", "explicit task ID")
	c.flags.IntVar(&req.Limit, "limit", 0, "candidates per page")
	c.flags.StringVar(&req.Cursor, "cursor", "", "next_cursor of the candidates")
	pos, ok := c.parse()
	if !ok || len(pos) != 0 || req.Latest == (req.TaskID != "") {
		fmt.Fprintln(c.stderr, "usage: ichnora recover --latest [--limit N] [--cursor CURSOR] | --task ID")
		return 2
	}
	req.MaxBytes = c.maxBytes
	return c.call(false, "recover", req)
}

func (c *command) changes() int {
	var req contract.ChangesRequest
	c.flags.IntVar(&req.Limit, "limit", 0, "changes per page")
	c.flags.StringVar(&req.Cursor, "cursor", "", "next_cursor from the previous page")
	c.flags.StringVar(&req.SyncToken, "sync-token", "", "token from the last completed window")
	c.flags.StringVar(&req.Kind, "kind", "", "claim or task")
	c.flags.StringVar(&req.Projection, "projection", "", "compact for IDs and actions")
	pos, ok := c.parse()
	if !ok || len(pos) != 1 {
		return 2
	}
	req.TaskID, req.MaxBytes = pos[0], c.maxBytes
	return c.call(false, "changes", req)
}
