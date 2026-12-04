//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func main() {
	dir := ""
	for _, a := range os.Args[1:] {
		if v, ok := strings.CutPrefix(a, "--user-data-dir="); ok {
			dir = v
		}
	}
	if os.Getenv("LAUNCHOPEN_ROLE") == "browser" {
		host, err := os.Hostname()
		if err != nil {
			host = "fakehost"
		}
		_ = os.Symlink(fmt.Sprintf("%s-%d", host, os.Getpid()), filepath.Join(dir, "SingletonLock"))
		time.Sleep(2 * time.Minute)
		return
	}
	args := os.Args[1:]
	if os.Getenv("LAUNCHOPEN_MODE") == "foreign" {
		args = []string{"--user-data-dir=" + dir, "--remote-debugging-port=0"}
	}
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), "LAUNCHOPEN_ROLE=browser")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	_ = os.WriteFile(os.Getenv("LAUNCHOPEN_PID"), []byte(strconv.Itoa(cmd.Process.Pid)), 0o600)
	for range 200 {
		if _, err := os.Lstat(filepath.Join(dir, "SingletonLock")); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	fmt.Fprintln(os.Stderr, "handed the launch to the browser that holds the profile")
	os.Exit(1)
}
