package server

import (
	"net"
	"os"
	"strconv"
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
	return peer{
		uid:         int(cred.Uid),
		openWrapper: func() core.Wrapper { return openPeerProcess(raw) },
		cwd: func() string {
			cwd, _ := os.Readlink("/proc/" + strconv.Itoa(int(cred.Pid)) + "/cwd")
			return cwd
		},
	}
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
