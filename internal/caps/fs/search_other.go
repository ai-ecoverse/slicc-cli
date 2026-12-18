//go:build !windows && !linux

package fs

import "golang.org/x/sys/unix"

const searchOnly = unix.O_SEARCH
