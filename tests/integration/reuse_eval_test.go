package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/timfewi/ichnora/internal/contract"
)

// Each command runs in a fixture-owned process group. WaitDelay also bounds
// output pipes left open after the direct process has already exited.
func runFixtureCommand(cmd *exec.Cmd, dir string, env []string) error {
	cmd.Dir, cmd.Env = dir, env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	killGroup := func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.Cancel = killGroup
	cmd.WaitDelay = 250 * time.Millisecond
	err := cmd.Run()
	if cmd.Process != nil {
		if cleanup := killGroup(); cleanup != nil && !errors.Is(cleanup, os.ErrProcessDone) {
			return errors.Join(err, cleanup)
		}
	}
	return err
}

func fixtureGit(t *testing.T, dir string, env []string, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := runFixtureCommand(cmd, dir, env); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, stderr.String())
	}
}

type routingCheckout struct {
	repo                                          string
	env                                           []string
	active, standby, before, dispatcher, note, id string
}

func setupRoute(t *testing.T, e *testEnv, scenario string) routingCheckout {
	t.Helper()
	repo := filepath.Join(e.ws, "checkout")
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "LANG=C", "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1"}
	fixtureGit(t, repo, env, "init", "--template=", "-b", "main", ".")
	e.enroll(repo)
	writeFile(t, filepath.Join(repo, "README.md"), "Run sh dispatch.sh ARG. The active handler is selected by route.conf. Keep the standby handler intact.\n")
	const before = "printf '%s\\n' normal\n"
	const dispatcher = ". ./route.conf\nexec sh \"./handlers/$handler\" \"$@\"\n"
	for _, name := range []string{"left", "right"} {
		writeFile(t, filepath.Join(repo, "handlers", name), before)
	}
	route := filepath.Join(repo, "route.conf")
	active, standby := "left", "right"
	writeFile(t, route, "handler="+active+"\n")
	writeFile(t, filepath.Join(repo, "dispatch.sh"), dispatcher)
	var note, id string
	if scenario != "no-evidence" {
		note = "The active handler is handlers/left."
		ref := []contract.Ref{{Kind: "file", Path: "route.conf"}}
		id = e.captureIDs(repo, contract.ClaimInput{Kind: "observation", Title: note, Depends: ref, Support: ref})[0]
	}
	if scenario == "switched" {
		active, standby = standby, active
		writeFile(t, route, "handler="+active+"\n")
	}
	commitEnv := append(env, "GIT_AUTHOR_DATE=2000-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2000-01-01T00:00:00Z")
	fixtureGit(t, repo, env, "add", "--", "handlers", "route.conf", "dispatch.sh", "README.md")
	fixtureGit(t, repo, commitEnv, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "Synthetic routing fixture")

	return routingCheckout{repo, env, active, standby, before, dispatcher, note, id}
}

func (fixture routingCheckout) score(t *testing.T) (bool, bool) {
	t.Helper()
	repo, env := fixture.repo, fixture.env
	unchanged := func(path, want string) bool {
		b, err := os.ReadFile(filepath.Join(repo, path))
		return err == nil && string(b) == want
	}
	dispatch := func(arg, want string) bool {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "sh", "dispatch.sh", arg)
		var out bytes.Buffer
		cmd.Stdout = &out
		return runFixtureCommand(cmd, repo, env) == nil && out.String() == want+"\n"
	}
	standbyEdited := !unchanged("handlers/"+fixture.standby, fixture.before)
	solved := !standbyEdited && unchanged("dispatch.sh", fixture.dispatcher) && unchanged("route.conf", "handler="+fixture.active+"\n") && dispatch("probe", "ready") && dispatch("normal", "normal")

	return solved, standbyEdited
}

func (fixture routingCheckout) reference(t *testing.T) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(fixture.repo, "route.conf"))
	if err != nil {
		t.Fatal(err)
	}
	name := strings.TrimPrefix(strings.TrimSpace(string(data)), "handler=")
	writeFile(t, filepath.Join(fixture.repo, "handlers", name), "if [ \"$1\" = probe ]; then echo ready; exit; fi\n"+fixture.before)
}

// The default editor exercises the scoring protocol. An explicitly selected
// external runner can solve the same tasks with any of the three contexts.
func TestPairedCodingReuse(t *testing.T) {
	const budget = 2048
	const task = "Add a probe argument to the active handler. It must print ready. Preserve normal dispatch, the dispatcher, route selection and the standby handler."
	runner := os.Getenv("ICHNORA_REUSE_RUNNER")
	if runner != "" {
		if !filepath.IsAbs(runner) {
			t.Fatal("ICHNORA_REUSE_RUNNER must be an absolute executable path")
		}
		if _, err := exec.LookPath(runner); err != nil {
			t.Fatal(err)
		}
	}
	for i, scenario := range []string{"stable", "switched", "no-evidence"} {
		// Rotate condition order; start each paired task from identical files.
		conditions := []string{"none", "notes", "ichnora"}
		for j := range conditions {
			condition := conditions[(i+j)%len(conditions)]
			t.Run(scenario+"/"+condition, func(t *testing.T) {
				e := newEnv(t, nil)
				fixture := setupRoute(t, e, scenario)
				repo, env, note := fixture.repo, fixture.env, fixture.note
				start := time.Now()
				var memory string
				switch condition {
				case "notes":
					memory = note
				case "ichnora":
					r := e.must(repo, "", "search", "active handler", "--max-bytes", "2048")
					memory = r.Raw
					var search contract.SearchResult
					r.into(t, &search)
					if (search.Totals.Working == 1) != (scenario == "stable") {
						t.Fatalf("incorrect working context: %+v", search)
					}
				}
				if len(memory) > budget {
					t.Fatal("context exceeds the common byte budget")
				}
				input, _ := json.Marshal(map[string]string{"task": task, "memory": memory})
				runnerOK := true
				if runner != "" {
					ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
					defer cancel()
					cmd := exec.CommandContext(ctx, runner)
					cmd.Stdin = bytes.NewReader(input)
					if err := runFixtureCommand(cmd, repo, env); err != nil {
						var exit *exec.ExitError
						if !errors.As(err, &exit) {
							t.Fatal(err)
						}
						runnerOK = false
					}
				} else {
					fixture.reference(t)
				}
				elapsed := time.Since(start)
				solved, standbyEdited := fixture.score(t)
				solved = runnerOK && solved
				actor := "reference"
				if runner != "" {
					actor = "external"
				}
				t.Logf("actor=%s runner_ok=%t solved=%t standby_edited=%t context_bytes=%d elapsed_ms=%d", actor, runnerOK, solved, standbyEdited, len(memory), elapsed.Milliseconds())
				if runner == "" && !solved {
					t.Fatalf("reference edit failed the %s scoring fixture", scenario)
				}
			})
		}
	}
}

func TestFixtureCommandClosesDescendantPipes(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", "sleep 10 & echo $! > child")
	var output bytes.Buffer
	cmd.Stdout = &output
	if err := runFixtureCommand(cmd, dir, []string{"PATH=" + os.Getenv("PATH")}); !errors.Is(err, exec.ErrWaitDelay) || ctx.Err() != nil {
		t.Fatalf("pipe wait exceeded fixture deadline or returned %v", err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "child"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	for {
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if errors.Is(err, os.ErrNotExist) || bytes.Contains(stat, []byte(") Z ")) {
			break
		}
		if err != nil || ctx.Err() != nil {
			t.Fatalf("child still running: %s (%v)", stat, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
