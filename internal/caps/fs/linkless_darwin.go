package fs

import (
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

const searchOnly = unix.O_SEARCH

func openLinkless(dir int, parts []string) (int, error) {
	return openAt(dir, filepath.Join(parts...), searchOnly|unix.O_DIRECTORY|unix.O_NOFOLLOW_ANY, 0)
}

func changeModeAt(dir int, name string, mode uint32) error {
	if err := unix.Fchmodat(dir, name, mode, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	var st unix.Stat_t
	if unix.Fstatat(dir, name, &st, unix.AT_SYMLINK_NOFOLLOW) == nil && infoOf(&st).kind == KindSymlink {
		return unix.ELOOP
	}
	return nil
}

func openToChange(t target) (*os.File, error) {
	d, err := t.openDir(searchOnly)
	if errors.Is(err, unix.EACCES) {
		return t.openDir(unix.O_RDONLY)
	}
	return d, err
}

func changeOpened(fd int, mode uint32) error { return unix.Fchmod(fd, mode) }
