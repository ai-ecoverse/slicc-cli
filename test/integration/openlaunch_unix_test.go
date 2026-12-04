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
		for _, name := range []string{c.pidFile, c.pidFile + ".1"} {
			raw, err := os.ReadFile(name)
			if err != nil {
				continue
			}
			pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
			if err != nil {
				continue
			}
			for deadline := time.Now().Add(10 * time.Second); runningAs(pid, exe) && time.Now().Before(deadline); {
				time.Sleep(50 * time.Millisecond)
			}
		}
	})
	return c
}

func (c *openChild) pid(t *testing.T) int {
	t.Helper()
	return c.pidAt(t, c.pidFile)
}

func (c *openChild) pidAt(t *testing.T, name string) int {
	t.Helper()
	pid, err := strconv.Atoi(strings.TrimSpace(readFile(t, name)))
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
		t.Run(name+": a process with the same switches but not this launch's mark keeps running", func(t *testing.T) {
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

func TestOpenLaunchOwnsOnlyTheOneProcessWithItsMark(t *testing.T) {
	launch := map[string]func(*testing.T, browser.Installed, browser.LaunchOptions) (*browser.Browser, error){
		"six's profile": func(t *testing.T, in browser.Installed, lo browser.LaunchOptions) (*browser.Browser, error) {
			six := browser.SixProfileFor(lo.Options, 0)
			makeSixTree(t, six.Dir, "")
			return browser.LaunchSix(context.Background(), in, six, lo)
		},
		"a SLICC profile": func(t *testing.T, in browser.Installed, lo browser.LaunchOptions) (*browser.Browser, error) {
			return browser.Launch(context.Background(), in, lo)
		},
		"an Electron app": func(t *testing.T, in browser.Installed, lo browser.LaunchOptions) (*browser.Browser, error) {
			return browser.Launch(context.Background(), in, lo)
		},
	}
	for name, run := range launch {
		engine := browser.EngineChromium
		if name == "an Electron app" {
			engine = browser.EngineElectron
		}
		for _, mode := range []string{"serve", "serve-twice", "serve-foreign"} {
			t.Run(name+", "+mode, func(t *testing.T) {
				in := buildLaunchOpen(t, engine)
				h := newFakeHome(t)
				c := newOpenChild(t, in.Executable, mode)
				lo := browser.LaunchOptions{Options: h.options(), URL: "about:blank", LaunchTimeout: 20 * time.Second}
				lo.Processes = processesOf(in.Executable)
				b, err := run(t, in, lo)
				if err != nil {
					t.Fatalf("launch: %v", err)
				}
				child := c.pid(t)
				want := 0
				if mode == "serve" {
					want = child
				}
				if b.PID != want {
					t.Fatalf("launched as process %d, want %d (the process with this launch's mark %d)", b.PID, want, child)
				}
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				if err := b.Close(ctx); err != nil {
					t.Fatalf("close: %v", err)
				}
				if running := runningAs(child, c.exe); running != (mode == "serve-foreign") {
					t.Fatalf("after close, process %d running: %v", child, running)
				}
				if mode == "serve-twice" {
					if second := c.pidAt(t, c.pidFile+".1"); runningAs(second, c.exe) {
						t.Fatalf("after close, process %d, which carries this launch's mark, is still running", second)
					}
				}
			})
		}
	}
}

func TestFailedDirectLaunchStopsWhatItsWrapperLeftInItsGroup(t *testing.T) {
	helper := buildLaunchOpen(t, browser.EngineChromium)
	wrapper := filepath.Join(t.TempDir(), "chrome-wrapper")
	script := "#!/bin/sh\nLAUNCHOPEN_ROLE=browser \"$WRAPPER_HELPER\" \"$@\" >/dev/null 2>&1 </dev/null &\nwhile [ ! -f \"$LAUNCHOPEN_PID\" ]; do sleep 0.05; done\necho 'forked the browser and exited' >&2\nexit 1\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WRAPPER_HELPER", helper.Executable)
	c := newOpenChild(t, helper.Executable, "own")
	in := helper
	in.Path, in.Executable = wrapper, wrapper
	h := newFakeHome(t)
	lo := browser.LaunchOptions{Options: h.options(), URL: "about:blank", Headless: true, LaunchTimeout: 20 * time.Second}
	b, err := browser.Launch(context.Background(), in, lo)
	if b != nil || err == nil || !strings.Contains(err.Error(), "exited with code 1") {
		t.Fatalf("launch: %v", err)
	}
	child := c.pid(t)
	for deadline := time.Now().Add(5 * time.Second); runningAs(child, c.exe); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("process %d, which the wrapper left in the launch's process group, is still running", child)
		}
	}
}
