//go:build !windows

package fs

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

const (
	forbidden         = "\x00"
	symlinksSupported = true
	chmodSupported    = true

	checkedMkdirSupported  = true
	checkedCreateSupported = true
	nofollowSupported      = true

	setattrByHandleSupported = true
)

func realpath(p string) (string, error) {
	r, err := filepath.EvalSymlinks(p)
	if err != nil && strings.Contains(err.Error(), "too many links") {
		return "", syscall.ELOOP
	}
	return r, err
}

func isDirectory(string) error { return nil }

func longLeaf(p string) string { return p }

func u32[T ~uint16 | ~uint32](v T) uint32 { return uint32(v) }

func i64[T ~int32 | ~uint32 | ~int64](v T) int64 { return int64(v) }

func u64[T ~int32 | ~uint32 | ~int64 | ~uint64](v T) uint64 { return uint64(v) }

func infoOf(st *unix.Stat_t) info {
	i := info{
		size:    st.Size,
		mtimeNs: st.Mtim.Nano(),
		atimeNs: st.Atim.Nano(),
		mode:    u32(st.Mode) & 0o7777,
		ino:     st.Ino,
		dev:     u64(st.Dev),
		kind:    KindFile,
	}
	switch u32(st.Mode) & unix.S_IFMT {
	case unix.S_IFDIR:
		i.kind = KindDirectory
	case unix.S_IFLNK:
		i.kind = KindSymlink
	case unix.S_IFREG:
		i.regular = true
	}
	return i
}

func control(f *os.File, do func(fd int) error) error {
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var derr error
	if err := rc.Control(func(fd uintptr) { derr = do(int(fd)) }); err != nil {
		return err
	}
	return derr
}

func (t target) at(do func(dir int, name string) error) error {
	if t.dir == nil {
		return do(unix.AT_FDCWD, t.path)
	}
	return control(t.dir, func(fd int) error { return do(fd, filepath.Base(t.path)) })
}

func lstatInfo(t target) (info, error) {
	var st unix.Stat_t
	if err := t.at(func(dir int, name string) error {
		return unix.Fstatat(dir, name, &st, unix.AT_SYMLINK_NOFOLLOW)
	}); err != nil {
		return info{}, err
	}
	return infoOf(&st), nil
}

func fstatInfo(f *os.File) (info, error) {
	var st unix.Stat_t
	if err := control(f, func(fd int) error {
		at("stat", f.Name())
		return unix.Fstat(fd, &st)
	}); err != nil {
		return info{}, err
	}
	return infoOf(&st), nil
}

func openAt(dir int, name string, flags int, mode uint32) (int, error) {
	fd, err := unix.Openat(dir, name, flags|unix.O_CLOEXEC, mode)
	for errors.Is(err, unix.EINTR) {
		fd, err = unix.Openat(dir, name, flags|unix.O_CLOEXEC, mode)
	}
	return fd, err
}

func openDirAt(dir int, name string, flags int) (int, error) {
	fd, err := openAt(dir, name, flags|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if errors.Is(err, unix.ENOTDIR) {
		var st unix.Stat_t
		if unix.Fstatat(dir, name, &st, unix.AT_SYMLINK_NOFOLLOW) == nil && infoOf(&st).kind == KindSymlink {
			err = unix.ELOOP
		}
	}
	return fd, err
}

func openNoFollow(t target, fl openFlags, mode uint32) (*os.File, error) {
	flags := unix.O_RDONLY
	if fl.write {
		flags = unix.O_RDWR
	}
	if fl.create {
		flags |= unix.O_CREAT
		if fl.exclusive {
			flags |= unix.O_EXCL
		}
	}
	if fl.truncate {
		flags |= unix.O_TRUNC
	}
	fd := -1
	if err := t.at(func(dir int, name string) (err error) {
		fd, err = openAt(dir, name, flags|unix.O_NONBLOCK|unix.O_NOFOLLOW, mode)
		return err
	}); err != nil {
		return nil, err
	}
	_ = unix.SetNonblock(fd, false)
	return os.NewFile(uintptr(fd), t.path), nil
}

func (t target) openDir(flags int) (*os.File, error) {
	fd := -1
	if err := t.at(func(dir int, name string) (err error) {
		fd, err = openDirAt(dir, name, flags)
		return err
	}); err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), t.path), nil
}

func openDir(t target) (*os.File, error) { return t.openDir(unix.O_RDONLY) }

func openSearch(p string) (*os.File, error) { return target{path: p}.openDir(searchOnly) }

func openBelow(root string, parts []string) (*os.File, error) {
	r, err := openSearch(root)
	if err != nil || len(parts) == 0 {
		return r, err
	}
	defer func() { _ = r.Close() }()
	fd := -1
	if err := control(r, func(dir int) (err error) {
		fd, err = openLinkless(dir, parts)
		return err
	}); err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), filepath.Join(append([]string{root}, parts...)...)), nil
}

func keyOf(t target, k keys, in info) string {
	var key string
	_ = t.at(func(dir int, name string) error {
		key = keyAt(dir, name, k, in)
		return nil
	})
	return key
}

func keyAt(dir int, name string, k keys, in info) string {
	if k.id == "" {
		return in.key(k.scope, birthOf(dir, name))
	}
	if v := k.volumeAt(dir, name, in.dev); v != "" {
		if id := lastingID(dir, name, in); id != "" {
			return k.scope + ".v" + v + "." + strconv.FormatUint(in.dev, 16) + "." + id
		}
	}
	return in.key(k.scope, fixedBirthOf(dir, name))
}

func identityOf(f *os.File, in info) string {
	var id string
	_ = control(f, func(fd int) error {
		if volumeID(fd) == "" {
			return nil
		}
		if id = lastingID(fd, "", in); id != "" {
			id += "." + strconv.FormatInt(birthOf(fd, ""), 16)
		}
		return nil
	})
	return id
}

func volumeOf(d *os.File) volume {
	var v volume
	_ = control(d, func(fd int) error {
		var st unix.Stat_t
		if unix.Fstat(fd, &st) == nil {
			if id := volumeID(fd); id != "" {
				v = volume{id: id, dev: u64(st.Dev)}
			}
		}
		return nil
	})
	return v
}

func declaredVolume(root string) volume {
	d, err := openSearch(root)
	if err != nil {
		return volume{}
	}
	defer func() { _ = d.Close() }()
	if err := control(d, func(fd int) error {
		if lastingID(fd, "", info{}) == "" {
			return unix.ENOTSUP
		}
		return nil
	}); err != nil {
		return volume{}
	}
	return volumeOf(d)
}

func (m *Mount) currentVolume() volume {
	if !m.Capabilities.CheckedChmod {
		return volume{}
	}
	d, err := openSearch(m.Root)
	if errors.Is(err, unix.EACCES) {
		return m.volume
	}
	if err != nil {
		return volume{}
	}
	defer func() { _ = d.Close() }()
	if volumeOf(d) != m.volume {
		return volume{}
	}
	return m.volume
}

func checkDir(d *os.File, k keys, want, stale string) error {
	in, err := fstatInfo(d)
	if err != nil {
		return err
	}
	return control(d, func(fd int) error {
		if in.kind != KindDirectory || keyAt(fd, "", k, in) != want {
			return fail("ESTALE", stale)
		}
		return nil
	})
}

func openParent(p string, k keys, want string) (*os.File, error) {
	d, err := openSearch(p)
	if err != nil {
		return nil, moved(err)
	}
	if err := checkDir(d, k, want, staleParent); err != nil {
		_ = d.Close()
		return nil, err
	}
	return d, nil
}

func changeDirMode(t target, k keys, want string, mode uint32) error {
	d, err := openToChange(t)
	if errors.Is(err, unix.ENOTDIR) || (errors.Is(err, unix.ELOOP) && !t.nofollow) {
		return fail("ESTALE", staleDirectory)
	}
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	if k.id == "" {
		return fail("ESTALE", staleDirectory)
	}
	if err := checkDir(d, k, want, staleDirectory); err != nil {
		return err
	}
	at("chmod", t.path)
	return control(d, func(fd int) error { return changeOpened(fd, mode) })
}

func removeFile(t target, _ info) error {
	return t.at(func(dir int, name string) error { return unix.Unlinkat(dir, name, 0) })
}

func removeDir(t target) error {
	return t.at(func(dir int, name string) error { return unix.Unlinkat(dir, name, unix.AT_REMOVEDIR) })
}

func renamePath(from, to target) error {
	return from.at(func(fromDir int, fromName string) error {
		return to.at(func(toDir int, toName string) error { return unix.Renameat(fromDir, fromName, toDir, toName) })
	})
}

func makeDir(t target, mode uint32) error {
	return t.at(func(dir int, name string) error { return unix.Mkdirat(dir, name, mode) })
}

func makeSymlink(to string, t target) error {
	return t.at(func(dir int, name string) error { return unix.Symlinkat(to, dir, name) })
}

func readLink(t target) (string, error) {
	var to string
	err := t.at(func(dir int, name string) error {
		for size := 256; ; size *= 2 {
			buf := make([]byte, size)
			n, err := unix.Readlinkat(dir, name, buf)
			if err != nil {
				return err
			}
			if n < size {
				to = string(buf[:n])
				return nil
			}
		}
	})
	return to, err
}

func changeMode(t target, mode uint32) error {
	return t.at(func(dir int, name string) error {
		if t.nofollow {
			return changeModeAt(dir, name, mode)
		}
		return unix.Fchmodat(dir, name, mode, 0)
	})
}

func setMtime(t target, st info, mtimeNs int64) error {
	ts := []unix.Timespec{unix.NsecToTimespec(st.atimeNs), unix.NsecToTimespec(mtimeNs)}
	return t.at(func(dir int, name string) error {
		return unix.UtimesNanoAt(dir, name, ts, unix.AT_SYMLINK_NOFOLLOW)
	})
}

func changeOpenedMode(f *os.File, mode uint32) error {
	return control(f, func(fd int) error { return unix.Fchmod(fd, mode) })
}

func setOpenedMtime(f *os.File, mtimeNs int64) error {
	st, err := fstatInfo(f)
	if err != nil {
		return err
	}
	ts := [2]unix.Timespec{unix.NsecToTimespec(st.atimeNs), unix.NsecToTimespec(mtimeNs)}
	return control(f, func(fd int) error { return futimens(fd, &ts) })
}

func statfsOf(root string) (Statfs, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(root, &st); err != nil {
		return Statfs{}, err
	}
	return Statfs{Bsize: i64(st.Bsize), Blocks: st.Blocks, Bfree: st.Bfree, Bavail: st.Bavail}, nil
}

func normalization() string {
	if runtime.GOOS == "darwin" {
		return "nfd-insensitive"
	}
	return "none"
}
