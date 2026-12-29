package fs

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"

	"golang.org/x/sys/unix"
)

const searchOnly = unix.O_PATH

func openLinkless(dir int, parts []string) (int, error) {
	how := unix.OpenHow{Flags: searchOnly | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_BENEATH}
	fd, err := unix.Openat2(dir, filepath.Join(parts...), &how)
	for errors.Is(err, unix.EINTR) {
		fd, err = unix.Openat2(dir, filepath.Join(parts...), &how)
	}
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EPERM) {
		return walkLinkless(dir, parts)
	}
	return fd, err
}

func walkLinkless(dir int, parts []string) (int, error) {
	fd, err := openDirAt(dir, parts[0], searchOnly)
	for _, name := range parts[1:] {
		if err != nil {
			break
		}
		up := fd
		fd, err = openDirAt(up, name, searchOnly)
		_ = unix.Close(up)
	}
	return fd, err
}

func changeModeAt(dir int, name string, mode uint32) error {
	fd, err := openAt(dir, name, unix.O_PATH|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	if infoOf(&st).kind == KindSymlink {
		return unix.ELOOP
	}
	return changeOpened(fd, mode)
}

func changeOpened(fd int, mode uint32) error {
	err := unix.Fchmodat(fd, "", mode, unix.AT_EMPTY_PATH)
	if errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.EPERM) {
		if perr := unix.Chmod("/proc/self/fd/"+strconv.Itoa(fd), mode); !errors.Is(perr, unix.ENOENT) {
			return perr
		}
	}
	return err
}

func openToChange(t target) (*os.File, error) { return t.openDir(searchOnly) }
