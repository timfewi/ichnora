package server

import (
	"errors"
	"os"
	"syscall"
)

func checkSocketDir(path string) error {
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := st.Sys().(*syscall.Stat_t)
	// Group or other write access would let another local user replace
	// the socket; read/traverse bits alone cannot reach a 0600 socket.
	if !st.IsDir() || st.Mode().Perm()&0o022 != 0 || !ok || stat.Uid != uint32(os.Getuid()) {
		return errors.New("socket directory must be owned by this user without group or other write access")
	}
	return nil
}
