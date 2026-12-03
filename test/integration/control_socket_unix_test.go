//go:build !windows

package integration

import (
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/ai-ecoverse/slicc-cli/internal/ctl"
)

func controlSocketOwnership(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "sl-ctl-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv("TMPDIR", dir)
	t.Setenv("XDG_RUNTIME_DIR", dir)
	run, err := ctl.Dir()
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(run) != dir {
		t.Fatalf("control dir %s is outside %s", run, dir)
	}
	path := filepath.Join(run, strconv.Itoa(os.Getpid())+".sock")
	lock := path + ".lock"
	clear := func(t *testing.T) {
		t.Helper()
		for _, p := range []string{path, lock, lock + ".held"} {
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
		}
	}
	serve := func(t *testing.T) *ctl.Server {
		t.Helper()
		srv, err := ctl.Serve(ctl.NewHolder("test", "v"))
		if err != nil {
			t.Fatal(err)
		}
		if srv.Path() != path {
			t.Fatalf("served %s, want %s", srv.Path(), path)
		}
		return srv
	}
	foreign := func(t *testing.T) fs.FileInfo {
		t.Helper()
		ln, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		ln.(*net.UnixListener).SetUnlinkOnClose(false)
		t.Cleanup(func() { _ = ln.Close() })
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				_ = c.Close()
			}
		}()
		fi, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		return fi
	}
	same := func(t *testing.T, p string, want fs.FileInfo) {
		t.Helper()
		now, err := os.Lstat(p)
		if err != nil || !os.SameFile(want, now) {
			t.Fatalf("%s was removed or replaced: %v", filepath.Base(p), err)
		}
	}
	answers := func(t *testing.T) {
		t.Helper()
		c, err := net.Dial("unix", path)
		if err != nil {
			t.Fatalf("the foreign socket no longer accepts connections: %v", err)
		}
		_ = c.Close()
	}
	gone := func(t *testing.T, p string) {
		t.Helper()
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Fatalf("%s left behind: %v", filepath.Base(p), err)
		}
	}
	t.Run("CloseRemovesOwn", func(t *testing.T) {
		clear(t)
		srv := serve(t)
		if _, err := ctl.QueryPID(t.Context(), path, os.Getpid()); err != nil {
			t.Fatal(err)
		}
		srv.Close()
		gone(t, path)
		gone(t, lock)
	})
	t.Run("CloseKeepsReplacedSocket", func(t *testing.T) {
		clear(t)
		srv := serve(t)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(lock); err != nil {
			t.Fatal(err)
		}
		sock := foreign(t)
		if err := os.WriteFile(lock, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		held, err := os.Lstat(lock)
		if err != nil {
			t.Fatal(err)
		}
		srv.Close()
		same(t, path, sock)
		same(t, lock, held)
		answers(t)
	})
	t.Run("CloseKeepsReplacedLock", func(t *testing.T) {
		clear(t)
		srv := serve(t)
		if err := os.Remove(lock); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(lock, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		held, err := os.Lstat(lock)
		if err != nil {
			t.Fatal(err)
		}
		srv.Close()
		gone(t, path)
		same(t, lock, held)
	})
	t.Run("CloseKeepsLockSymlink", func(t *testing.T) {
		clear(t)
		srv := serve(t)
		if err := os.Rename(lock, lock+".held"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Base(lock)+".held", lock); err != nil {
			t.Fatal(err)
		}
		link, err := os.Lstat(lock)
		if err != nil {
			t.Fatal(err)
		}
		srv.Close()
		gone(t, path)
		same(t, lock, link)
	})
	t.Run("ServeRefusesLiveSocket", func(t *testing.T) {
		clear(t)
		srv := serve(t)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		sock := foreign(t)
		srv.Close()
		if again, err := ctl.Serve(ctl.NewHolder("test", "v")); err == nil {
			again.Close()
			t.Fatal("served over a socket that answers")
		}
		same(t, path, sock)
		answers(t)
	})
	t.Run("ServeReclaimsStaleSocket", func(t *testing.T) {
		clear(t)
		if err := os.MkdirAll(run, 0o700); err != nil {
			t.Fatal(err)
		}
		ln, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		ln.(*net.UnixListener).SetUnlinkOnClose(false)
		_ = ln.Close()
		srv := serve(t)
		if _, err := ctl.QueryPID(t.Context(), path, os.Getpid()); err != nil {
			t.Fatal(err)
		}
		srv.Close()
		gone(t, path)
	})
	for _, tc := range []struct {
		name string
		make func(string) error
	}{
		{"File", func(p string) error { return os.WriteFile(p, []byte("x"), 0o600) }},
		{"Dir", func(p string) error { return os.Mkdir(p, 0o700) }},
		{"Symlink", func(p string) error { return os.Symlink(filepath.Base(lock), p) }},
	} {
		t.Run("ServeRefuses"+tc.name, func(t *testing.T) {
			clear(t)
			if err := os.MkdirAll(run, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := tc.make(path); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(path) })
			before, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			if srv, err := ctl.Serve(ctl.NewHolder("test", "v")); err == nil {
				srv.Close()
				t.Fatalf("served over a %s", tc.name)
			}
			same(t, path, before)
		})
	}
}
