package fs

import (
	"os"

	"golang.org/x/sys/unix"
)

func statxBirth(stx *unix.Statx_t) int64 {
	if stx.Mask&unix.STATX_BTIME == 0 {
		return 0
	}
	return stx.Btime.Sec*1e9 + int64(stx.Btime.Nsec)
}

func birthOf(p string) int64 {
	var stx unix.Statx_t
	if unix.Statx(unix.AT_FDCWD, p, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_BTIME, &stx) != nil {
		return 0
	}
	return statxBirth(&stx)
}

func fileBirth(f *os.File) int64 {
	rc, err := f.SyscallConn()
	if err != nil {
		return 0
	}
	var stx unix.Statx_t
	var serr error
	if rc.Control(func(fd uintptr) { serr = unix.Statx(int(fd), "", unix.AT_EMPTY_PATH, unix.STATX_BTIME, &stx) }) != nil || serr != nil {
		return 0
	}
	return statxBirth(&stx)
}
