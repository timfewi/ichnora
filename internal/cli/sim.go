//go:build (linux && !android) || (darwin && !ios)

package cli

import (
	"fmt"

	"github.com/timfewi/ichnora/internal/contract"
)

func (c *command) sim() int {
	var req contract.SimRequest
	c.flags.Var((*list)(&req.LearnFrom), "learn-from", "also remember the result while this input and the evidence match (repeatable)")
	c.flags.StringVar(&req.Cause, "cause", "", "suspected root cause")
	c.flags.StringVar(&req.Change, "change", "", "proposed intervention")
	c.flags.StringVar(&req.Prediction, "prediction", "", "expected outcome")
	c.flags.StringVar(&req.Context, "context", "", "evaluation context")
	c.flags.StringVar(&req.Outcome, "outcome", "", "observed outcome")
	c.flags.StringVar(&req.Evidence, "evidence", "", "project-relative evaluation artifact")
	c.flags.IntVar(&req.Offset, "offset", 0, "history offset")
	c.flags.IntVar(&req.Limit, "limit", 0, "history page size")
	pos, ok := c.parse()
	if !ok || len(pos) < 2 || len(pos) > 4 || (len(pos) == 4) != (pos[0] == "compare") {
		fmt.Fprintln(c.stderr, "usage: ichnora sim propose|observe PROBLEM ATTEMPT [flags], ichnora sim history PROBLEM or ichnora sim compare PROBLEM LEFT RIGHT")
		return 2
	}
	req.Action, req.Problem, req.MaxBytes = pos[0], pos[1], c.maxBytes
	switch len(pos) {
	case 3:
		req.Attempt = pos[2]
	case 4:
		req.Left, req.Right = pos[2], pos[3]
	}
	return c.call(false, "sim", req)
}
