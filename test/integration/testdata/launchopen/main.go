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
		browser(dir)
		return
	}
	args := os.Args[1:]
	if os.Getenv("LAUNCHOPEN_MODE") == "foreign" {
		args = []string{"--foreign"}
		if dir != "" {
			args = append(args, "--user-data-dir="+dir)
		}
	}
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), "LAUNCHOPEN_ROLE=browser")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	for range 200 {
		if _, err := os.Stat(os.Getenv("LAUNCHOPEN_PID")); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	fmt.Fprintln(os.Stderr, "handed the launch to another instance")
	os.Exit(1)
}

func browser(dir string) {
	if dir != "" {
		host, err := os.Hostname()
		if err != nil {
			host = "fakehost"
		}
		_ = os.Symlink(fmt.Sprintf("%s-%d", host, os.Getpid()), filepath.Join(dir, "SingletonLock"))
	}
	pidFile := os.Getenv("LAUNCHOPEN_PID")
	tmp := pidFile + ".tmp"
	if os.WriteFile(tmp, []byte(strconv.Itoa(os.Getpid())), 0o600) != nil || os.Rename(tmp, pidFile) != nil {
		os.Exit(2)
	}
	stop := os.Getenv("LAUNCHOPEN_STOP")
	for deadline := time.Now().Add(2 * time.Minute); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if _, err := os.Stat(stop); err == nil {
			return
		}
		if _, err := os.Stat(filepath.Dir(stop)); err != nil {
			return
		}
	}
}
