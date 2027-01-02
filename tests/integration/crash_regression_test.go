package integration

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/server"
	"github.com/timfewi/ichnora/internal/service"
)

// A subprocess is required here: cancellation exercises graceful shutdown,
// whereas SIGKILL leaves SQLite's WAL and the state lock to crash recovery.
type serviceProcess struct {
	cmd  *exec.Cmd
	done chan error
	wait bool
}

func startServiceProcess(t *testing.T, e *testEnv) *serviceProcess {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return startServiceBinary(t, e, self)
}

func startServiceBinary(t *testing.T, e *testEnv, self string) *serviceProcess {
	t.Helper()
	cmd := exec.Command(self, "serve", "--config", e.cfgPath)
	cmd.Env = append(os.Environ(), "ICHNORA_TEST_MAIN=1")
	cmd.Stderr = e.logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := &serviceProcess{cmd: cmd, done: make(chan error, 1)}
	go func() { p.done <- cmd.Wait() }()
	t.Cleanup(func() {
		if !p.wait {
			p.cmd.Process.Kill()
			<-p.done
			p.wait = true
		}
	})
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-p.done:
			p.wait = true
			t.Fatalf("service subprocess stopped before readiness: %v\n%s", err, e.logs.String())
		default:
		}
		conn, err := net.DialTimeout("unix", e.cfg.AgentSocket, 20*time.Millisecond)
		if err == nil {
			conn.Close()
			return p
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("service subprocess did not become ready: %s", e.logs.String())
	return nil
}

func (p *serviceProcess) kill(t *testing.T) {
	t.Helper()
	if err := p.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := <-p.done; err == nil {
		t.Fatal("SIGKILL unexpectedly produced a clean exit")
	}
	p.wait = true
}

func TestSIGKILLPreservesAcknowledgedMemory(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	e.stop()
	p := startServiceProcess(t, e)
	claim := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Acknowledged before SIGKILL"})[0]
	r := e.must(e.alpha, checkpointJSON(t, contract.Checkpoint{NextAction: "continue after SIGKILL"}),
		"task", "create", "--title", "Crash durable task", "--checkpoint-stdin")
	var task contract.TaskResult
	r.into(t, &task)
	if wal, err := os.Stat(filepath.Join(e.state, service.DatabaseName) + "-wal"); err != nil || wal.Size() == 0 {
		t.Fatalf("test must crash with committed WAL records: %v", err)
	}
	p.kill(t)
	e.start()
	if got := e.must(e.alpha, "", "read", claim); !strings.Contains(got.Raw, claim) {
		t.Fatal("acknowledged claim lost after SIGKILL")
	}
	if got := e.must(e.alpha, "", "resume", task.Task.ID); !strings.Contains(got.Raw, "continue after SIGKILL") {
		t.Fatal("acknowledged checkpoint lost after SIGKILL")
	}
}

// The relay drops the response only after the actual service has committed.
// The client never sees the acknowledgement, even through a graceful close.
func TestLostResponseAcrossCrash(t *testing.T) {
	for _, mode := range []string{"before-headers", "partial-body"} {
		t.Run(mode, func(t *testing.T) {
			e := configureEnv(t, "", nil)
			p := startServiceProcess(t, e)
			t.Chdir(e.alpha)
			path := filepath.Join(e.root, "relay.sock")
			socket, err := net.Listen("unix", path)
			if err != nil {
				t.Fatal(err)
			}
			upstream := server.Client{Socket: e.cfg.AgentSocket}
			relay := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req contract.TaskRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Errorf("relay decode: %v", err)
				} else if _, failure := upstream.Call(r.Context(), "task", req); failure != nil {
					t.Errorf("service did not commit: %v", failure)
				}
				if mode == "partial-body" {
					w.Header().Set("Content-Length", "100")
					w.Write([]byte("{"))
					w.(http.Flusher).Flush()
				}
				panic(http.ErrAbortHandler)
			})}
			go relay.Serve(socket)
			defer relay.Close()
			t.Setenv("ICHNORA_SOCKET", path)
			args := []string{"task", "create", "--title", "single commit", "--request-id", "crash-retry"}
			lost := e.cli(e.alpha, "", args...)
			if lost.errCode() != contract.CodeUnavailable || !strings.Contains(lost.Error.Message, "outcome is unknown") {
				t.Fatalf("ambiguous response reported as definite: %s", lost.Raw)
			}
			p.kill(t)
			e.start()
			t.Setenv("ICHNORA_SOCKET", e.cfg.AgentSocket)
			var retried, listed contract.TaskResult
			e.must(e.alpha, "", args...).into(t, &retried)
			e.must(e.alpha, "", "task", "list").into(t, &listed)
			if !retried.Replayed || retried.Task.Revision != 1 || len(listed.Tasks) != 1 || listed.Tasks[0].ID != retried.Task.ID {
				t.Fatalf("lost or repeated mutation: %+v %+v", retried, listed)
			}
		})
	}
}
