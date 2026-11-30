//go:build !linux && !windows

package integration

import (
	"os"
	"testing"
)

func openPTYSlave(t *testing.T, p *ttyProc) *os.File { return nil }

func ptyEcho(t *testing.T, slave *os.File, want bool) {}
