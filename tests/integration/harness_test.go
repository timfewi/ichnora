package integration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/timfewi/ichnora/internal/cli"
	"github.com/timfewi/ichnora/internal/config"
	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/service"
)

// TestMain lets helper scripts run the CLI from the test binary itself.
func TestMain(m *testing.M) {
	if os.Getenv("ICHNORA_TEST_MAIN") == "1" {
		os.Exit(cli.Run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

func connectMCP(t *testing.T, ctx context.Context, srv *mcp.Server, identity *mcp.Implementation) (*mcp.ClientSession, func()) {
	t.Helper()
	st, ct := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatalf("connect MCP server: %v", err)
	}
	cs, err := mcp.NewClient(identity, nil).Connect(ctx, ct, nil)
	if err != nil {
		ss.Close()
		t.Fatalf("connect MCP client: %v", err)
	}
	return cs, func() {
		cs.Close()
		ss.Close()
	}
}

// testEnv runs the real service on temporary sockets and drives the real CLI.
// The service resolves scope from this process's working directory, so
// cli() changes directory before each call; tests in this package are serial.
type testEnv struct {
	t               testing.TB
	root, ws, state string
	alpha, beta     string
	cfg             config.Config
	cfgPath         string
	cancel          context.CancelFunc
	done            chan error
	logs            *syncBuffer
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

func writeFile(t testing.TB, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// mkRepo creates a minimal Git layout that gitHead can read without git.
func mkRepo(t testing.TB, dir, head string) {
	writeFile(t, filepath.Join(dir, ".git", "HEAD"), "ref: refs/heads/main\n")
	writeFile(t, filepath.Join(dir, ".git", "refs", "heads", "main"), head+"\n")
}

func newEnv(t testing.TB, mutate func(*config.Config)) *testEnv {
	t.Helper()
	return newEnvIn(t, "", mutate)
}

func newEnvIn(t testing.TB, parent string, mutate func(*config.Config)) *testEnv {
	t.Helper()
	e := configureEnv(t, parent, mutate)
	e.start()
	return e
}

// shortTempDir returns an absolute directory without links. Unix socket paths
// are limited to about 100 bytes, so a long TMPDIR falls back to /tmp.
func shortTempDir(t testing.TB) string {
	t.Helper()
	for _, candidate := range []string{os.TempDir(), "/tmp"} {
		resolved, err := filepath.Abs(candidate)
		if err == nil {
			resolved, err = filepath.EvalSymlinks(resolved)
		}
		if err != nil {
			t.Fatal(err)
		}
		if len(resolved) <= 64 {
			return resolved
		}
	}
	t.Fatal("no temporary directory leaves room for a socket path")
	return ""
}

func TestServiceStartsUnderLongTemporaryDirectory(t *testing.T) {
	short, err := os.MkdirTemp(shortTempDir(t), "ich")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(short) })
	long := filepath.Join(short, strings.Repeat("d", 120))
	link := filepath.Join(short, "link")
	if err := errors.Join(os.Mkdir(long, 0o700), os.Symlink(long, link)); err != nil {
		t.Fatal(err)
	}
	t.Chdir(short)
	for name, dir := range map[string]string{"direct": long, "through a link": link, "relative": "link", "short": "."} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("TMPDIR", dir)
			e := newEnv(t, nil)
			e.must(e.root, "", "enroll", e.alpha)
			if n := max(len(e.cfg.AgentSocket), len(e.cfg.AdminSocket)); n > 100 {
				t.Fatalf("socket path has %d bytes", n)
			}
		})
	}
}

// configureEnv leaves the empty state directory for the chosen service.
func configureEnv(t testing.TB, parent string, mutate func(*config.Config)) *testEnv {
	t.Helper()
	if parent == "" {
		parent = shortTempDir(t)
	}
	root, err := os.MkdirTemp(parent, "ich")
	if err != nil {
		t.Fatal(err)
	}
	root, _ = filepath.EvalSymlinks(root)
	e := &testEnv{t: t, root: root, ws: filepath.Join(root, "code"), state: filepath.Join(root, "state"),
		logs: &syncBuffer{}}
	e.alpha, e.beta = filepath.Join(e.ws, "alpha"), filepath.Join(e.ws, "beta")
	mkRepo(t, e.alpha, strings.Repeat("a", 40))
	mkRepo(t, e.beta, strings.Repeat("b", 40))
	writeFile(t, filepath.Join(e.alpha, "parser", "cache.go"), "package parser\n\n// Cache keys include the source digest.\nfunc Key() string { return \"v1\" }\n")
	writeFile(t, filepath.Join(e.beta, "README.md"), "beta project\n")
	e.cfg = config.Config{StateDir: e.state, AgentSocket: filepath.Join(root, "run", "a.sock"),
		AdminSocket: filepath.Join(root, "run", "b.sock"), WorkspaceRoots: []string{e.ws}}
	if mutate != nil {
		mutate(&e.cfg)
	}
	if e.cfg, err = e.cfg.WithDefaults(); err != nil {
		t.Fatal(err)
	}
	e.cfgPath = filepath.Join(root, "config.json")
	data, _ := json.Marshal(e.cfg)
	writeFile(t, e.cfgPath, string(data))
	for k, v := range map[string]string{"ICHNORA_SOCKET": e.cfg.AgentSocket, "ICHNORA_ADMIN_SOCKET": e.cfg.AdminSocket,
		"ICHNORA_CONFIG": e.cfgPath} {
		t.Setenv(k, v)
	}
	wd, _ := os.Getwd()
	t.Cleanup(func() {
		e.stop()
		os.Chdir(wd)
		os.RemoveAll(root)
	})
	return e
}

func (e *testEnv) start() {
	e.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	e.cancel, e.done = cancel, make(chan error, 1)
	ready := make(chan struct{})
	log := slog.New(slog.NewJSONHandler(e.logs, nil))
	go func() { e.done <- service.Run(ctx, e.cfg, log, ready) }()
	select {
	case <-ready:
	case err := <-e.done:
		cancel()
		e.cancel = nil
		e.t.Fatalf("service failed to start: %v", err)
	case <-time.After(10 * time.Second):
		e.t.Fatal("service did not start")
	}
}

func (e *testEnv) stop() {
	if e.cancel != nil {
		e.cancel()
		if err := <-e.done; err != nil {
			e.t.Errorf("service shutdown: %v", err)
		}
		e.cancel = nil
	}
}

// result is the decoded contract envelope.
type result struct {
	Raw    string
	Code   int
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result"`
	Error  *contract.Error `json:"error"`
}

func (r result) into(t testing.TB, v any) {
	t.Helper()
	if err := json.Unmarshal(r.Result, v); err != nil {
		t.Fatalf("decode result: %v\n%s", err, r.Raw)
	}
}

func (r result) errCode() contract.Code {
	if r.Error == nil {
		return ""
	}
	return r.Error.Code
}

// cli runs the real command line in dir with optional stdin.
func (e *testEnv) cli(dir, stdin string, args ...string) result {
	e.t.Helper()
	if err := os.Chdir(dir); err != nil {
		e.t.Fatal(err)
	}
	var out, errb bytes.Buffer
	code := cli.Run(args, strings.NewReader(stdin), &out, &errb)
	r := result{Raw: strings.TrimSpace(out.String()), Code: code}
	if r.Raw != "" && strings.HasPrefix(r.Raw, "{") {
		if err := json.Unmarshal([]byte(r.Raw), &r); err != nil {
			e.t.Fatalf("CLI output is not valid JSON: %v\n%s", err, r.Raw)
		}
	}
	return r
}

// must fails the test unless the command succeeded.
func (e *testEnv) must(dir, stdin string, args ...string) result {
	e.t.Helper()
	r := e.cli(dir, stdin, args...)
	if r.Code != 0 || !r.OK {
		e.t.Fatalf("ichnora %s failed (exit %d): %s", strings.Join(args, " "), r.Code, r.Raw)
	}
	return r
}

func (e *testEnv) enroll(path string, extra ...string) string {
	e.t.Helper()
	r := e.must(e.root, "", append([]string{"enroll", path}, extra...)...)
	var p struct {
		ID string `json:"id"`
	}
	r.into(e.t, &p)
	return p.ID
}

// testdataAbs is resolved before any test changes directory.
var testdataAbs string

func init() {
	wd, _ := os.Getwd()
	testdataAbs = filepath.Join(wd, "testdata")
}

func capture(t testing.TB, claims ...contract.ClaimInput) string {
	t.Helper()
	data, _ := json.Marshal(contract.CaptureRequest{Claims: claims})
	return string(data)
}

func (e *testEnv) captureIDs(dir string, claims ...contract.ClaimInput) []string {
	e.t.Helper()
	r := e.must(dir, capture(e.t, claims...), "capture")
	var out contract.CaptureResult
	r.into(e.t, &out)
	if !out.Durable || len(out.IDs) != len(claims) {
		e.t.Fatalf("capture not durable: %s", r.Raw)
	}
	return out.IDs
}

func (e *testEnv) search(dir string, args ...string) contract.SearchResult {
	e.t.Helper()
	r := e.must(dir, "", append([]string{"search"}, args...)...)
	var out contract.SearchResult
	r.into(e.t, &out)
	return out
}

func ids(items []contract.Item) []string {
	var out []string
	for _, i := range items {
		out = append(out, i.ID)
	}
	return out
}

func find(items []contract.Item, id string) *contract.Item {
	for i := range items {
		if items[i].ID == id {
			return &items[i]
		}
	}
	return nil
}

func sha(t testing.TB, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(b)
	return hex.EncodeToString(digest[:])
}

// execStoredFixture writes synthetic rows in the persisted service format.
func (e *testEnv) execStoredFixture(statement string, args ...any) {
	e.t.Helper()
	db, err := sql.Open("ichnora_sqlite3", filepath.Join(e.state, service.DatabaseName))
	if err != nil {
		e.t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(statement, args...); err != nil {
		e.t.Fatal(err)
	}
}

func (e *testEnv) seedStoredTurn(project, key, task, text string) (session, event, turn string) {
	e.t.Helper()
	session, event, turn = "ses_"+key, "evt_"+key, "trn_"+key
	e.execStoredFixture(`INSERT INTO sessions (id, harness, native_id, project_id, worktree_id, task_id, first_seen, last_seen)
		SELECT ?, 'claude', ?, p.id, r.worktree_id, nullif(?, ''), '2026-01-01', '2026-01-01'
		FROM projects p JOIN roots r ON r.project_id = p.id AND r.kind = 'primary' WHERE p.id = ?`, session, key, task, project)
	e.execStoredFixture(`INSERT INTO turns (id, session_id, project_id, worktree_id, first_event, last_event, text, digest)
		SELECT ?, id, project_id, worktree_id, ?, ?, ?, ? FROM sessions WHERE id = ?`, turn, event, event, text, key, session)
	e.execStoredFixture(`INSERT INTO events (id, session_id, native_id, id_basis, project_id, worktree_id, turn_id, kind, ingested_at, source, source_digest, adapter_version, text)
		SELECT ?, id, ?, 'native', project_id, worktree_id, ?, 'user', '2026-01-01', 'fixture', ?, 'claude-adapter/1', ?
		FROM sessions WHERE id = ?`, event, key, turn, key, text, session)
	return session, event, turn
}

func (e *testEnv) openStored() *sql.DB {
	e.t.Helper()
	db, err := sql.Open("ichnora_sqlite3", "file:"+filepath.Join(e.state, service.DatabaseName)+"?mode=ro")
	if err != nil {
		e.t.Fatal(err)
	}
	return db
}
