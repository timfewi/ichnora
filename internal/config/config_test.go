package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadRejectsTrailingData(t *testing.T) {
	valid := `{"agent_socket":"/tmp/agent.sock","admin_socket":"/tmp/admin.sock"}`
	tests := []struct {
		name    string
		input   string
		wantErr bool
	}{
		{name: "whitespace", input: valid + " \n\t"},
		{name: "second value", input: valid + ` {}`, wantErr: true},
		{name: "trailing garbage", input: valid + " trailing", wantErr: true},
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
