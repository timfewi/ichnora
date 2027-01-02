//go:build (linux && !android) || (darwin && !ios)

package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/timfewi/ichnora/internal/contract"
)

func (c *command) watch(cmd string) int {
	tree := c.flags.Bool("tree", false, "recursive directory")
	progress := c.flags.Bool("progress", false, "metadata only")
	pos, ok := c.parse()
	if !ok || *tree && *progress {
		return 2
	}
	if cmd == "unwatch" {
		if len(pos) != 1 || *tree || *progress {
			return 2
		}
		return c.call(false, "track", contract.TrackRequest{Action: cmd, Name: pos[0]})
	}
	if len(pos) != 2 {
		return 2
	}
	kind := "file"
	if *tree {
		kind = "tree"
	} else if *progress {
		kind = "progress"
	}
	return c.call(false, "track", contract.TrackRequest{Action: cmd, Name: pos[0], Path: pos[1], Kind: kind})
}

func (c *command) jobs(cmd string) int {
	req := contract.JobsRequest{Wait: cmd == "wait"}
	c.flags.StringVar(&req.ID, "id", "", "execution ID")
	c.flags.StringVar(&req.TaskID, "task", "", "task ID")
	c.flags.StringVar(&req.Cursor, "cursor", "", "jobs cursor")
	if !req.Wait {
		c.flags.BoolVar(&req.Running, "running", false, "only running jobs")
	}
	if req.Wait {
		c.flags.BoolVar(&req.Next, "next", false, "require a new run")
		c.flags.IntVar(&req.Timeout, "timeout", 15, "seconds to wait")
	}
	pos, ok := c.parse()
	if !ok || len(pos) > 1 {
		return 2
	}
	if len(pos) == 1 {
		req.Name = pos[0]
	}
	req.MaxBytes = c.maxBytes
	return c.call(false, "jobs", req)
}

func (c *command) run() int {
	i := slices.Index(c.args, "--")
	if i < 1 || i+1 >= len(c.args) {
		fmt.Fprintln(c.stderr, "usage: ichnora run NAME [--task ID [--record [--event KEY] [--expected-revision REV]]] [--on WATCH] -- COMMAND ...")
		return 2
	}
	argv := c.args[i+1:]
	c.args = c.args[:i]
	var on list
	c.flags.Var(&on, "on", "content watch (repeatable, defaults to all)")
	start := contract.TrackRequest{Action: "start"}
	c.flags.StringVar(&start.TaskID, "task", "", "task ID")
	c.flags.BoolVar(&start.Record, "record", false, "keep a recovery marker for the task")
	// An unset shell variable must not drop a requested precondition.
	c.flags.Func("event", "start this recorded event at most once", func(v string) error {
		if start.Event = v; v == "" {
			return errors.New("empty event")
		}
		return nil
	})
	c.flags.Func("expected-revision", "task revision precondition", func(v string) (err error) {
		if start.ExpectedRevision, err = strconv.ParseInt(v, 10, 64); err == nil && start.ExpectedRevision < 1 {
			err = errors.New("revisions start at 1")
		}
		return err
	})
	pos, ok := c.parse()
	if !ok || len(pos) != 1 {
		return 2
	}
	start.Name, start.On = pos[0], on
	if start.Record && start.TaskID == "" || !start.Record && (start.Event != "" || start.ExpectedRevision != 0) {
		fmt.Fprintln(c.stderr, "ichnora: --record requires --task, and --event or --expected-revision require --record")
		return 2
	}
	cl, err := c.client(false)
	if err != nil {
		fmt.Fprintln(c.stderr, err)
		return 2
	}
	return runTracked(context.Background(), cl, start, argv, c.stdin, c.stdout, c.stderr)
}
