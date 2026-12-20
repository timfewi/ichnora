package evidence

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/timfewi/ichnora/internal/config"
)

func TestAdapterAvailability(t *testing.T) {
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		tools                 config.Tools
		configured, available bool
	}{
		{config.Tools{}, false, false},
		{config.Tools{ASTIndex: dir, ASTRoot: dir}, true, false},
		{config.Tools{ASTIndex: exe}, true, false},
		{config.Tools{ASTRoot: dir}, true, false},
		{config.Tools{ASTIndex: exe, ASTRoot: filepath.Join(dir, "absent")}, true, false},
		{config.Tools{ASTIndex: exe, ASTRoot: dir}, true, true},
	} {
		tools := New(tc.tools, time.Second, 1024)
		if tools.Configured("ast-index") != tc.configured || tools.Available("ast-index") != tc.available {
			t.Errorf("configuration %+v: configured=%t available=%t", tc.tools, tools.Configured("ast-index"), tools.Available("ast-index"))
		}
	}
}

func TestAdapterWithInheritedOutput(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	// A wrapper exits after printing JSON, but its background process
	// still owns the output pipe. A successful exit cannot seal the reply.
	bin := filepath.Join(t.TempDir(), "tabula")
	if err := os.WriteFile(bin, []byte("#!"+sh+"\nsleep 2 &\nprintf '{}'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	tools := New(config.Tools{Tabula: bin}, 75*time.Millisecond, 1024)
	if got := tools.TabulaContext(ctx, t.TempDir(), nil, 1024); got.Status != Timeout || got.Output != nil || ctx.Err() != nil {
		t.Fatalf("unclosed adapter response: %+v, outer deadline: %v", got, ctx.Err())
	}
}
