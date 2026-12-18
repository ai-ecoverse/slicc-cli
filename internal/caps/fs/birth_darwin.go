package fs

import (
	"os"

	"golang.org/x/sys/unix"
)

func birthOf(p string) int64 {
	var st unix.Stat_t
	if unix.Lstat(p, &st) != nil {
		return 0
	}
	return st.Btim.Nano()
}

func fileBirth(f *os.File) int64 {
	rc, err := f.SyscallConn()
	if err != nil {
		return 0
	}
	var st unix.Stat_t
	var serr error
	if rc.Control(func(fd uintptr) { serr = unix.Fstat(int(fd), &st) }) != nil || serr != nil {
		return 0
	}
	return st.Btim.Nano()
}
