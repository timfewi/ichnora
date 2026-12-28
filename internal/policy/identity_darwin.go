package policy

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

func directoryStamp(path string) (string, error) {
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil {
		return "", &os.PathError{Op: "lstat", Path: path, Err: err}
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return "", errors.New("not a directory")
	}
	return fmt.Sprintf("%d.%d", st.Ino, max(st.Btim.Nano(), 0)), nil
}
