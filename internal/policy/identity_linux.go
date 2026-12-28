package policy

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

func directoryStamp(path string) (string, error) {
	var st unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_TYPE|unix.STATX_INO|unix.STATX_BTIME, &st); err != nil {
		return "", &os.PathError{Op: "statx", Path: path, Err: err}
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return "", errors.New("not a directory")
	}
	var born int64
	if st.Mask&unix.STATX_BTIME != 0 && st.Btime.Sec > 0 {
		born = st.Btime.Sec*1e9 + int64(st.Btime.Nsec)
	}
	return fmt.Sprintf("%d.%d", st.Ino, born), nil
}
