//go:build linux

package fs

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestLinklessWalk(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "a", "b", "c"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a", "file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for link, to := range map[string]string{"link": "a", "a/link": "b", "a/b/link": "../b", "gone-link": "absent"} {
		if err := os.Symlink(to, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	dir, err := unix.Open(root, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(dir) }()
	for path, want := range map[string]error{
		"a": nil, "a/b": nil, "a/b/c": nil,
		"link": unix.ELOOP, "link/b": unix.ELOOP, "a/link": unix.ELOOP, "a/link/c": unix.ELOOP, "a/b/link": unix.ELOOP, "gone-link": unix.ELOOP, "gone-link/x": unix.ELOOP,
		"a/file": unix.ENOTDIR, "a/file/x": unix.ENOTDIR, "gone": unix.ENOENT, "a/gone/x": unix.ENOENT,
	} {
		for name, open := range map[string]func(int, []string) (int, error){"openat2": openLinkless, "walk": walkLinkless} {
			fd, err := open(dir, strings.Split(path, "/"))
			if !errors.Is(err, want) {
				t.Errorf("%s %s: %v, want %v", name, path, err, want)
			}
			if err != nil {
				continue
			}
			var got, there unix.Stat_t
			if err := errors.Join(unix.Fstat(fd, &got), unix.Lstat(filepath.Join(root, path), &there), unix.Close(fd)); err != nil {
				t.Fatal(err)
			}
			if got.Ino != there.Ino || got.Dev != there.Dev {
				t.Errorf("%s %s opened another directory", name, path)
			}
		}
	}
}
