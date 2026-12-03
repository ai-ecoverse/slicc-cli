//go:build !windows

package browser

import (
	"os"
	"path/filepath"
	"strings"
)

func lockHeld(dir string) bool {
	return profileOwner(dir) > 0
}

func lockOwner(dir string) int {
	target, err := os.Readlink(filepath.Join(dir, "SingletonLock"))
	if err != nil {
		return 0
	}
	host, err := os.Hostname()
	i := strings.LastIndexByte(target, '-')
	if err != nil || i < 0 || target[:i] != host {
		return 0
	}
	return profileOwner(dir)
}
