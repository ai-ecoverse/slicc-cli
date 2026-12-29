package fs

import "golang.org/x/sys/unix"

func birthOf(dir int, name string) int64 {
	var st unix.Stat_t
	var err error
	if name == "" {
		err = unix.Fstat(dir, &st)
	} else {
		err = unix.Fstatat(dir, name, &st, unix.AT_SYMLINK_NOFOLLOW)
	}
	if err != nil {
		return 0
	}
	return st.Btim.Nano()
}

func fixedBirthOf(int, string) int64 { return 0 }
