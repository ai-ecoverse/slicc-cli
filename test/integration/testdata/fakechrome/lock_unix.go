//go:build !windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
)

func hold(dir string) func() {
	lock := filepath.Join(dir, "SingletonLock")
	_ = os.Remove(lock)
	host, err := os.Hostname()
	if err != nil {
		host = "fakehost"
	}
	_ = os.Symlink(fmt.Sprintf("%s-%d", host, os.Getpid()), lock)
	return func() { _ = os.Remove(lock) }
}
