//go:build (linux && !android) || (darwin && !ios)

package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/timfewi/ichnora/internal/contract"
)

func (c *command) admin(cmd string) int {
	var req contract.AdminRequest
	switch cmd {
	case "projects", "discover", "environment":
		if _, ok := c.parse(); !ok {
			return 2
		}
		return c.call(true, cmd, req)
	case "enroll":
		c.flags.StringVar(&req.Name, "name", "", "project name")
		c.flags.StringVar(&req.WorktreeOf, "worktree-of", "", "map PATH as a worktree of this project")
		pos, ok := c.parse()
		if !ok || len(pos) != 1 {
			return 2
		}
		req.Path = pos[0]
	case "withdraw":
		pos, ok := c.parse()
		if !ok || len(pos) != 1 {
			return 2
		}
		req.Project = pos[0]
	case "policy":
		pos, ok := c.parse()
		if !ok || len(pos) != 1 {
			return 2
		}
		req.Path = pos[0]
	case "share":
		c.flags.StringVar(&req.ToProject, "to", "", "target project")
		c.flags.StringVar(&req.ToSpace, "space", "", "target space")
		pos, ok := c.parse()
		if !ok || len(pos) != 1 {
			return 2
		}
		req.ClaimID = pos[0]
	case "space":
		c.flags.Func("path", "limit the space to projects at or below this directory", func(v string) (err error) {
			// Resolve links before "..", or the space could cover other projects.
			if !filepath.IsAbs(v) {
				wd, err := os.Getwd()
				if err != nil {
					return err
				}
				v = wd + "/" + v
			}
			req.Path, err = filepath.EvalSymlinks(v)
			return err
		})
		pos, ok := c.parse()
		switch {
		case ok && len(pos) == 1 && pos[0] == "list":
			return c.call(true, "spaces", req)
		case ok && len(pos) == 2 && (pos[0] == "add" || pos[0] == "remove"):
			req.Name = pos[1]
			return c.call(true, cmd+"_"+pos[0], req)
		}
		fmt.Fprintln(c.stderr, "usage: ichnora space list | add NAME [--path DIR] | remove NAME")
		return 2
	case "revoke":
		pos, ok := c.parse()
		if !ok || len(pos) != 1 {
			return 2
		}
		req.ShareID = pos[0]
	case "backup":
		pos, ok := c.parse()
		if !ok || len(pos) != 1 {
			return 2
		}
		req.Out = pos[0]
	case "cleanup":
		pos, ok := c.parse()
		if !ok || len(pos) != 1 || (pos[0] != "status" && pos[0] != "pause" && pos[0] != "resume") {
			fmt.Fprintln(c.stderr, "usage: ichnora cleanup status|pause|resume")
			return 2
		}
		return c.call(true, cmd+"_"+pos[0], req)
	case "relocate":
		c.flags.Func("map", "WORKTREE_ID=ABSOLUTE_PATH (repeatable)", func(v string) error {
			worktree, path, ok := strings.Cut(v, "=")
			if !ok || worktree == "" || path == "" {
				return errors.New("expected WORKTREE_ID=ABSOLUTE_PATH")
			}
			req.Map = append(req.Map, contract.RootMapping{Worktree: worktree, Path: path})
			return nil
		})
		c.flags.StringVar(&req.Name, "name", "", "new display name")
		c.flags.BoolVar(&req.AcceptIdentityChange, "accept-identity-change", false, "assign the worktree to a reviewed copy")
		c.flags.StringVar(&req.Confirm, "confirm", "", "token from the preview")
		pos, ok := c.parse()
		if !ok || len(pos) != 2 || (pos[0] != "preview" && pos[0] != "apply") || len(req.Map) == 0 {
			fmt.Fprintln(c.stderr, "usage: ichnora relocate preview|apply PROJECT_ID --map WORKTREE_ID=ABSOLUTE_PATH ...")
			return 2
		}
		req.Project = pos[1]
		return c.call(true, cmd+"_"+pos[0], req)
	case "retention":
		c.flags.StringVar(&req.Selector, "selector", "", "claim|claim-tree|session|project")
		c.flags.StringVar(&req.Target, "target", "", "selected ID")
		c.flags.StringVar(&req.Confirm, "confirm", "", "token from the preview")
		pos, ok := c.parse()
		if !ok || len(pos) == 0 || (pos[0] != "preview" && pos[0] != "apply") {
			fmt.Fprintf(c.stderr, "usage: ichnora %s preview|apply ...\n", cmd)
			return 2
		}
		return c.call(true, cmd+"_"+pos[0], req)
	default:
		fmt.Fprint(c.stderr, usage)
		return 2
	}
	return c.call(true, cmd, req)
}
