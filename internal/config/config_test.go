package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadRejectsRetiredFieldsAndTrailingData(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	valid := `{"agent_socket":"/tmp/agent.sock","admin_socket":"/tmp/admin.sock"}`
	tests := []struct {
		name    string
		input   string
		wantErr bool
	}{
		{name: "whitespace", input: valid + " \n\t"},
		{name: "null", input: "null", wantErr: true},
		{name: "repeated roots", input: `{"workspace_roots":[],"Workspace_Roots":["/tmp"]}`, wantErr: true},
		{name: "escaped setting", input: `{"tools":{"tabula":"/a","\u0074abula":"/b"}}`, wantErr: true},
		{name: "invalid encoding", input: "{\"state_dir\":\"/\xff\"}", wantErr: true},
		{name: "empty root", input: `{"workspace_roots":[""]}`, wantErr: true},
		{name: "null byte", input: `{"state_dir":"/state\u0000"}`, wantErr: true},
		{name: "one socket", input: `{"admin_socket":"/tmp/./agent.sock","agent_socket":"/tmp/agent.sock"}`, wantErr: true},
		{name: "negative limit", input: `{"limits":{"max_db_bytes":-1}}`, wantErr: true},
		{name: "storage overflow", input: `{"limits":{"max_db_bytes":9223372036854775807}}`, wantErr: true},
		{name: "timeout overflow", input: `{"limits":{"tool_timeout_ms":9223372036855}}`, wantErr: true},
		{name: "unbounded allocation", input: `{"limits":{"queue_depth":9223372036854775807}}`, wantErr: true},
		{name: "valid limits", input: `{"limits":{"queue_depth":65536,"max_db_bytes":9223372036854775806,"capture_reserve_bytes":1}}`},
		{name: "second value", input: valid + ` {}`, wantErr: true},
		{name: "trailing garbage", input: valid + " trailing", wantErr: true},
		{name: "retired session sources", input: `{"admin_socket":"/a.sock","agent_socket":"/b.sock","session_sources":{}}`, wantErr: true},
		{name: "retired ingestion limit", input: `{"admin_socket":"/a.sock","agent_socket":"/b.sock","limits":{"line_bytes":1}}`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(path, []byte(tt.input), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := Load(path)
			if (err != nil) != tt.wantErr {
				t.Fatalf("Load error = %v, wantErr %t", err, tt.wantErr)
			}
		})
	}
}

func TestMissingConfiguration(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("ICHNORA_CONFIG", "")
	if cfg, err := Load(""); err != nil || len(cfg.WorkspaceRoots) != 0 || cfg.Limits.QueueDepth != 64 {
		t.Fatalf("implicit defaults: %+v, %v", cfg, err)
	}
	missing := filepath.Join(dir, "missing.json")
	if _, err := Load(missing); !os.IsNotExist(err) {
		t.Fatalf("missing explicit configuration: %v", err)
	}
	t.Setenv("ICHNORA_CONFIG", missing)
	if _, err := Load(""); !os.IsNotExist(err) {
		t.Fatalf("missing environment configuration: %v", err)
	}
}
