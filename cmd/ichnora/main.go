//go:build (linux && !android) || (darwin && !ios)

// Command ichnora is the single executable: service, CLI and MCP bridge.
package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/timfewi/ichnora/internal/config"
	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/mcpbridge"
	"github.com/timfewi/ichnora/internal/server"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const stdinJSONLimit = 1 << 20

const usage = `usage: ichnora <command> [flags] [args]

Agent commands (agent socket):
  watch NAME PATH         register an input (--tree or --progress), unwatch NAME removes it
  run NAME [--task ID] [--on WATCH] -- COMMAND ...    preserve child streams and status
      --record [--event KEY] [--expected-revision REV]   keep a recovery marker for the task
  jobs [NAME]             snapshot, delta (--cursor), or evidence (--id, --task, --running)
  wait NAME               wait up to 15 seconds (--id ID instead of NAME, --next, --cursor, --timeout)
  context QUERY           compact read-only context (--task, --file, --question, --max-bytes, --explain)
  context --objective GOAL  derive a focused preview query locally
  context --task ID --mode working_set|shortlist [--inputs-stdin] [--max-bytes N]
  search QUERY            scoped retrieval (--view, --derived-from, --task, --session, --kind, --file, --file-filter, --projection, --since, --until, --limit, --cursor)
  read ID...              batch details or one record (--chunked, --cursor)
  changes TASK_ID         task changes (--sync-token, --cursor, --kind, --projection, --limit)
  timeline ID             decision or task history (--cursor, --limit, --known-at, --valid-at)
  evidence CLAIM_ID       validate support and dependencies (--lines)
  sim propose|observe|history   record and retrieve problem-specific attempts (see docs/operations.md)
  sim compare PROBLEM LEFT RIGHT   compare attempts and recheck result files
  capture                 record claims; JSON CaptureRequest on stdin
  update ID               --status disputed|invalidated --reason TEXT
  task list|create|checkpoint|transition   (see docs/contract.md)
  resume TASK_ID          working context of an explicitly selected task
  recover --latest|--task ID   review the last accepted state after an interruption (--limit, --cursor)
  handoff export OUT --task ID --role ROLE [--depends-on ROLE]   write IDs and status to a private file
  handoff check FILE [--role ROLE]   compare entries for this worktree with their current tasks
  handoff compare FILE --role ROLE   recheck a sibling task in this worktree (--max-bytes N)
  handoff assemble OUT FILE...       merge private exports offline
  status                  health, scope, storage and historical boundaries (--detail includes zero counts)
  mcp                     stdio MCP bridge (--role reader|reader,capture)
  recall                  hook lookup in the caller's project (JSON on stdin; --format json|prompt-hook)

Owner commands (admin socket):
  projects | discover | enroll PATH | withdraw PROJECT | policy PATH
  cleanup status|pause|resume   inspect or pause automatic quarantine of missing checkouts
  relocate preview|apply PROJECT_ID --map WORKTREE_ID=ABSOLUTE_PATH ... [--name NAME]
                          [--accept-identity-change] [--confirm TOKEN]   keep identity after a move
  share CLAIM_ID --to PROJECT | --space NAME | revoke SHARE_ID
  space list | add NAME [--path DIR] | remove NAME   groups of projects that see the claims shared with them
  retention preview|apply --selector claim|claim-tree|session|project --target ID [--confirm TOKEN]
  backup OUT | environment

Service and maintenance:
  serve [--config PATH]   run the service (owns the database)
  restore --config PATH BACKUP   replace the database while the service is stopped
  tokenize [--objective] QUERY
  version
  --instructions            print the offline agent guide

Read commands accept --max-bytes. Output is the contract JSON; exit codes follow docs/contract.md.
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// common flags shared by every client command.
type common struct {
	socket, adminSocket, config string
	maxBytes                    int
}

func (c *common) register(fs *flag.FlagSet) {
	// A missing flag allows discovery. An explicitly empty path must never
	// redirect an operation to the default service or state directory.
	path := func(dst *string) func(string) error {
		return func(v string) error {
			if v == "" {
				return errors.New("empty path")
			}
			*dst = v
			return nil
		}
	}
	c.socket, c.adminSocket = os.Getenv("ICHNORA_SOCKET"), os.Getenv("ICHNORA_ADMIN_SOCKET")
	fs.Func("socket", "agent socket", path(&c.socket))
	fs.Func("admin-socket", "admin socket", path(&c.adminSocket))
	fs.Func("config", "service configuration", path(&c.config))
	fs.IntVar(&c.maxBytes, "max-bytes", 0, "response byte budget")
}

func (c *common) client(admin bool) (server.Client, error) {
	sock := c.socket
	if admin {
		sock = c.adminSocket
	}
	if sock == "" {
		cfg, err := config.Load(c.config)
		if err != nil {
			return server.Client{}, err
		}
		sock = cfg.AgentSocket
		if admin {
			sock = cfg.AdminSocket
		}
	}
	return server.Client{Socket: sock, Author: cmp.Or(os.Getenv("ICHNORA_AUTHOR"), "cli")}, nil
}

// list collects a repeatable string flag.
type list []string

func (l *list) String() string     { return strings.Join(*l, ",") }
func (l *list) Set(v string) error { *l = append(*l, v); return nil }

func decodeStdinJSON(stdin io.Reader, dst any) error {
	data, err := io.ReadAll(io.LimitReader(stdin, stdinJSONLimit+1))
	if err != nil {
		return contract.Errf(contract.CodeInvalid, "request is not valid JSON for this operation")
	}
	if len(data) > stdinJSONLimit {
		return contract.Errf(contract.CodeInvalid, "stdin JSON exceeds the %d-byte limit", stdinJSONLimit)
	}
	return contract.Decode(bytes.NewReader(data), dst)
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	cmd, rest := args[0], args[1:]
	ctx := context.Background()
	var c common
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	c.register(fs)
	// interspersed parses flags after positional arguments as well.
	parse := func() ([]string, bool) {
		var pos []string
		for {
			if err := fs.Parse(rest); err != nil {
				return nil, false
			}
			rest = fs.Args()
			if len(rest) == 0 {
				return pos, true
			}
			pos = append(pos, rest[0])
			rest = rest[1:]
		}
	}
	call := func(admin bool, op string, req any) int {
		cl, err := c.client(admin)
		if err != nil {
			fmt.Fprintln(stderr, "ichnora:", err)
			return 2
		}
		out, perr := cl.Call(ctx, op, req)
		if out == nil && perr != nil {
			out = contract.EncodeError(op, perr)
		}
		fmt.Fprintln(stdout, string(out))
		if perr != nil {
			return contract.ExitCode(perr.Code)
		}
		return 0
	}
	switch cmd {
	case "tokenize":
		objective := fs.Bool("objective", false, "show focused goal terms")
		pos, ok := parse()
		if !ok || len(pos) != 1 {
			fmt.Fprintln(stderr, "usage: ichnora tokenize [--objective] QUERY")
			return 2
		}
		return tokenize(pos[0], *objective, c.maxBytes, stdout)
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
		if pos, ok := parse(); !ok || len(pos) != 0 {
			fmt.Fprintln(stderr, "usage: ichnora serve [--config PATH]")
			return 2
		}
		return serve(c.config, stderr)
	case "restore":
		pos, ok := parse()
		if !ok || len(pos) != 1 {
			fmt.Fprintln(stderr, "usage: ichnora restore --config PATH BACKUP")
			return 2
		}
		return restore(c.config, pos[0], stdout, stderr)
	case "recall":
		var format string
		fs.StringVar(&format, "format", "json", "hook format: json or prompt-hook")
		pos, ok := parse()
		if !ok || len(pos) != 0 || (format != "json" && format != "prompt-hook") {
			return 2
		}
		return runRecall(ctx, c, format, stdin, stdout)
	case "watch", "unwatch":
		tree := fs.Bool("tree", false, "recursive directory")
		progress := fs.Bool("progress", false, "metadata only")
		pos, ok := parse()
		if !ok || *tree && *progress {
			return 2
		}
		if cmd == "unwatch" {
			if len(pos) != 1 || *tree || *progress {
				return 2
			}
			return call(false, "track", contract.TrackRequest{Action: cmd, Name: pos[0]})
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
		return call(false, "track", contract.TrackRequest{Action: cmd, Name: pos[0], Path: pos[1], Kind: kind})
	case "jobs", "wait":
		req := contract.JobsRequest{Wait: cmd == "wait"}
		fs.StringVar(&req.ID, "id", "", "execution ID")
		fs.StringVar(&req.TaskID, "task", "", "task ID")
		fs.StringVar(&req.Cursor, "cursor", "", "jobs cursor")
		if !req.Wait {
			fs.BoolVar(&req.Running, "running", false, "only running jobs")
		}
		if req.Wait {
			fs.BoolVar(&req.Next, "next", false, "require a new run")
			fs.IntVar(&req.Timeout, "timeout", 15, "seconds to wait")
		}
		pos, ok := parse()
		if !ok || len(pos) > 1 {
			return 2
		}
		if len(pos) == 1 {
			req.Name = pos[0]
		}
		req.MaxBytes = c.maxBytes
		return call(false, "jobs", req)
	case "run":
		i := slices.Index(rest, "--")
		if i < 1 || i+1 >= len(rest) {
			fmt.Fprintln(stderr, "usage: ichnora run NAME [--task ID [--record [--event KEY] [--expected-revision REV]]] [--on WATCH] -- COMMAND ...")
			return 2
		}
		argv := rest[i+1:]
		rest = rest[:i]
		var on list
		fs.Var(&on, "on", "content watch (repeatable, defaults to all)")
		start := contract.TrackRequest{Action: "start"}
		fs.StringVar(&start.TaskID, "task", "", "task ID")
		fs.BoolVar(&start.Record, "record", false, "keep a recovery marker for the task")
		// An unset shell variable must not drop a requested precondition.
		fs.Func("event", "start this recorded event at most once", func(v string) error {
			if start.Event = v; v == "" {
				return errors.New("empty event")
			}
			return nil
		})
		fs.Func("expected-revision", "task revision precondition", func(v string) (err error) {
			if start.ExpectedRevision, err = strconv.ParseInt(v, 10, 64); err == nil && start.ExpectedRevision < 1 {
				err = errors.New("revisions start at 1")
			}
			return err
		})
		pos, ok := parse()
		if !ok || len(pos) != 1 {
			return 2
		}
		start.Name, start.On = pos[0], on
		if start.Record && start.TaskID == "" || !start.Record && (start.Event != "" || start.ExpectedRevision != 0) {
			fmt.Fprintln(stderr, "ichnora: --record requires --task, and --event or --expected-revision require --record")
			return 2
		}
		cl, err := c.client(false)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		return runTracked(ctx, cl, start, argv, stdin, stdout, stderr)
	case "context":
		var req contract.ContextRequest
		fs.StringVar(&req.Objective, "objective", "", "preview goal instead of query and question")
		var files list
		fs.StringVar(&req.Mode, "mode", "", "working_set or shortlist (default preview)")
		inputs := fs.Bool("inputs-stdin", false, "read working_set observations and proposal as JSON")
		fs.BoolVar(&req.Brief, "brief", false, "prefer titles for working claims in a preview")
		fs.BoolVar(&req.Explain, "explain", false, "show preview selection and omissions without content")
		fs.StringVar(&req.TaskID, "task", "", "explicit task ID to preview without resuming")
		fs.StringVar(&req.Question, "question", "", "optional fuller question for one local lookup")
		fs.Var(&files, "file", "project-relative path to prioritize (repeatable)")
		pos, ok := parse()
		if !ok {
			return 2
		}
		req.Query, req.Files, req.MaxBytes = strings.Join(pos, " "), files, c.maxBytes
		if *inputs {
			if err := decodeStdinJSON(stdin, &req.PacketInputs); err != nil {
				fmt.Fprintln(stdout, string(contract.EncodeError("context", err.(*contract.Error))))
				return 2
			}
		}
		return call(false, "context", req)
	case "search":
		var req contract.SearchRequest
		var kinds, files list
		fs.StringVar(&req.FileFilter, "file-filter", "", "exact local reference path")
		fs.StringVar(&req.Projection, "projection", "", "compact for IDs and verdicts")
		fs.StringVar(&req.View, "view", "", "working|history|all|review")
		fs.StringVar(&req.Question, "question", "", "optional question for one targeted local lookup")
		fs.StringVar(&req.DerivedFrom, "derived-from", "", "direct derivatives of a visible claim")
		fs.StringVar(&req.TaskID, "task", "", "task filter")
		fs.StringVar(&req.SessionID, "session", "", "session filter")
		fs.Var(&kinds, "kind", "kind filter (repeatable)")
		fs.Var(&files, "file", "file relevance (repeatable)")
		fs.StringVar(&req.Since, "since", "", "RFC 3339 lower bound")
		fs.StringVar(&req.Until, "until", "", "RFC 3339 upper bound")
		fs.IntVar(&req.Limit, "limit", 0, "results per page")
		fs.StringVar(&req.Cursor, "cursor", "", "next_cursor from a previous page")
		pos, ok := parse()
		if !ok {
			return 2
		}
		req.Query, req.Kinds, req.Files, req.MaxBytes = strings.Join(pos, " "), kinds, files, c.maxBytes
		return call(false, "search", req)
	case "read":
		var req contract.ReadRequest
		fs.BoolVar(&req.Chunked, "chunked", false, "read one record as successive UTF-8 fragments")
		fs.StringVar(&req.Cursor, "cursor", "", "next_cursor from a chunked read")
		pos, ok := parse()
		if !ok {
			return 2
		}
		req.IDs, req.MaxBytes = pos, c.maxBytes
		return call(false, "read", req)
	case "changes":
		var req contract.ChangesRequest
		fs.IntVar(&req.Limit, "limit", 0, "changes per page")
		fs.StringVar(&req.Cursor, "cursor", "", "next_cursor from the previous page")
		fs.StringVar(&req.SyncToken, "sync-token", "", "token from the last completed window")
		fs.StringVar(&req.Kind, "kind", "", "claim or task")
		fs.StringVar(&req.Projection, "projection", "", "compact for IDs and actions")
		pos, ok := parse()
		if !ok || len(pos) != 1 {
			return 2
		}
		req.TaskID, req.MaxBytes = pos[0], c.maxBytes
		return call(false, "changes", req)
	case "timeline":
		var req contract.TimelineRequest
		fs.StringVar(&req.KnownAt, "known-at", "", "recording cutoff (RFC 3339)")
		fs.StringVar(&req.ValidAt, "valid-at", "", "effective time (RFC 3339)")
		fs.IntVar(&req.Limit, "limit", 0, "history entries per page")
		fs.StringVar(&req.Cursor, "cursor", "", "next_cursor from the previous page")
		pos, ok := parse()
		if !ok || len(pos) != 1 {
			return 2
		}
		req.ID, req.MaxBytes = pos[0], c.maxBytes
		return call(false, "timeline", req)
	case "evidence":
		var lines int
		fs.IntVar(&lines, "lines", 0, "excerpt lines")
		pos, ok := parse()
		if !ok || len(pos) != 1 {
			return 2
		}
		return call(false, "evidence", contract.EvidenceRequest{ID: pos[0], ExcerptLines: lines, MaxBytes: c.maxBytes})
	case "sim":
		var req contract.SimRequest
		fs.Var((*list)(&req.LearnFrom), "learn-from", "also remember the result while this input and the evidence match (repeatable)")
		fs.StringVar(&req.Cause, "cause", "", "suspected root cause")
		fs.StringVar(&req.Change, "change", "", "proposed intervention")
		fs.StringVar(&req.Prediction, "prediction", "", "expected outcome")
		fs.StringVar(&req.Context, "context", "", "evaluation context")
		fs.StringVar(&req.Outcome, "outcome", "", "observed outcome")
		fs.StringVar(&req.Evidence, "evidence", "", "project-relative evaluation artifact")
		fs.IntVar(&req.Offset, "offset", 0, "history offset")
		fs.IntVar(&req.Limit, "limit", 0, "history page size")
		pos, ok := parse()
		if !ok || len(pos) < 2 || len(pos) > 4 || (len(pos) == 4) != (pos[0] == "compare") {
			fmt.Fprintln(stderr, "usage: ichnora sim propose|observe PROBLEM ATTEMPT [flags], ichnora sim history PROBLEM or ichnora sim compare PROBLEM LEFT RIGHT")
			return 2
		}
		req.Action, req.Problem, req.MaxBytes = pos[0], pos[1], c.maxBytes
		switch len(pos) {
		case 3:
			req.Attempt = pos[2]
		case 4:
			req.Left, req.Right = pos[2], pos[3]
		}
		return call(false, "sim", req)
	case "capture":
		if _, ok := parse(); !ok {
			return 2
		}
		var req contract.CaptureRequest
		if err := decodeStdinJSON(stdin, &req); err != nil {
			fmt.Fprintln(stdout, string(contract.EncodeError("capture", err.(*contract.Error))))
			return 2
		}
		return call(false, "capture", req)
	case "update":
		var req contract.UpdateRequest
		var revision int64
		fs.Int64Var(&revision, "expected-revision", 0, "claim revision precondition")
		fs.StringVar(&req.RequestID, "request-id", "", "unique retry key")
		fs.StringVar(&req.Status, "status", "", "disputed|invalidated")
		fs.StringVar(&req.Reason, "reason", "", "reason")
		pos, ok := parse()
		if !ok || len(pos) != 1 {
			return 2
		}
		req.ID = pos[0]
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "expected-revision" {
				req.ExpectedRevision = &revision
			}
		})
		return call(false, "update", req)
	case "task":
		var req contract.TaskRequest
		fs.IntVar(&req.Limit, "limit", 0, "task list page size")
		fs.StringVar(&req.Cursor, "cursor", "", "task list continuation")
		fs.StringVar(&req.RequestID, "request-id", "", "unique retry key")
		var stdinJSON bool
		fs.StringVar(&req.Title, "title", "", "task title (create)")
		fs.StringVar(&req.ProgressRef, "progress-ref", "", "project-relative progress file (create)")
		fs.Int64Var(&req.ExpectedRevision, "expected-revision", 0, "revision precondition")
		fs.StringVar(&req.To, "to", "", "target state (transition)")
		fs.StringVar(&req.Reason, "reason", "", "transition reason")
		fs.BoolVar(&stdinJSON, "checkpoint-stdin", false, "read checkpoint JSON from stdin")
		pos, ok := parse()
		if !ok || len(pos) == 0 {
			fmt.Fprintln(stderr, "usage: ichnora task list|create|checkpoint TASK|transition TASK")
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
			if err := decodeStdinJSON(stdin, &cp); err != nil {
				fmt.Fprintln(stdout, string(contract.EncodeError("task", err.(*contract.Error))))
				return 2
			}
			req.Checkpoint = &cp
		}
		return call(false, "task", req)
	case "resume":
		pos, ok := parse()
		if !ok || len(pos) != 1 {
			return 2
		}
		return call(false, "resume", contract.ResumeRequest{TaskID: pos[0], MaxBytes: c.maxBytes})
	case "recover":
		var req contract.RecoverRequest
		fs.BoolVar(&req.Latest, "latest", false, "propose the only unfinished task of this worktree")
		fs.StringVar(&req.TaskID, "task", "", "explicit task ID")
		fs.IntVar(&req.Limit, "limit", 0, "candidates per page")
		fs.StringVar(&req.Cursor, "cursor", "", "next_cursor of the candidates")
		pos, ok := parse()
		if !ok || len(pos) != 0 || req.Latest == (req.TaskID != "") {
			fmt.Fprintln(stderr, "usage: ichnora recover --latest [--limit N] [--cursor CURSOR] | --task ID")
			return 2
		}
		req.MaxBytes = c.maxBytes
		return call(false, "recover", req)
	case "handoff":
		var task, role string
		var depends list
		fs.StringVar(&task, "task", "", "task to export")
		fs.Func("role", "reviewed role name", func(v string) error {
			if role = v; !contract.ValidHandoffRole(v) {
				return errors.New("expected lowercase letters, digits and hyphens")
			}
			return nil
		})
		fs.Var(&depends, "depends-on", "role this work depends on (repeatable)")
		pos, ok := parse()
		if !ok {
			return 2
		}
		return runHandoff(ctx, &c, pos, task, role, depends, stdout, stderr)
	case "status":
		var detail bool
		fs.BoolVar(&detail, "detail", false, "include zero counters")
		if _, ok := parse(); !ok {
			return 2
		}
		return call(false, "status", contract.StatusRequest{MaxBytes: c.maxBytes, Detail: detail})
	case "mcp":
		var role string
		fs.StringVar(&role, "role", "", "narrow the agent socket's roles, e.g. reader")
		if _, ok := parse(); !ok {
			return 2
		}
		cl, err := c.client(false)
		if err != nil {
			fmt.Fprintln(stderr, "ichnora:", err)
			return 2
		}
		// Without an override the bridge reports the name of the MCP client.
		cl.Role, cl.Author = role, os.Getenv("ICHNORA_AUTHOR")
		srv := mcpbridge.Server(contract.ReleaseVersion, cl)
		if err := srv.Run(ctx, &mcp.StdioTransport{}); err != nil && !errors.Is(err, context.Canceled) {
			fmt.Fprintln(stderr, "ichnora mcp:", err)
			return 1
		}
		return 0
	}
	return adminCommand(cmd, fs, parse, &c, call, stderr)
}

func adminCommand(cmd string, fs *flag.FlagSet, parse func() ([]string, bool), c *common,
	call func(bool, string, any) int, stderr io.Writer) int {
	var req contract.AdminRequest
	switch cmd {
	case "projects", "discover", "environment":
		if _, ok := parse(); !ok {
			return 2
		}
		return call(true, cmd, req)
	case "enroll":
		fs.StringVar(&req.Name, "name", "", "project name")
		fs.StringVar(&req.WorktreeOf, "worktree-of", "", "map PATH as a worktree of this project")
		pos, ok := parse()
		if !ok || len(pos) != 1 {
			return 2
		}
		req.Path = pos[0]
	case "withdraw":
		pos, ok := parse()
		if !ok || len(pos) != 1 {
			return 2
		}
		req.Project = pos[0]
	case "policy":
		pos, ok := parse()
		if !ok || len(pos) != 1 {
			return 2
		}
		req.Path = pos[0]
	case "share":
		fs.StringVar(&req.ToProject, "to", "", "target project")
		fs.StringVar(&req.ToSpace, "space", "", "target space")
		pos, ok := parse()
		if !ok || len(pos) != 1 {
			return 2
		}
		req.ClaimID = pos[0]
	case "space":
		fs.Func("path", "limit the space to projects at or below this directory", func(v string) (err error) {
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
		pos, ok := parse()
		switch {
		case ok && len(pos) == 1 && pos[0] == "list":
			return call(true, "spaces", req)
		case ok && len(pos) == 2 && (pos[0] == "add" || pos[0] == "remove"):
			req.Name = pos[1]
			return call(true, cmd+"_"+pos[0], req)
		}
		fmt.Fprintln(stderr, "usage: ichnora space list | add NAME [--path DIR] | remove NAME")
		return 2
	case "revoke":
		pos, ok := parse()
		if !ok || len(pos) != 1 {
			return 2
		}
		req.ShareID = pos[0]
	case "backup":
		pos, ok := parse()
		if !ok || len(pos) != 1 {
			return 2
		}
		req.Out = pos[0]
	case "cleanup":
		pos, ok := parse()
		if !ok || len(pos) != 1 || (pos[0] != "status" && pos[0] != "pause" && pos[0] != "resume") {
			fmt.Fprintln(stderr, "usage: ichnora cleanup status|pause|resume")
			return 2
		}
		return call(true, cmd+"_"+pos[0], req)
	case "relocate":
		fs.Func("map", "WORKTREE_ID=ABSOLUTE_PATH (repeatable)", func(v string) error {
			worktree, path, ok := strings.Cut(v, "=")
			if !ok || worktree == "" || path == "" {
				return errors.New("expected WORKTREE_ID=ABSOLUTE_PATH")
			}
			req.Map = append(req.Map, contract.RootMapping{Worktree: worktree, Path: path})
			return nil
		})
		fs.StringVar(&req.Name, "name", "", "new display name")
		fs.BoolVar(&req.AcceptIdentityChange, "accept-identity-change", false, "assign the worktree to a reviewed copy")
		fs.StringVar(&req.Confirm, "confirm", "", "token from the preview")
		pos, ok := parse()
		if !ok || len(pos) != 2 || (pos[0] != "preview" && pos[0] != "apply") || len(req.Map) == 0 {
			fmt.Fprintln(stderr, "usage: ichnora relocate preview|apply PROJECT_ID --map WORKTREE_ID=ABSOLUTE_PATH ...")
			return 2
		}
		req.Project = pos[1]
		return call(true, cmd+"_"+pos[0], req)
	case "retention":
		fs.StringVar(&req.Selector, "selector", "", "claim|claim-tree|session|project")
		fs.StringVar(&req.Target, "target", "", "selected ID")
		fs.StringVar(&req.Confirm, "confirm", "", "token from the preview")
		pos, ok := parse()
		if !ok || len(pos) == 0 || (pos[0] != "preview" && pos[0] != "apply") {
			fmt.Fprintf(stderr, "usage: ichnora %s preview|apply ...\n", cmd)
			return 2
		}
		return call(true, cmd+"_"+pos[0], req)
	default:
		fmt.Fprint(stderr, usage)
		return 2
	}
	return call(true, cmd, req)
}
