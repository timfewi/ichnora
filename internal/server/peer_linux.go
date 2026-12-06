package server

import (
	"net"
	"os"
	"strconv"
	"syscall"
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
	return peer{uid: int(cred.Uid), cwd: func() string {
		cwd, _ := os.Readlink("/proc/" + strconv.Itoa(int(cred.Pid)) + "/cwd")
		return cwd
	}}
}
