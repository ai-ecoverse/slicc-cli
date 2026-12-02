//go:build unix && !wasip1

package main

import "golang.org/x/sys/unix"

func preparePairPipe(fd int) error {
	unix.CloseOnExec(fd)
	return unix.SetNonblock(fd, true)
}
