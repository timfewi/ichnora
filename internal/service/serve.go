//go:build (linux && !android) || (darwin && !ios)

// Package service owns the database, sockets and offline restoration.
package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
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

// Serve runs the configured service until a termination signal arrives.
func Serve(configPath string, stderr io.Writer) int {
	log := slog.New(slog.NewJSONHandler(stderr, nil))
	cfg, err := config.Load(configPath)
	if err != nil {
		log.Error("configuration rejected", "reason", err.Error())
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if err := Run(ctx, cfg, log, nil); err != nil {
		log.Error("service stopped", "reason", err.Error())
		return 1
	}
	return 0
}

// Run owns the state lock, database and sockets until ctx ends.
// ready, if set, is closed once both sockets accept connections.
func Run(ctx context.Context, cfg config.Config, log *slog.Logger, ready chan<- struct{}) (result error) {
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
	st, err := store.Open(ctx, filepath.Join(cfg.StateDir, DatabaseName), store.Options{Readers: cfg.Limits.Readers, QueueDepth: cfg.Limits.QueueDepth})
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
