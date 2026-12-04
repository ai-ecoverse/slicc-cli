//go:build !windows

package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func main() {
	dir, port := "", 0
	var unmarked []string
	for _, a := range os.Args[1:] {
		if v, ok := strings.CutPrefix(a, "--user-data-dir="); ok {
			dir = v
		}
		if v, ok := strings.CutPrefix(a, "--remote-debugging-port="); ok {
			port, _ = strconv.Atoi(v)
		}
		if !strings.HasPrefix(a, "--slicc-launch=") {
			unmarked = append(unmarked, a)
		}
	}
	if os.Getenv("LAUNCHOPEN_ROLE") == "browser" {
		browser(dir, port)
		return
	}
	mode := os.Getenv("LAUNCHOPEN_MODE")
	args := os.Args[1:]
	if strings.HasSuffix(mode, "foreign") {
		args = unmarked
	}
	children := 1
	if mode == "serve-twice" {
		children = 2
	}
	var first *exec.Cmd
	for i := children - 1; i >= 0; i-- {
		cmd := exec.Command(os.Args[0], args...)
		cmd.Env = append(os.Environ(), "LAUNCHOPEN_ROLE=browser", "LAUNCHOPEN_INDEX="+strconv.Itoa(i), "LAUNCHOPEN_SERVE="+strconv.FormatBool(i == 0 && strings.HasPrefix(mode, "serve")))
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		if i == 0 {
			first = cmd
		}
		for range 200 {
			if _, err := os.Stat(pidFile(i)); err == nil {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	if strings.HasPrefix(mode, "serve") {
		_ = first.Wait()
		return
	}
	fmt.Fprintln(os.Stderr, "handed the launch to another instance")
	os.Exit(1)
}

func pidFile(i int) string {
	if i == 0 {
		return os.Getenv("LAUNCHOPEN_PID")
	}
	return os.Getenv("LAUNCHOPEN_PID") + "." + strconv.Itoa(i)
}

func browser(dir string, port int) {
	if dir != "" {
		host, err := os.Hostname()
		if err != nil {
			host = "fakehost"
		}
		_ = os.Symlink(fmt.Sprintf("%s-%d", host, os.Getpid()), filepath.Join(dir, "SingletonLock"))
	}
	if os.Getenv("LAUNCHOPEN_SERVE") == "true" {
		serve(dir, port)
	}
	i, _ := strconv.Atoi(os.Getenv("LAUNCHOPEN_INDEX"))
	tmp := pidFile(i) + ".tmp"
	if os.WriteFile(tmp, []byte(strconv.Itoa(os.Getpid())), 0o600) != nil || os.Rename(tmp, pidFile(i)) != nil {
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

func serve(dir string, port int) {
	l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		os.Exit(2)
	}
	ws := "/devtools/browser/launchopen-" + strconv.Itoa(os.Getpid())
	mux := http.NewServeMux()
	mux.HandleFunc("/json/version", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"Browser":              "Chrome/154.0.8037.98",
			"User-Agent":           "Mozilla/5.0 Fake Chrome/154.0.8037.98 Safari/537.36",
			"webSocketDebuggerUrl": "ws://" + r.Host + ws,
		})
	})
	go func() { _ = http.Serve(l, mux) }()
	if dir != "" {
		at := l.Addr().(*net.TCPAddr).Port
		_ = os.WriteFile(filepath.Join(dir, "DevToolsActivePort"), []byte(fmt.Sprintf("%d\n%s", at, ws)), 0o600)
	}
}
