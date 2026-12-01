//go:build !linux && !darwin && !wasip1

package main

import (
	"fmt"
	"io"
	"runtime"
)

func runLeaseJob(_ []string, _ io.Reader, _, errOut io.Writer) int {
	fmt.Fprintf(errOut, "The lease launcher runs on macOS and Linux; it isn't available on %s.\n", runtime.GOOS)
	return 1
}

func runLeaseExec(_ []string, errOut io.Writer) int {
	fmt.Fprintf(errOut, "The lease launcher runs on macOS and Linux; it isn't available on %s.\n", runtime.GOOS)
	return 1
}
