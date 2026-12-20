// Package config loads the host-supplied service configuration. Paths are
// host facts; the reusable binary contains no personal paths.
package config

import (
	"bytes"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/timfewi/ichnora/internal/contract"
)

// Tools names optional evidence executables by absolute path.
type Tools struct {
	Tabula        string `json:"tabula,omitempty"`
	AgentEvidence string `json:"agent_evidence,omitempty"`
	ASTIndex      string `json:"ast_index,omitempty"`
	// ASTRoot is the root declared to the AST service; references outside it
	// are reported as unsupported instead of being passed through.
	ASTRoot string `json:"ast_root,omitempty"`
}

// Limits bounds service resources. Zero values select the documented defaults.
type Limits struct {
	MaxDBBytes        int64 `json:"max_db_bytes,omitempty"`
	CaptureReserve    int64 `json:"capture_reserve_bytes,omitempty"`
	QueueDepth        int   `json:"queue_depth,omitempty"`
	Readers           int   `json:"readers,omitempty"`
	ToolTimeoutMillis int   `json:"tool_timeout_ms,omitempty"`
	ToolOutputBytes   int   `json:"tool_output_bytes,omitempty"`
}

// Config is the service configuration.
type Config struct {
	PruneMissingProjects bool     `json:"prune_missing_projects,omitempty"`
	StateDir             string   `json:"state_dir,omitempty"`
	AgentSocket          string   `json:"agent_socket,omitempty"`
	AdminSocket          string   `json:"admin_socket,omitempty"`
	ReadOnlyWorktree     string   `json:"read_only_worktree,omitempty"`
	WorkspaceRoots       []string `json:"workspace_roots"`
	ExcludedProjects     []string `json:"excluded_projects,omitempty"`
	// EnvironmentDescriptor is an optional host-generated JSON file.
	EnvironmentDescriptor string `json:"environment_descriptor,omitempty"`
	Tools                 Tools  `json:"tools"`
	Limits                Limits `json:"limits"`
}

// Load reads a configuration file strictly. Only the implicit user config
// may be absent. A missing explicit path must never select another service.
func Load(path string) (Config, error) {
	var c Config
	implicit := path == "" && os.Getenv("ICHNORA_CONFIG") == ""
	if path == "" {
		path = DefaultConfigPath()
	}
	data, err := os.ReadFile(path)
	if implicit && errors.Is(err, os.ErrNotExist) {
		return c.WithDefaults()
	}
	if err != nil {
		return c, err
	}
	if err := contract.Decode(bytes.NewReader(data), &c); err != nil {
		return Config{}, errors.New("configuration must be a UTF-8 JSON object with unique, known fields")
	}
	return c.WithDefaults()
}

// WithDefaults fills defaults and validates that every path is absolute.
func (c Config) WithDefaults() (Config, error) {
	if c.StateDir == "" {
		c.StateDir = DefaultStateDir()
	}
	runtime := os.Getenv("XDG_RUNTIME_DIR")
	if c.AgentSocket == "" && runtime != "" {
		c.AgentSocket = filepath.Join(runtime, "ichnora", "agent.sock")
	}
	if c.AdminSocket == "" && runtime != "" {
		c.AdminSocket = filepath.Join(runtime, "ichnora", "admin.sock")
	}
	l := &c.Limits
	if l.MaxDBBytes < 0 || l.CaptureReserve < 0 || l.QueueDepth < 0 || l.Readers < 0 || l.ToolTimeoutMillis < 0 || l.ToolOutputBytes < 0 {
		return c, errors.New("resource limits cannot be negative")
	}
	setDefault(&l.MaxDBBytes, 1<<30)
	setDefault(&l.CaptureReserve, 32<<20)
	setDefault(&l.QueueDepth, 64)
	setDefault(&l.Readers, 4)
	setDefault(&l.ToolTimeoutMillis, 5000)
	setDefault(&l.ToolOutputBytes, 256<<10)
	if l.MaxDBBytes > math.MaxInt64-l.CaptureReserve {
		return c, errors.New("database limit plus capture reserve exceeds the supported byte count")
	}
	if int64(l.ToolTimeoutMillis) > math.MaxInt64/int64(time.Millisecond) {
		return c, errors.New("tool_timeout_ms exceeds the supported duration")
	}
	// The writer allocates the entire channel during startup.
	if l.QueueDepth > 65536 {
		return c, errors.New("queue_depth exceeds 65536 operations")
	}
	for _, p := range []string{c.StateDir, c.AgentSocket, c.AdminSocket, c.ReadOnlyWorktree, c.EnvironmentDescriptor,
		c.Tools.Tabula, c.Tools.AgentEvidence, c.Tools.ASTIndex, c.Tools.ASTRoot} {
		if p != "" && (!filepath.IsAbs(p) || strings.ContainsRune(p, 0)) {
			return c, errors.New("configuration paths must be absolute")
		}
	}
	for _, paths := range [][]string{c.WorkspaceRoots, c.ExcludedProjects} {
		for _, p := range paths {
			if !filepath.IsAbs(p) || strings.ContainsRune(p, 0) {
				return c, errors.New("workspace_roots and excluded_projects must contain absolute paths")
			}
		}
	}
	if c.AgentSocket == "" || c.AdminSocket == "" {
		return c, errors.New("agent_socket and admin_socket are required when XDG_RUNTIME_DIR is unset")
	}
	if filepath.Clean(c.AgentSocket) == filepath.Clean(c.AdminSocket) {
		return c, errors.New("agent_socket and admin_socket must be distinct")
	}
	if c.ReadOnlyWorktree != "" && (c.PruneMissingProjects || c.Tools != (Tools{})) {
		return c, errors.New("read_only_worktree cannot use missing-project pruning or evidence tools")
	}
	return c, nil
}

func setDefault[T int | int64](v *T, d T) {
	if *v == 0 {
		*v = d
	}
}

// DefaultStateDir is $XDG_STATE_HOME/ichnora, else ~/.local/state/ichnora.
func DefaultStateDir() string {
	if s := os.Getenv("XDG_STATE_HOME"); filepath.IsAbs(s) {
		return filepath.Join(s, "ichnora")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "ichnora")
}

// DefaultConfigPath is $ICHNORA_CONFIG, else $XDG_CONFIG_HOME/ichnora/config.json.
func DefaultConfigPath() string {
	if p := os.Getenv("ICHNORA_CONFIG"); p != "" {
		return p
	}
	if s := os.Getenv("XDG_CONFIG_HOME"); filepath.IsAbs(s) {
		return filepath.Join(s, "ichnora", "config.json")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "ichnora", "config.json")
}
