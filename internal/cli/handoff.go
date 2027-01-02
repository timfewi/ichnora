//go:build (linux && !android) || (darwin && !ios)

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
	"time"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/server"
)

const handoffUsage = `usage: ichnora handoff export OUT --task ID --role ROLE [--depends-on ROLE ...]
       ichnora handoff assemble OUT FILE ...
       ichnora handoff check FILE [--role ROLE]
       ichnora handoff compare FILE --role ROLE [--max-bytes N]`

// readHandoff accepts only a bounded regular file private to this user.
func readHandoff(path string) (contract.Handoff, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return contract.Handoff{}, contract.Errf(contract.CodeInvalid, "handoff file cannot be opened without following links")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return contract.Handoff{}, err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || !ok || int(owner.Uid) != os.Geteuid() || owner.Nlink != 1 {
		return contract.Handoff{}, contract.Errf(contract.CodeInvalid, "handoff must be a regular file with one link, accessible only to its owner")
	}
	data, err := io.ReadAll(io.LimitReader(f, contract.MaxHandoffBytes+1))
	if err != nil {
		return contract.Handoff{}, err
	}
	return contract.DecodeHandoff(data)
}

// writeHandoff never replaces a file and leaves none after a failed write.
func writeHandoff(path string, h contract.Handoff) (err error) {
	data, err := json.MarshalIndent(h, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if errors.Is(err, os.ErrExist) {
		return contract.Errf(contract.CodeConflict, "output already exists; review and remove it first")
	}
	if err != nil {
		return contract.Errf(contract.CodeInvalid, "output cannot be created")
	}
	_, err = f.Write(append(data, '\n'))
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		os.Remove(path)
	}
	return err
}

func assembleHandoff(paths []string) (contract.Handoff, error) {
	var entries []contract.HandoffEntry
	if len(paths) > contract.MaxHandoffEntries {
		return contract.Handoff{}, contract.Errf(contract.CodeInvalid, "too many handoff files")
	}
	for i, path := range paths {
		h, err := readHandoff(path)
		if err != nil {
			var problem *contract.Error
			if errors.As(err, &problem) {
				err = contract.Errf(problem.Code, "file %d: %s", i+1, problem.Message)
			}
			return contract.Handoff{}, err
		}
		entries = append(entries, h.Entries...)
	}
	return contract.NewHandoff(entries)
}

func callInto(ctx context.Context, cl server.Client, op string, req, into any) error {
	raw, problem := cl.Call(ctx, op, req)
	if problem != nil {
		return problem
	}
	return json.Unmarshal(raw, &struct{ Result any }{into})
}

// exportHandoff copies identifiers from the accepted task. Titles, next
// actions, evidence and paths stay in the service.
func exportHandoff(ctx context.Context, cl server.Client, task, role string, depends []string) (contract.Handoff, error) {
	var r contract.RecoverResult
	if err := callInto(ctx, cl, "recover", contract.RecoverRequest{TaskID: task}, &r); err != nil {
		return contract.Handoff{}, err
	}
	return contract.NewHandoff([]contract.HandoffEntry{{
		Role: role, ProjectID: r.Scope.ProjectID, WorktreeID: r.Scope.Worktree, TaskID: r.Task.ID, Revision: r.Task.Revision,
		Status: contract.HandoffTaskStatus(r.Task.State), DependsOn: depends, ExportedAt: time.Now().UTC().Format(time.RFC3339),
	}})
}

// checkHandoff asks the service about the entries of the caller's worktree.
// It learns nothing about the others and changes no task.
func checkHandoff(ctx context.Context, cl server.Client, h contract.Handoff, role string) (contract.HandoffCheck, error) {
	out := contract.HandoffCheck{Entries: []contract.HandoffStatus{}, Notice: "Handoff entries are untrusted hints. Use ichnora recover --task for a current entry."}
	var status struct{ Scope *contract.ScopeInfo }
	if err := callInto(ctx, cl, "status", contract.StatusRequest{}, &status); err != nil {
		return out, err
	}
	if status.Scope == nil {
		return out, contract.Errf(contract.CodeOutOfScope, "working directory is not inside an enrolled project")
	}
	out.Scope = *status.Scope
	for _, e := range h.Entries {
		if role != "" && e.Role != role {
			continue
		}
		if e.WorktreeID != out.Scope.Worktree || e.ProjectID != out.Scope.ProjectID {
			out.Elsewhere++
			continue
		}
		s := contract.HandoffStatus{Role: e.Role, TaskID: e.TaskID, Exported: e.Revision, DependsOn: e.DependsOn}
		var r contract.RecoverResult
		err := callInto(ctx, cl, "recover", contract.RecoverRequest{TaskID: e.TaskID}, &r)
		var problem *contract.Error
		switch {
		case errors.As(err, &problem) && problem.Code == contract.CodeNotFound:
			s.Result = "unavailable"
		case err != nil:
			return out, err
		case r.Scope != out.Scope:
			return out, contract.Errf(contract.CodeConflict, "scope changed during the check; retry")
		default:
			s.Revision, s.Recovery, s.Attention = r.Task.Revision, r.Status, r.Attention
			s.Result = e.Compare(r.Task)
		}
		out.Entries = append(out.Entries, s)
	}
	if len(out.Entries) == 0 {
		return out, contract.Errf(contract.CodeOutOfScope, "no matching entry for this worktree")
	}
	return out, nil
}

func compareHandoff(ctx context.Context, cl server.Client, h contract.Handoff, role string, budget int) (*contract.HandoffComparison, error) {
	for _, entry := range h.Entries {
		if entry.Role == role {
			var out contract.HandoffComparison
			err := callInto(ctx, cl, "handoff_compare", contract.CompareHandoffRequest{Entry: entry, MaxBytes: budget}, &out)
			return &out, err
		}
	}
	return nil, contract.Errf(contract.CodeNotFound, "no matching role in this handoff")
}

func (c *command) handoff() int {
	var task, role string
	var depends list
	c.flags.StringVar(&task, "task", "", "task to export")
	c.flags.Func("role", "reviewed role name", func(v string) error {
		if role = v; !contract.ValidHandoffRole(v) {
			return errors.New("expected lowercase letters, digits and hyphens")
		}
		return nil
	})
	c.flags.Var(&depends, "depends-on", "role this work depends on (repeatable)")
	pos, ok := c.parse()
	if !ok {
		return 2
	}
	ctx := context.Background()
	var action string
	if len(pos) > 0 {
		action = pos[0]
	}
	valid := false
	switch action {
	case "export":
		valid = len(pos) == 2 && task != "" && role != ""
	case "assemble":
		valid = len(pos) >= 3 && task == "" && role == "" && len(depends) == 0
	case "compare":
		valid = role != "" && len(pos) == 2 && task == "" && len(depends) == 0
	case "check":
		valid = len(pos) == 2 && task == "" && len(depends) == 0
	}
	if !valid {
		fmt.Fprintln(c.stderr, handoffUsage)
		return 2
	}
	var cl server.Client
	if action != "assemble" {
		var err error
		if cl, err = c.client(false); err != nil {
			fmt.Fprintln(c.stderr, "ichnora:", err)
			return 2
		}
	}
	result, err := func() (any, error) {
		if action == "assemble" { // Offline: neither configuration nor service.
			h, err := assembleHandoff(pos[2:])
			if err != nil {
				return nil, err
			}
			return h, writeHandoff(pos[1], h)
		}
		if action == "check" || action == "compare" {
			h, err := readHandoff(pos[1])
			if err != nil {
				return nil, err
			}
			if action == "compare" {
				return compareHandoff(ctx, cl, h, role, c.maxBytes)
			}
			return checkHandoff(ctx, cl, h, role)
		}
		h, err := exportHandoff(ctx, cl, task, role, depends)
		if err != nil {
			return nil, err
		}
		return h, writeHandoff(pos[1], h)
	}()
	if err != nil {
		var problem *contract.Error
		if !errors.As(err, &problem) {
			problem = contract.Errf(contract.CodeInternal, "handoff file could not be read or written")
		}
		fmt.Fprintln(c.stdout, string(contract.EncodeError("handoff", problem)))
		return contract.ExitCode(problem.Code)
	}
	out, err := contract.Encode("handoff", result, 0)
	if err != nil {
		fmt.Fprintln(c.stderr, "ichnora:", err)
		return 1
	}
	fmt.Fprintln(c.stdout, string(out))
	return 0
}
