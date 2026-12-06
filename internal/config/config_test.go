package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadRejectsRetiredFieldsAndTrailingData(t *testing.T) {
	valid := `{"agent_socket":"/tmp/agent.sock","admin_socket":"/tmp/admin.sock"}`
	tests := []struct {
		name    string
		input   string
		wantErr bool
	}{
		{name: "whitespace", input: valid + " \n\t"},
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
