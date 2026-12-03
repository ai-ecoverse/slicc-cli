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

func lockOwner(dir string) (int, bool) {
	target, err := os.Readlink(filepath.Join(dir, "SingletonLock"))
	if err != nil {
		return 0, false
	}
	host, err := os.Hostname()
	i := strings.LastIndexByte(target, '-')
	return profileOwner(dir), err == nil && i >= 0 && target[:i] == host
}
