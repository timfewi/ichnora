package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/timfewi/ichnora/internal/contract"
)

func testSocket(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "ich-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, "test.sock")
}

func TestResponseMatchesRequest(t *testing.T) {
	const valid = `{"contract":"ichnora/2","ok":true,"op":"status","result":{},"future":1}`
	for _, tt := range []struct {
		name   string
		status int
		body   string
		want   contract.Code
	}{
		{"additive", 200, valid, ""},
		{"busy", 503, `{"contract":"ichnora/2","ok":false,"op":"status","error":{"code":"busy","message":"busy"}}`, contract.CodeBusy},
		{"wrong contract", 200, strings.Replace(valid, "ichnora/2", "ichnora/1", 1), contract.CodeInternal},
		{"wrong operation", 200, strings.Replace(valid, "status", "capture", 1), contract.CodeInternal},
		{"no result", 200, `{"contract":"ichnora/2","ok":true,"op":"status"}`, contract.CodeInternal},
		{"null result", 200, strings.Replace(valid, "{}", "null", 1), contract.CodeInternal},
		{"duplicate flag", 200, strings.Replace(valid, `"ok":true`, `"OK":false,"ok":true`, 1), contract.CodeInternal},
		{"conflicting error", 200, strings.Replace(valid, `"future":1`, `"error":{"code":"busy"}`, 1), contract.CodeInternal},
		{"failed HTTP status", 500, valid, contract.CodeInternal},
		{"redirect", 307, valid, contract.CodeInternal},
		{"oversized valid prefix", 200, valid + strings.Repeat(" ", maxResponse-len(valid)) + "x", contract.CodeInternal},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := testSocket(t)
			ln, err := net.Listen("unix", path)
			if err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			srv := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) > 1 {
					t.Error("operation was retried without consent")
					return
				}
				if tt.status == 307 {
					w.Header().Set("Location", "/v2/retry")
				}
				w.WriteHeader(tt.status)
				fmt.Fprint(w, tt.body)
			})}
			go srv.Serve(ln)
			defer srv.Close()
			out, issue := (Client{Socket: path}).Call(t.Context(), "status", struct{}{})
			if tt.want == "" {
				if issue != nil || string(out) != valid {
					t.Fatalf("valid response: %q, %v", out, issue)
				}
			} else if issue == nil || issue.Code != tt.want || (tt.want == contract.CodeInternal && len(out) != 0) {
				t.Fatalf("got %d response bytes and %v, want %s", len(out), issue, tt.want)
			}
		})
	}
}

func TestListenReplacesOnlyRefusedStreamSockets(t *testing.T) {
	path := testSocket(t)
	active, err := net.ListenPacket("unixgram", path)
	if err != nil {
		t.Fatal(err)
	}
	defer active.Close()
	if ln, err := Listen(path, false); err == nil {
		ln.Close()
		t.Fatal("inconclusive stream probe removed a live socket")
	}
	if _, err := os.Lstat(path); err != nil {
		t.Fatal(err)
	}
	if err := active.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	stale, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	stale.SetUnlinkOnClose(false)
	if err := stale.Close(); err != nil {
		t.Fatal(err)
	}
	ln, err := Listen(path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if second, err := Listen(path, false); err == nil {
		second.Close()
		t.Fatal("live listener was replaced")
	}
}

func TestShutdownBeforeServe(t *testing.T) {
	s := New(nil, slog.Default())
	ln, err := Listen(testSocket(t), false)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	s.Shutdown(t.Context())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ln, nil, nil, false) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("late listener survived shutdown")
	}
	if _, err := os.Stat(ln.Addr().String()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("late listener leaked its socket: %v", err)
	}
}

func TestShutdownInterruptsPartialRequest(t *testing.T) {
	s := New(nil, slog.Default())
	ln, err := Listen(testSocket(t), false)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	done := make(chan error, 1)
	go func() { done <- s.Serve(ln, []contract.Role{contract.RoleReader}, nil, false) }()
	conn, err := net.Dial("unix", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := fmt.Fprint(conn, "POST /v2/status HTTP/1.1\r\nHost: local\r\nContent-Length: 2\r\n\r\n{"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for len(s.sem) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("request never reached the handler")
		}
		time.Sleep(time.Millisecond)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.Shutdown(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("shutdown cause: %v", err)
	}
	if len(s.sem) != 0 {
		t.Error("handler outlived shutdown")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
