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
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/browser"
)

func buildLaunchOpen(t *testing.T, engine browser.Engine) browser.Installed {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "open")
	build := exec.Command("go", "build", "-o", exe, "./testdata/launchopen")
	build.Stdout, build.Stderr = os.Stdout, os.Stderr
	if err := build.Run(); err != nil {
		t.Fatal(err)
	}
	return browser.Installed{
		ID: "fake", Name: "Fake Browser", Engine: engine, Version: "154.0.8037.98",
		Path: exe, Executable: exe, DebugSupport: browser.DebugSupported,
	}
}

func processesOf(exe string) func(context.Context) ([]byte, error) {
	return func(ctx context.Context) ([]byte, error) {
		out, err := exec.CommandContext(ctx, "ps", "-ax", "-o", "pid=", "-o", "command=").Output()
		var keep []string
		for _, l := range strings.Split(string(out), "\n") {
			if strings.Contains(l, exe) {
				keep = append(keep, l)
			}
		}
		return []byte(strings.Join(keep, "\n") + "\n"), err
	}
}

func runningAs(pid int, exe string) bool {
	out, err := exec.Command("ps", "-o", "stat=", "-o", "command=", "-p", strconv.Itoa(pid)).Output()
	s := strings.TrimSpace(string(out))
	return err == nil && !strings.HasPrefix(s, "Z") && strings.Contains(s, exe)
}

type openChild struct {
	pidFile, stop, exe string
}

func newOpenChild(t *testing.T, exe, mode string) *openChild {
	t.Helper()
	dir := t.TempDir()
	c := &openChild{pidFile: filepath.Join(dir, "pid"), stop: filepath.Join(dir, "stop"), exe: exe}
	t.Setenv("LAUNCHOPEN_MODE", mode)
	t.Setenv("LAUNCHOPEN_PID", c.pidFile)
	t.Setenv("LAUNCHOPEN_STOP", c.stop)
	t.Cleanup(func() {
		_ = os.WriteFile(c.stop, nil, 0o600)
		pid, err := strconv.Atoi(strings.TrimSpace(readFile(t, c.pidFile)))
		if err != nil {
			return
		}
		for deadline := time.Now().Add(10 * time.Second); runningAs(pid, exe) && time.Now().Before(deadline); {
			time.Sleep(50 * time.Millisecond)
		}
	})
	return c
}

func (c *openChild) pid(t *testing.T) int {
	t.Helper()
	pid, err := strconv.Atoi(strings.TrimSpace(readFile(t, c.pidFile)))
	if err != nil || pid <= 1 {
		t.Fatalf("pid file: %v", err)
	}
	return pid
}

func TestFailedOpenLaunchStopsOnlyTheBrowserItStarted(t *testing.T) {
	launch := map[string]func(*testing.T, fakeHome, browser.Installed, browser.LaunchOptions) (*browser.Browser, error){
		"six's profile": func(t *testing.T, h fakeHome, in browser.Installed, lo browser.LaunchOptions) (*browser.Browser, error) {
			six := browser.SixProfileFor(lo.Options, 0)
			makeSixTree(t, six.Dir, "")
			return browser.LaunchSix(context.Background(), in, six, lo)
		},
		"a SLICC profile": func(t *testing.T, h fakeHome, in browser.Installed, lo browser.LaunchOptions) (*browser.Browser, error) {
			return browser.Launch(context.Background(), in, lo)
		},
		"an Electron app": func(t *testing.T, h fakeHome, in browser.Installed, lo browser.LaunchOptions) (*browser.Browser, error) {
			return browser.Launch(context.Background(), in, lo)
		},
	}
	for name, run := range launch {
		engine := browser.EngineChromium
		if name == "an Electron app" {
			engine = browser.EngineElectron
		}
		setup := func(t *testing.T, mode string) (*openChild, func() (*browser.Browser, error), func(context.Context) ([]byte, error)) {
			in := buildLaunchOpen(t, engine)
			h := newFakeHome(t)
			c := newOpenChild(t, in.Executable, mode)
			lo := browser.LaunchOptions{Options: h.options(), URL: "about:blank", LaunchTimeout: 20 * time.Second}
			lo.Processes = processesOf(in.Executable)
			table := lo.Processes
			return c, func() (*browser.Browser, error) { return run(t, h, in, lo) }, table
		}
		t.Run(name+": a process that appeared meanwhile keeps running", func(t *testing.T) {
			c, launch, table := setup(t, "foreign")
			b, err := launch()
			if b != nil || err == nil || strings.Contains(err.Error(), "still running as process") || !strings.Contains(err.Error(), "exited with code 1") {
				t.Fatalf("launch: %v", err)
			}
			if pid := c.pid(t); !runningAs(pid, c.exe) {
				t.Fatalf("the cleanup stopped process %d, which slicc didn't start", pid)
			}
			out, _ := table(context.Background())
			if strings.Contains(string(out), "--slicc-launch=") {
				t.Fatalf("a process slicc didn't start carries slicc's launch mark: %s", out)
			}
		})
		t.Run(name+": the process slicc started is stopped", func(t *testing.T) {
			c, launch, _ := setup(t, "own")
			b, err := launch()
			if b != nil || err == nil || strings.Contains(err.Error(), "still running as process") || strings.Contains(err.Error(), "couldn't verify") {
				t.Fatalf("launch: %v", err)
			}
			if pid := c.pid(t); runningAs(pid, c.exe) {
				t.Fatalf("process %d, which slicc started through open, is still running", pid)
			}
		})
	}
}

func TestFailedOpenLaunchWithoutAProcessListIsNotReportedClosed(t *testing.T) {
	for _, engine := range []browser.Engine{browser.EngineChromium, browser.EngineElectron} {
		t.Run(string(engine), func(t *testing.T) {
			in := buildLaunchOpen(t, engine)
			h := newFakeHome(t)
			c := newOpenChild(t, in.Executable, "own")
			lo := browser.LaunchOptions{Options: h.options(), URL: "about:blank", LaunchTimeout: 20 * time.Second}
			lo.Processes = func(context.Context) ([]byte, error) { return nil, errors.New("no process list here") }
			b, err := browser.Launch(context.Background(), in, lo)
			if b != nil || err == nil || !strings.Contains(err.Error(), "couldn't verify that Fake Browser closed") {
				t.Fatalf("a cleanup that can't read the process list reported: %v", err)
			}
			if pid := c.pid(t); !runningAs(pid, c.exe) {
				t.Fatalf("process %d was stopped without a process list to find it in", pid)
			}
		})
	}
}
