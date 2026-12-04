//go:build !windows

package integration

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/browser"
)

func buildLaunchOpen(t *testing.T) browser.Installed {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "open")
	build := exec.Command("go", "build", "-o", exe, "./testdata/launchopen")
	build.Stdout, build.Stderr = os.Stdout, os.Stderr
	if err := build.Run(); err != nil {
		t.Fatal(err)
	}
	return browser.Installed{
		ID: "chrome", Name: "Fake Chrome", Engine: browser.EngineChromium, Version: "154.0.8037.98",
		Path: exe, Executable: exe, DebugSupport: browser.DebugSupported,
	}
}

func processesUnder(root string) func(context.Context) ([]byte, error) {
	return func(ctx context.Context) ([]byte, error) {
		out, err := exec.CommandContext(ctx, "ps", "-ax", "-o", "pid=", "-o", "command=").Output()
		var keep []string
		for _, l := range strings.Split(string(out), "\n") {
			if strings.Contains(l, root) {
				keep = append(keep, l)
			}
		}
		return []byte(strings.Join(keep, "\n") + "\n"), err
	}
}

func processRunning(pid int) bool {
	out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	return err == nil && !strings.HasPrefix(strings.TrimSpace(string(out)), "Z")
}

func launchedPID(t *testing.T, file string) int {
	t.Helper()
	pid, err := strconv.Atoi(strings.TrimSpace(readText(t, file)))
	if err != nil || pid <= 1 {
		t.Fatalf("pid file %q: %v", readText(t, file), err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	return pid
}

func TestFailedOpenLaunchStopsOnlyTheBrowserItStarted(t *testing.T) {
	in := buildLaunchOpen(t)
	launch := map[string]func(*testing.T, fakeHome, browser.LaunchOptions) (*browser.Browser, string, error){
		"six's profile": func(t *testing.T, h fakeHome, lo browser.LaunchOptions) (*browser.Browser, string, error) {
			six := browser.SixProfileFor(lo.Options, 0)
			makeSixTree(t, six.Dir, "")
			b, err := browser.LaunchSix(context.Background(), in, six, lo)
			return b, six.Dir, err
		},
		"a SLICC profile": func(t *testing.T, h fakeHome, lo browser.LaunchOptions) (*browser.Browser, string, error) {
			b, err := browser.Launch(context.Background(), in, lo)
			return b, filepath.Join(h.profilesDir(), "chrome"), err
		},
	}
	for name, run := range launch {
		t.Run(name+": a browser that took the profile meanwhile keeps running", func(t *testing.T) {
			h := newFakeHome(t)
			pidFile := filepath.Join(t.TempDir(), "pid")
			t.Setenv("LAUNCHOPEN_MODE", "foreign")
			t.Setenv("LAUNCHOPEN_PID", pidFile)
			lo := browser.LaunchOptions{Options: h.options(), URL: "about:blank", LaunchTimeout: 20 * time.Second}
			lo.Processes = processesUnder(h.root)
			b, dir, err := run(t, h, lo)
			if b != nil || err == nil || errors.Is(err, browser.ErrLeftRunning) || !strings.Contains(err.Error(), "exited with code 1") {
				t.Fatalf("launch: %v", err)
			}
			pid := launchedPID(t, pidFile)
			if !processRunning(pid) {
				t.Fatalf("the cleanup stopped process %d, which holds %s but which slicc didn't start", pid, dir)
			}
			out, _ := lo.Processes(context.Background())
			if strings.Contains(string(out), browser.LaunchMarkFlag) {
				t.Fatalf("a process carries slicc's launch mark: %s", out)
			}
		})
		t.Run(name+": the browser slicc started is stopped", func(t *testing.T) {
			h := newFakeHome(t)
			pidFile := filepath.Join(t.TempDir(), "pid")
			t.Setenv("LAUNCHOPEN_MODE", "own")
			t.Setenv("LAUNCHOPEN_PID", pidFile)
			lo := browser.LaunchOptions{Options: h.options(), URL: "about:blank", LaunchTimeout: 20 * time.Second}
			lo.Processes = processesUnder(h.root)
			b, _, err := run(t, h, lo)
			if b != nil || err == nil || errors.Is(err, browser.ErrLeftRunning) {
				t.Fatalf("launch: %v", err)
			}
			pid := launchedPID(t, pidFile)
			if processRunning(pid) {
				t.Fatalf("process %d, which slicc started through open, is still running", pid)
			}
		})
	}
}
