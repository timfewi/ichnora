//go:build (linux && !android) || (darwin && !ios)

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/timfewi/ichnora/internal/config"
	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/core"
	"github.com/timfewi/ichnora/internal/policy"
	"github.com/timfewi/ichnora/internal/server"
	"github.com/timfewi/ichnora/internal/store"
)

const dbName = "ichnora.db"

// prepareState creates the private state directory and takes its exclusive
// lock, shared by the service and offline maintenance. The returned path is
// the canonical directory that was validated and locked.
func prepareState(cfg config.Config) (string, *os.File, error) {
	dir := filepath.Clean(cfg.StateDir)
	if !filepath.IsAbs(dir) {
		return "", nil, errors.New("state directory must be absolute")
	}
	if policy.Within("/nix/store", dir) {
		return "", nil, errors.New("state directory must be outside the Nix store")
	}
	for _, w := range cfg.WorkspaceRoots {
		w = filepath.Clean(w)
		if policy.Within(w, dir) || policy.Within(dir, w) {
			return "", nil, errors.New("state directory must be outside the workspace roots")
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, err
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", nil, err
	}
	if policy.Within("/nix/store", resolved) {
		return "", nil, errors.New("state directory must be outside the Nix store")
	}
	for _, w := range cfg.WorkspaceRoots {
		if canonical, err := filepath.EvalSymlinks(w); err == nil {
			w = canonical
		} else {
			w = filepath.Clean(w)
		}
		if policy.Within(w, resolved) || policy.Within(resolved, w) {
			return "", nil, errors.New("state directory must be outside the workspace roots")
		}
	}
	if err := os.Chmod(resolved, 0o700); err != nil {
		return "", nil, err
	}
	lock, err := os.OpenFile(filepath.Join(resolved, "lock"), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return "", nil, err
	}
	st, err := lock.Stat()
	if err != nil || !st.Mode().IsRegular() {
		lock.Close()
		return "", nil, errors.New("state lock is not a regular file")
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return "", nil, errors.New("the state directory is locked by a running service or maintenance command")
		}
		return "", nil, fmt.Errorf("cannot lock the state directory: %w", err)
	}
	return resolved, lock, nil
}

func serve(configPath string, stderr io.Writer) int {
	log := slog.New(slog.NewJSONHandler(stderr, nil))
	cfg, err := config.Load(configPath)
	if err != nil {
		log.Error("configuration rejected", "reason", err.Error())
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if err := runService(ctx, cfg, log, nil); err != nil {
		log.Error("service stopped", "reason", err.Error())
		return 1
	}
	return 0
}

// runService owns the state lock, database and sockets until ctx ends.
// ready, if set, is closed once both sockets accept connections.
func runService(ctx context.Context, cfg config.Config, log *slog.Logger, ready chan<- struct{}) (result error) {
	prototype := cfg.ReadOnlyWorktree != ""
	if runtime.GOOS == "darwin" && !prototype {
		return errors.New("macOS requires read_only_worktree in the service configuration")
	}
	stateDir, lock, err := prepareState(cfg)
	if err != nil {
		return err
	}
	defer lock.Close()
	cfg.StateDir = stateDir
	var binding *server.WorktreeBinding
	agentRoles := []contract.Role{contract.RoleReader, contract.RoleCapture}
	if prototype {
		pol := policy.New(cfg.WorkspaceRoots, cfg.StateDir, cfg.ExcludedProjects...)
		binding, err = server.BindWorktree(pol, cfg.ReadOnlyWorktree)
		if err != nil {
			return err
		}
		defer binding.Close()
		agentRoles = []contract.Role{contract.RoleReader}
	}
	if err := checkRestoreState(cfg.StateDir); err != nil {
		return err
	}
	st, err := store.Open(ctx, filepath.Join(cfg.StateDir, dbName), store.Options{Readers: cfg.Limits.Readers, QueueDepth: cfg.Limits.QueueDepth})
	if err != nil {
		return fmt.Errorf("database unavailable: %w", err)
	}
	defer func() { result = errors.Join(result, st.Close()) }()
	secret, err := core.LoadSecret(cfg.StateDir)
	if err != nil {
		return errors.New("state secret unavailable")
	}
	c := core.New(st, cfg, secret, log)
	defer c.CloseWrappers()
	scan := func(ctx context.Context) {
		quarantined, err := c.QuarantineMissing(ctx)
		if err != nil {
			log.Warn("missing-root scan failed", "error_type", fmt.Sprintf("%T", err))
		}
		if quarantined > 0 {
			log.Info("quarantined missing projects", "count", quarantined)
		}
	}
	srv := server.New(c, log)
	errs := make(chan error, 2)
	agent, err := server.Listen(cfg.AgentSocket, true)
	if err != nil {
		return fmt.Errorf("agent socket unavailable: %w", err)
	}
	defer agent.Close()
	admin, err := server.Listen(cfg.AdminSocket, true)
	if err != nil {
		return fmt.Errorf("admin socket unavailable: %w", err)
	}
	defer admin.Close()
	if err := c.ObserveRoots(ctx); err != nil {
		log.Warn("checkout identities not recorded", "error_type", fmt.Sprintf("%T", err))
	}
	scan(ctx)
	if ctx.Err() != nil {
		return nil
	}
	go func() { errs <- srv.Serve(agent, agentRoles, binding, prototype) }()
	go func() {
		roles := []contract.Role{contract.RoleReader, contract.RoleCapture, contract.RoleAdmin}
		errs <- srv.Serve(admin, roles, nil, prototype)
	}()
	log.Info("serving", "version", contract.ReleaseVersion, "contract", contract.Version, "sqlite", st.SQLiteVersion(ctx),
		"agent_socket", cfg.AgentSocket, "admin_socket", cfg.AdminSocket)
	if ready != nil {
		close(ready)
	}
	remaining := 2
	maintenance, stopMaintenance := context.WithCancel(ctx)
	maintained := make(chan struct{})
	go func() {
		defer close(maintained)
		c.MaintainRoots(maintenance, time.Minute, scan)
	}()
	// The scan uses the store, which closes after this function returns.
	defer func() { stopMaintenance(); <-maintained }()
	select {
	case <-ctx.Done():
	case err := <-errs:
		result = err
		remaining--
	}
	// Allow bounded long polls and writes to finish before forced closure.
	shutdown, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	result = errors.Join(result, srv.Shutdown(shutdown))
	for range remaining {
		result = errors.Join(result, <-errs)
	}
	return result
}
