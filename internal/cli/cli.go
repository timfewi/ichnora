//go:build (linux && !android) || (darwin && !ios)

// Package cli parses Ichnora commands and dispatches local actions or service requests.
package cli

import (
	"flag"
	"fmt"
	"io"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/mcpbridge"
	"github.com/timfewi/ichnora/internal/service"
)

// Run handles one invocation and returns its process exit code.
func Run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	cmd := args[0]
	c := command{
		flags:  flag.NewFlagSet(cmd, flag.ContinueOnError),
		args:   args[1:],
		stdin:  stdin,
		stdout: stdout,
		stderr: stderr,
	}
	c.flags.SetOutput(stderr)
	c.registerFlags()
	switch cmd {
	case "version":
		fmt.Fprintln(stdout, contract.ReleaseVersion, contract.Version)
		return 0
	case "--instructions":
		fmt.Fprintln(stdout, mcpbridge.Instructions)
		return 0
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return 0
	case "serve":
		if pos, ok := c.parse(); !ok || len(pos) != 0 {
			fmt.Fprintln(stderr, "usage: ichnora serve [--config PATH]")
			return 2
		}
		return service.Serve(c.config, stderr)
	case "restore":
		pos, ok := c.parse()
		if !ok || len(pos) != 1 {
			fmt.Fprintln(stderr, "usage: ichnora restore --config PATH BACKUP")
			return 2
		}
		return service.Restore(c.config, pos[0], stdout, stderr)
	case "context":
		return c.context()
	case "search":
		return c.search()
	case "read":
		return c.read()
	case "timeline":
		return c.timeline()
	case "evidence":
		return c.evidence()
	case "capture":
		return c.capture()
	case "update":
		return c.update()
	case "task":
		return c.task()
	case "resume":
		return c.resume()
	case "recover":
		return c.recover()
	case "changes":
		return c.changes()
	case "watch", "unwatch":
		return c.watch(cmd)
	case "jobs", "wait":
		return c.jobs(cmd)
	case "run":
		return c.run()
	case "sim":
		return c.sim()
	case "mcp":
		return c.mcp()
	case "tokenize":
		return c.tokenize()
	case "recall":
		return c.recall()
	case "handoff":
		return c.handoff()
	case "status":
		var detail bool
		c.flags.BoolVar(&detail, "detail", false, "include zero counters")
		if _, ok := c.parse(); !ok {
			return 2
		}
		return c.call(false, "status", contract.StatusRequest{MaxBytes: c.maxBytes, Detail: detail})
	default:
		return c.admin(cmd)
	}
}
