package server

import (
	"net"
	"os"
	"os/exec"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func TestVerifiedCWDChecksBothSidesOfLookup(t *testing.T) {
	checks := 0
	got := verifiedCWD(os.Getpid(), func() bool {
		checks++
		return checks == 1
	})
	if got != "" || checks != 2 {
		t.Fatalf("accepted a path across an identity change: %q, checks %d", got, checks)
	}
}

type failedPeerControl struct {
	syscall.RawConn
	err error
}

func (c failedPeerControl) Control(func(uintptr)) error { return c.err }

func TestPeerDirectoryFallback(t *testing.T) {
	pid := os.Getpid()
	start := processStart(pid)
	want, err := os.Readlink("/proc/self/cwd")
	if err != nil || start == "" {
		t.Fatalf("cannot inspect test process: %v", err)
	}
	for _, tc := range []struct {
		err   error
		start string
		want  string
	}{
		{unix.ENOPROTOOPT, start, want},
		{unix.ENOPROTOOPT, "", ""},
		{unix.ENOPROTOOPT, "changed", ""},
		{unix.EMFILE, start, ""},
		{unix.ESRCH, start, ""},
		{unix.EPERM, start, ""},
	} {
		got := peerDirectory(failedPeerControl{err: tc.err}, pid, tc.start)
		if got != tc.want {
			t.Errorf("error %v, start %q: got %q, want %q", tc.err, tc.start, got, tc.want)
		}
	}
}

// A socket lookup error cannot be treated as an unsupported kernel.
func TestClosedConnectionHasNoDirectory(t *testing.T) {
	path := testSocket(t)
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	client, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	conn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	p := peerOf(conn)
	want, err := os.Readlink("/proc/self/cwd")
	if err != nil || p.cwd == nil || p.cwd() != want {
		t.Fatalf("live caller missing: %v", err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if got := p.cwd(); got != "" {
		t.Fatalf("closed connection retained %q", got)
	}
}

func TestPeerProcessPoll(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "cat")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		stdin.Close()
		if cmd.ProcessState == nil {
			cmd.Wait()
		}
	}()
	fd, err := unix.PidfdOpen(cmd.Process.Pid, 0)
	if err == unix.ENOSYS || err == unix.EPERM {
		t.Skip("pidfd_open unavailable")
	}
	if err != nil {
		t.Fatal(err)
	}
	p := peerProcess(fd)
	defer p.Close()
	if !p.alive() || p.Exited() {
		t.Fatal("live peer misclassified")
	}
	stdin.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if p.alive() || !p.Exited() {
		t.Fatal("exited peer misclassified")
	}
	invalid := peerProcess(1<<31 - 1)
	if invalid.alive() || invalid.Exited() {
		t.Fatal("invalid descriptor proved liveness or exit")
	}
}
