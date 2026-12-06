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
	if !st.IsDir() || st.Mode().Perm() != 0o700 || !ok || stat.Uid != uint32(os.Getuid()) {
		return errors.New("socket directory must be owned by this user with mode 0700")
	}
	return nil
}
