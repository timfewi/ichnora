package policy

/*
#include <fcntl.h>
#include <stdlib.h>
#include <sys/param.h>

static int open_source(const char *path) {
	return open(path, O_RDONLY | O_NONBLOCK | O_CLOEXEC | O_NOFOLLOW_ANY);
}

static int get_path(int fd, char *path) {
	return fcntl(fd, F_GETPATH, path);
}
*/
import "C"

import (
	"os"
	"unsafe"
)

// OpenTranscript is unavailable in the read-only macOS prototype.
func (p *Policy) OpenTranscript(harness, path string) (*os.File, error) {
	return nil, deny("transcript ingestion is unavailable on macOS")
}

// OpenSource verifies the actual descriptor path before exposing its contents.
func (p *Policy) OpenSource(root, rel string) (*os.File, error) {
	abs, err := p.Source(root, rel)
	if err != nil {
		return nil, err
	}
	path := C.CString(abs)
	defer C.free(unsafe.Pointer(path))
	fd := C.open_source(path)
	if fd < 0 {
		return nil, deny("source file cannot be opened")
	}
	f := os.NewFile(uintptr(fd), abs)
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		f.Close()
		return nil, deny("source path is not a regular file")
	}
	var actual [C.MAXPATHLEN]C.char
	verified, err := p.Source(root, rel)
	if err != nil || verified != abs || C.get_path(fd, &actual[0]) != 0 || C.GoString(&actual[0]) != abs {
		f.Close()
		return nil, deny("source path changed during validation")
	}
	return f, nil
}
