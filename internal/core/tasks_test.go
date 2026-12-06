package core

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/store"
)

func TestListTasksScopeOrderAndHookLimit(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "db.sqlite"), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	c := &Core{store: st}
	s := Scope{ProjectID: "alpha", Project: "alpha"}
	if out, err := c.listTasks(ctx, s); err != nil || !out.Durable || out.Tasks == nil || len(out.Tasks) != 0 {
		t.Fatalf("empty list: %+v, %v", out, err)
	}

	want := make([]contract.Task, 55)
	err = st.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO projects (id, name, created_at) VALUES ('alpha', 'alpha', 'now'), ('beta', 'beta', 'now')`); err != nil {
			return err
		}
		offset := 0
		for tier, count := range []int{15, 15, 25} {
			for i := 1; i <= count; i++ {
				state := [][2]string{{"active", "reopened"}, {"blocked", "blocked"}, {"completed", "cancelled"}}[tier][i%2]
				id := fmt.Sprintf("tsk_%d_%02d", tier, i)
				task := contract.Task{ID: id, Title: "Task " + id, State: state, Revision: int64(i), UpdatedAt: fmt.Sprintf("2026-01-%02dT00:00:%02dZ", tier+1, i)}
				ref := progressRef{}
				if i%2 == 0 {
					task.Worktree, task.ProgressRef = "worktree", "progress.md"
					ref = progressRef{Path: task.ProgressRef, SHA256: "synthetic digest"}
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO tasks (id, project_id, worktree_id, title, state, revision, created_at, updated_at, progress_ref, origin)
					VALUES (?, 'alpha', NULLIF(?, ''), ?, ?, ?, 'now', ?, ?, '{}')`, id, task.Worktree, task.Title, task.State, task.Revision, task.UpdatedAt, mustJSON(ref)); err != nil {
					return err
				}
				want[offset+count-i] = task
			}
			offset += count
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO tasks (id, project_id, title, state, revision, created_at, updated_at, origin)
			VALUES ('tsk_foreign', 'beta', 'Foreign task', 'active', 1, 'now', '2026-02-01', '{}')`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := c.listTasks(ctx, s)
	if err != nil || !out.Durable || !slices.Equal(out.Tasks, want[:50]) {
		t.Fatalf("scoped list: got %+v, %v; want %+v", out, err, want[:50])
	}
	for _, task := range want[:2] {
		if got, ok, err := c.loadTask(ctx, st.Read(), s, task.ID); err != nil || !ok || got != task {
			t.Fatalf("single task %s: got %+v, %t, %v; want %+v", task.ID, got, ok, err, task)
		}
	}
	if _, ok, err := c.loadTask(ctx, st.Read(), s, "tsk_foreign"); err != nil || ok {
		t.Fatalf("foreign task visible: %t, %v", ok, err)
	}

	hook, err := c.hookContext(ctx, s, "opencode", "new-session", "resume")
	if err != nil {
		t.Fatal(err)
	}
	var listed []string
	for line := range strings.SplitSeq(hook, "\n") {
		if task, ok := strings.CutPrefix(line, "- "); ok {
			id, _, _ := strings.Cut(task, " ")
			listed = append(listed, id)
		}
	}
	if len(listed) != 8 {
		t.Fatalf("hook should show eight open tasks: %s", hook)
	}
	for i, id := range listed {
		if id != want[i].ID {
			t.Fatalf("hook task %d: got %s, want %s", i, id, want[i].ID)
		}
	}
}
