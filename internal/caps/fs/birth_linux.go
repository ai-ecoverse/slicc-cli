package fs

import "golang.org/x/sys/unix"

func birthOf(dir int, name string) int64 {
	var stx unix.Statx_t
	if unix.Statx(dir, name, unix.AT_SYMLINK_NOFOLLOW|unix.AT_EMPTY_PATH, unix.STATX_BTIME, &stx) != nil || stx.Mask&unix.STATX_BTIME == 0 {
		return 0
	}
	return stx.Btime.Sec*1e9 + int64(stx.Btime.Nsec)
}

func fixedBirthOf(dir int, name string) int64 { return birthOf(dir, name) }
