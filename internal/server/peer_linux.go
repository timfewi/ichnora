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
	start := processStart(int(cred.Pid))
	return peer{
		uid:         int(cred.Uid),
		openWrapper: func() core.Wrapper { return openPeerProcess(raw) },
		cwd: func() string {
			if !sameConnectingProcess(raw, int(cred.Pid), start) {
				return ""
			}
			cwd, _ := os.Readlink("/proc/" + strconv.Itoa(int(cred.Pid)) + "/cwd")
			return cwd
		},
	}
}

// processStart reads the process start time so a recycled PID cannot stand
// in for the connecting process later.
func processStart(pid int) string {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return ""
	}
	end := bytes.LastIndexByte(data, ')')
	if end < 0 {
		return ""
	}
	fields := strings.Fields(string(data[end+2:]))
	if len(fields) <= 19 {
		return ""
	}
	return fields[19]
}

// sameConnectingProcess fails closed unless /proc/<pid> still describes the
// process that opened the socket: its start time matches and, where the
// kernel exposes SO_PEERPIDFD, that handle has not reported exit.
func sameConnectingProcess(raw syscall.RawConn, pid int, start string) bool {
	if start == "" || start != processStart(pid) {
		return false
	}
	var pidfd int
	var err error
	if raw.Control(func(fd uintptr) {
		pidfd, err = unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_PEERPIDFD)
	}) != nil || err != nil || pidfd < 0 {
		return true
	}
	defer unix.Close(pidfd)
	fds := []unix.PollFd{{Fd: int32(pidfd), Events: unix.POLLIN}}
	_, pollErr := unix.Poll(fds, 0)
	if pollErr != nil {
		return true
	}
	return fds[0].Revents&(unix.POLLIN|unix.POLLHUP) == 0
}

// SO_PEERPIDFD refers to the connecting process even if its numeric PID is
// recycled. Older kernels and descriptor exhaustion fall back to the lease.
func openPeerProcess(raw syscall.RawConn) core.Wrapper {
	var pidfd int
	var err error
	if raw.Control(func(fd uintptr) {
		pidfd, err = unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_PEERPIDFD)
	}) != nil || err != nil {
		return nil
	}
	return peerProcess(pidfd)
}

type peerProcess int

func (p peerProcess) Exited() bool {
	fds := []unix.PollFd{{Fd: int32(p), Events: unix.POLLIN}}
	_, err := unix.Poll(fds, 0)
	return err == nil && fds[0].Revents&(unix.POLLIN|unix.POLLHUP) != 0
}

func (p peerProcess) Close() error { return unix.Close(int(p)) }
