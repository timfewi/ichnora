package server

import (
	"bytes"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"

	"github.com/timfewi/ichnora/internal/core"
	"golang.org/x/sys/unix"
)

func peerOf(c net.Conn) peer {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return peer{}
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return peer{}
	}
	var cred *syscall.Ucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil || credErr != nil {
		return peer{}
	}
	pid := int(cred.Pid)
	start := processStart(pid)
	return peer{
		uid:         int(cred.Uid),
		openWrapper: func() core.Wrapper { return openPeerProcess(raw) },
		cwd: func() string {
			return peerDirectory(raw, pid, start)
		},
	}
}

// Field 22 follows the parenthesized command (which can itself contain ')').
func processStart(pid int) string {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return ""
	}
	end := bytes.LastIndexByte(data, ')')
	if end < 0 || end+2 >= len(data) {
		return ""
	}
	fields := strings.Fields(string(data[end+2:]))
	if len(fields) <= 19 {
		return ""
	}
	return fields[19]
}

// A pidfd from the socket identifies the original peer even if the numeric
// PID has been reused. Only kernels without this option use start times alone.
func peerDirectory(raw syscall.RawConn, pid int, start string) string {
	if start == "" || pid <= 0 {
		return ""
	}
	p, err := socketPeerProcess(raw)
	switch err {
	case nil:
		defer p.Close()
		if processStart(pid) != start {
			return ""
		}
		return verifiedCWD(pid, p.alive)
	case unix.ENOPROTOOPT:
		return verifiedCWD(pid, func() bool { return processStart(pid) == start })
	default:
		return ""
	}
}

// Do not use the path if the peer disappeared during the numeric PID lookup.
func verifiedCWD(pid int, valid func() bool) string {
	if !valid() {
		return ""
	}
	cwd, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/cwd")
	if err != nil || !valid() {
		return ""
	}
	return cwd
}

func socketPeerProcess(raw syscall.RawConn) (peerProcess, error) {
	var pidfd int
	var err error
	if controlErr := raw.Control(func(fd uintptr) {
		pidfd, err = unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_PEERPIDFD)
	}); controlErr != nil {
		return -1, controlErr
	}
	if err != nil {
		return -1, err
	}
	if pidfd < 0 {
		return -1, unix.EBADF
	}
	return peerProcess(pidfd), nil
}

// Wrapper tracking is optional. Its lease still works without a pidfd.
func openPeerProcess(raw syscall.RawConn) core.Wrapper {
	p, err := socketPeerProcess(raw)
	if err != nil {
		return nil
	}
	return p
}

type peerProcess int

func (p peerProcess) poll() (int16, error) {
	fds := []unix.PollFd{{Fd: int32(p), Events: unix.POLLIN}}
	for {
		_, err := unix.Poll(fds, 0)
		if err != unix.EINTR {
			return fds[0].Revents, err
		}
	}
}

// An inconclusive poll proves neither liveness for scope nor exit for jobs.
func (p peerProcess) alive() bool {
	events, err := p.poll()
	return err == nil && events == 0
}

func (p peerProcess) Exited() bool {
	events, err := p.poll()
	return err == nil && events&(unix.POLLIN|unix.POLLHUP) != 0
}

func (p peerProcess) Close() error { return unix.Close(int(p)) }
