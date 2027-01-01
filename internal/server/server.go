// Package server exposes the core as bounded HTTP/JSON over Unix sockets and
// provides the matching client. There is no TCP listener.
package server

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/core"
)

const (
	maxBody     = 1 << 20
	maxInFlight = 32
	// Long waits must leave room for the operations that complete them.
	maxJobRequests = maxInFlight - 4
	opTimeout      = 20 * time.Second
	// RoleHeader lets a client narrow, never widen, its socket's roles.
	RoleHeader = "X-Ichnora-Role"
	// AuthorHeader names the client that writes. It is a self-reported label.
	AuthorHeader = "X-Ichnora-Author"
)

type peerKey struct{}

type peer struct {
	openWrapper func() core.Wrapper
	uid         int
	cwd         func() string
}

// Server serves one core on several sockets with per-socket roles.
type Server struct {
	core     *core.Core
	log      *slog.Logger
	mu       sync.Mutex
	stopping bool
	handlers sync.WaitGroup
	servers  []*http.Server
	sem      chan struct{}
	jobSlots chan struct{}
}

// New creates a server.
func New(c *core.Core, log *slog.Logger) *Server {
	if log == nil {
		log = slog.Default()
	}
	return &Server{
		core: c, log: log,
		sem:      make(chan struct{}, maxInFlight),
		jobSlots: make(chan struct{}, maxJobRequests),
	}
}

// Listen creates a private Unix socket, replacing only a stale socket file.
func Listen(path string, privateDir bool) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if privateDir {
		if err := checkSocketDir(filepath.Dir(path)); err != nil {
			return nil, err
		}
	}
	if st, err := os.Lstat(path); err == nil {
		if st.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("socket path exists and is not a socket")
		}
		c, err := net.DialTimeout("unix", path, time.Second)
		if err == nil {
			c.Close()
			return nil, errors.New("another service is listening on the socket")
		}
		// A timeout, permissions error or incompatible socket type is
		// inconclusive. Never unlink the endpoint on that basis.
		if !errors.Is(err, syscall.ECONNREFUSED) {
			return nil, err
		}
		current, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if !os.SameFile(st, current) {
			return nil, errors.New("socket path changed during the stale check")
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	mask := syscall.Umask(0o077)
	ln, err := net.Listen("unix", path)
	syscall.Umask(mask)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

// Serve handles requests on ln with the given roles until Shutdown.
func (s *Server) Serve(ln net.Listener, roles []contract.Role, binding *WorktreeBinding, prototype bool) error {
	granted := map[contract.Role]bool{}
	for _, r := range roles {
		granted[r] = true
	}
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s.handle(w, r, granted, binding, prototype)
		}),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      opTimeout + 10*time.Second,
		MaxHeaderBytes:    16 << 10,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			return context.WithValue(ctx, peerKey{}, peerOf(c))
		},
		ErrorLog: slog.NewLogLogger(s.log.Handler(), slog.LevelWarn),
	}
	s.mu.Lock()
	if s.stopping {
		s.mu.Unlock()
		return ln.Close()
	}
	s.servers = append(s.servers, srv)
	s.mu.Unlock()
	err := srv.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Shutdown stops admission on both sockets together. On timeout, close
// connections to interrupt reads and cancel requests. The store and any
// worktree binding must remain open until all admitted handlers have left.
func (s *Server) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	s.stopping = true
	servers := append([]*http.Server(nil), s.servers...)
	s.mu.Unlock()
	done := make(chan error, len(servers))
	for _, srv := range servers {
		go func() {
			err := srv.Shutdown(ctx)
			if err != nil {
				err = errors.Join(err, srv.Close())
			}
			done <- err
		}()
	}
	var result error
	for range servers {
		result = errors.Join(result, <-done)
	}
	s.handlers.Wait()
	return result
}

// requested reports whether a comma-separated role list includes role. An
// empty list asks for every role of the socket.
func requested(list string, role contract.Role) bool {
	if list == "" {
		return true
	}
	for name := range strings.SplitSeq(list, ",") {
		if contract.Role(strings.TrimSpace(name)) == role {
			return true
		}
	}
	return false
}

// callerFor derives roles and the verified working directory of the peer.
func callerFor(r *http.Request, granted map[contract.Role]bool) (core.Caller, bool) {
	p, _ := r.Context().Value(peerKey{}).(peer)
	if p.cwd == nil || p.uid != os.Getuid() {
		return core.Caller{}, false
	}
	roles := map[contract.Role]bool{}
	for role, ok := range granted {
		if ok && requested(r.Header.Get(RoleHeader), role) {
			roles[role] = true
		}
	}
	cwd := p.cwd()
	return core.Caller{Roles: roles, Cwd: cwd, OpenWrapper: p.openWrapper, Author: contract.Author(r.Header.Get(AuthorHeader))}, true
}

func (s *Server) handle(w http.ResponseWriter, r *http.Request, granted map[contract.Role]bool, binding *WorktreeBinding, prototype bool) {
	op := strings.TrimPrefix(r.URL.Path, "/v2/")
	w.Header().Set("Content-Type", "application/json")
	fail := func(status int, e *contract.Error) {
		w.WriteHeader(status)
		_, _ = w.Write(contract.EncodeError(op, e))
	}
	s.mu.Lock()
	if s.stopping {
		s.mu.Unlock()
		fail(http.StatusServiceUnavailable, contract.Errf(contract.CodeBusy, "service is stopping"))
		return
	}
	s.handlers.Add(1)
	s.mu.Unlock()
	defer s.handlers.Done()
	if r.Method != http.MethodPost || !strings.HasPrefix(r.URL.Path, "/v2/") || len(op) > 32 {
		fail(http.StatusNotFound, contract.Errf(contract.CodeInvalid, "unknown operation"))
		return
	}
	caller, ok := callerFor(r, granted)
	if !ok {
		fail(http.StatusForbidden, contract.Errf(contract.CodeForbidden, "peer credentials are missing or belong to another user"))
		return
	}
	if prototype && !prototypeOperation(op, granted[contract.RoleAdmin]) {
		fail(http.StatusForbidden, contract.Errf(contract.CodeForbidden, "operation is outside the read-only prototype"))
		return
	}
	if binding != nil {
		if !binding.matches(caller.Cwd) {
			fail(http.StatusForbidden, contract.Errf(contract.CodeOutOfScope, "the caller is not inside the bound enrolled worktree"))
			return
		}
		caller.BoundRoot = binding.root
	}
	if op == "jobs" {
		select {
		case s.jobSlots <- struct{}{}:
			defer func() { <-s.jobSlots }()
		default:
			fail(http.StatusServiceUnavailable, contract.Errf(contract.CodeBusy, "too many job requests in flight, retry later"))
			return
		}
	}
	if !s.admit(r.Context(), op) {
		fail(http.StatusServiceUnavailable, contract.Errf(contract.CodeBusy, "too many requests in flight; retry later"))
		return
	}
	defer func() { <-s.sem }()
	ctx, cancel := context.WithTimeout(r.Context(), opTimeout)
	defer cancel()
	body := http.MaxBytesReader(w, r.Body, maxBody)
	out, perr := Dispatch(ctx, s.core, caller, op, body)
	if perr != nil {
		fail(http.StatusOK, perr)
		return
	}
	_, _ = w.Write(out)
}

// A burst of simultaneous completions can briefly fill every remaining
// slot. Only jobs already counted against jobSlots may queue behind them.
// Other operations keep their existing fail-fast admission policy.
func (s *Server) admit(ctx context.Context, op string) bool {
	select {
	case s.sem <- struct{}{}:
		return true
	default:
	}
	if op != "jobs" {
		return false
	}
	select {
	case s.sem <- struct{}{}:
		return true
	case <-ctx.Done():
	case <-time.After(200 * time.Millisecond):
	}
	return false
}

func prototypeOperation(op string, admin bool) bool {
	switch op {
	case "status", "context", "search", "read", "evidence", "resume", "recover":
		return true
	case "enroll", "withdraw", "projects", "capture":
		return admin
	default:
		return false
	}
}

// Dispatch decodes one request, runs the operation and encodes the bounded
// response. It is shared by the socket server and in-process tests.
func Dispatch(ctx context.Context, c *core.Core, caller core.Caller, op string, body io.Reader) ([]byte, *contract.Error) {
	switch op {
	case "track":
		return dispatchUnbounded(ctx, c, caller, op, body, c.Track)
	case "jobs":
		return dispatchBounded(ctx, c, caller, op, body, c.Jobs)
	case "sim":
		return dispatchBounded(ctx, c, caller, op, body, c.Sim)
	case "context":
		return dispatchBounded(ctx, c, caller, op, body, c.Context)
	case "search":
		return dispatchBounded(ctx, c, caller, op, body, c.Search)
	case "read":
		return dispatchBounded(ctx, c, caller, op, body, c.Read)
	case "changes":
		return dispatchBounded(ctx, c, caller, op, body, c.Changes)
	case "timeline":
		return dispatchBounded(ctx, c, caller, op, body, c.Timeline)
	case "evidence":
		return dispatchBounded(ctx, c, caller, op, body, c.Evidence)
	case "resume":
		return dispatchBounded(ctx, c, caller, op, body, c.Resume)
	case "handoff_compare":
		return dispatchBounded(ctx, c, caller, op, body, c.CompareHandoff)
	case "recover":
		return dispatchBounded(ctx, c, caller, op, body, c.Recover)
	case "status":
		return dispatchBounded(ctx, c, caller, op, body, c.Status)
	case "capture":
		return dispatchUnbounded(ctx, c, caller, op, body, c.Capture)
	case "update":
		return dispatchUnbounded(ctx, c, caller, op, body, c.Update)
	case "task":
		return dispatchBounded(ctx, c, caller, op, body, c.TaskOperation)
	}
	admin := map[string]func(contract.AdminRequest) (any, error){
		"enroll":            func(r contract.AdminRequest) (any, error) { return c.Enroll(ctx, caller, r) },
		"withdraw":          func(r contract.AdminRequest) (any, error) { return c.Withdraw(ctx, caller, r) },
		"projects":          func(contract.AdminRequest) (any, error) { return c.Projects(ctx, caller) },
		"cleanup_status":    func(contract.AdminRequest) (any, error) { return c.CleanupStatus(ctx, caller) },
		"cleanup_pause":     func(contract.AdminRequest) (any, error) { return c.SetCleanupPaused(ctx, caller, true) },
		"cleanup_resume":    func(contract.AdminRequest) (any, error) { return c.SetCleanupPaused(ctx, caller, false) },
		"relocate_preview":  func(r contract.AdminRequest) (any, error) { return c.RelocatePreview(ctx, caller, r) },
		"relocate_apply":    func(r contract.AdminRequest) (any, error) { return c.RelocateApply(ctx, caller, r) },
		"discover":          func(contract.AdminRequest) (any, error) { return c.Discover(ctx, caller) },
		"policy":            func(r contract.AdminRequest) (any, error) { return c.Policy(ctx, caller, r) },
		"spaces":            func(contract.AdminRequest) (any, error) { return c.Spaces(ctx, caller) },
		"space_add":         func(r contract.AdminRequest) (any, error) { return c.AddSpace(ctx, caller, r) },
		"space_remove":      func(r contract.AdminRequest) (any, error) { return c.RemoveSpace(ctx, caller, r) },
		"share":             func(r contract.AdminRequest) (any, error) { return c.ShareClaim(ctx, caller, r) },
		"revoke":            func(r contract.AdminRequest) (any, error) { return c.Revoke(ctx, caller, r) },
		"retention_preview": func(r contract.AdminRequest) (any, error) { return c.RetentionPreview(ctx, caller, r) },
		"retention_apply":   func(r contract.AdminRequest) (any, error) { return c.RetentionApply(ctx, caller, r) },
		"backup":            func(r contract.AdminRequest) (any, error) { return c.Backup(ctx, caller, r) },
		"environment":       func(contract.AdminRequest) (any, error) { return c.EnvironmentStatus(ctx, caller) },
	}
	fn, ok := admin[op]
	if !ok {
		return nil, contract.Errf(contract.CodeInvalid, "unknown operation")
	}
	return dispatchUnbounded(ctx, c, caller, op, body, func(_ context.Context, _ core.Caller, req contract.AdminRequest) (any, error) {
		return fn(req)
	})
}

func dispatchBounded[Request, Response any](ctx context.Context, c *core.Core, caller core.Caller, op string, body io.Reader,
	run func(context.Context, core.Caller, Request) (Response, int, error),
) ([]byte, *contract.Error) {
	var req Request
	if err := contract.Decode(body, &req); err != nil {
		return nil, c.AsProtocolError(op, err)
	}
	res, budget, err := run(ctx, caller, req)
	if err != nil {
		return nil, c.AsProtocolError(op, err)
	}
	return encode(op, res, budget, c)
}

func dispatchUnbounded[Request, Response any](ctx context.Context, c *core.Core, caller core.Caller, op string, body io.Reader,
	run func(context.Context, core.Caller, Request) (Response, error),
) ([]byte, *contract.Error) {
	return dispatchBounded(ctx, c, caller, op, body, func(ctx context.Context, caller core.Caller, req Request) (Response, int, error) {
		res, err := run(ctx, caller, req)
		return res, contract.MaxSocketResponse, err
	})
}

func encode(op string, res any, budget int, c *core.Core) ([]byte, *contract.Error) {
	if op == "projects" {
		budget = contract.MaxSocketResponse
	}
	out, err := contract.Encode(op, res, budget)
	if err != nil {
		return nil, c.AsProtocolError(op, err)
	}
	return out, nil
}
