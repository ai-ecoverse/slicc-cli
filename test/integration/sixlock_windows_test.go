package integration

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/ai-ecoverse/slicc-cli/internal/browser"
	"golang.org/x/sys/windows"
)

func lockHolderToken(t *testing.T) syscall.Token {
	t.Helper()
	admins, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		t.Fatal(err)
	}
	member, err := windows.Token(0).IsMember(admins)
	if err != nil {
		t.Fatal(err)
	}
	if !member {
		return 0
	}
	var current, restricted windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_DUPLICATE|windows.TOKEN_QUERY|windows.TOKEN_ASSIGN_PRIMARY, &current); err != nil {
		t.Fatal(err)
	}
	defer current.Close()
	deny := windows.SIDAndAttributes{Sid: admins}
	create := windows.NewLazySystemDLL("advapi32.dll").NewProc("CreateRestrictedToken")
	const disableMaxPrivilege = 1
	if ok, _, err := create.Call(uintptr(current), disableMaxPrivilege, 1, uintptr(unsafe.Pointer(&deny)), 0, 0, 0, 0, uintptr(unsafe.Pointer(&restricted))); ok == 0 {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = restricted.Close() })
	return syscall.Token(restricted)
}

func startLockHolder(t *testing.T, exe string, token syscall.Token, mode, lock string) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, exe, mode, lock)
	cmd.SysProcAttr = &syscall.SysProcAttr{Token: token}
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	})
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || strings.TrimSpace(line) != "ready" {
		t.Fatalf("lock holder did not acquire the file: %v", err)
	}
	return cmd.Process.Pid
}

type unexpectedSixProbe struct{ t *testing.T }

func (p unexpectedSixProbe) RoundTrip(*http.Request) (*http.Response, error) {
	p.t.Error("probed a CDP endpoint without exactly one lock owner")
	return nil, errors.New("unexpected probe")
}

func TestWindowsSixLock(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "lockholder.exe")
	if out, err := exec.Command("go", "build", "-o", exe, "./testdata/lockholder").CombinedOutput(); err != nil {
		t.Fatalf("build lock holder: %v\n%s", err, out)
	}
	token := lockHolderToken(t)
	for _, row := range []struct {
		name string
		mode string
		n    int
	}{
		{"free", "", 0},
		{"chrome", "chrome", 1},
		{"exclusive", "exclusive", 1},
		{"relative", "chrome", 1},
		{"wrong-pid", "chrome", 1},
		{"ambiguous", "reader", 2},
		{"more-than-eight", "reader", 9},
		{"rm-directory-error", "", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := newFakeHome(t)
			dir := filepath.Join(h.root, "six fixture")
			fake := newFakeCDP(t, "Chrome/156.0.8078.48", nil)
			writeFile(t, filepath.Join(dir, browser.ActivePortFile), fake.activePort())
			lock := filepath.Join(dir, "lockfile")
			if row.name == "rm-directory-error" {
				if err := os.Mkdir(lock, 0o700); err != nil {
					t.Fatal(err)
				}
			} else {
				writeFile(t, lock, "")
			}
			pid := os.Getpid()
			for range row.n {
				pid = startLockHolder(t, exe, token, row.mode, lock)
			}
			if row.name == "wrong-pid" {
				pid = os.Getpid()
			}
			fake.answerAsBrowser(pid)
			override := dir
			if row.name == "relative" {
				t.Chdir(h.root)
				override = filepath.Base(dir)
			}
			o := envOptions(h, map[string]string{"SLICC_USER_DATA_DIR": override})
			if row.n != 1 {
				o.Transport = unexpectedSixProbe{t}
			}
			ep, err := browser.ProbeSix(t.Context(), o, browser.SixProfileFor(o, 0).Dir)
			switch {
			case row.name == "free":
				if ep != nil || err != nil {
					t.Fatalf("an unheld file should be free: %v", err)
				}
			case row.n == 1 && row.name != "wrong-pid":
				if err != nil || ep == nil || !ep.Six || ep.CDP != fake.URL {
					t.Fatalf("expected the endpoint reporting the helper PID: %v", err)
				}
			default:
				if ep != nil || !errors.Is(err, browser.ErrSixBusy) {
					t.Fatalf("expected busy and no endpoint: %v", err)
				}
			}
		})
	}
}

func TestWindowsSixAttach(t *testing.T) {
	h := newFakeHome(t)
	dir := t.TempDir()
	b := launchBrowserIn(t, dir, 0, func(cmd *exec.Cmd) func() {
		cmd.Stdout, cmd.Stderr = nil, nil
		return nil
	}, "--remote-debugging-address=127.0.0.1")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "--profile", "six", "--json", "--no-kernel", "--page", pageServer(t).URL+"/")
	cmd.Env = overrideEnv(sixEnv(h, "isolated"), map[string]string{"SLICC_USER_DATA_DIR": dir})
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); _ = cmd.Wait() }()
	events := json.NewDecoder(out)
	for _, kind := range []string{"discovered", "attached"} {
		var e flowEvent
		if err := events.Decode(&e); err != nil || e.Event != kind {
			t.Fatalf("slicc did not emit %s", kind)
		}
		if kind == "attached" && (e.Launched || e.Role != "seven" || e.CDP != b.endpoint) {
			t.Fatal("slicc did not attach to the fixture Chrome")
		}
	}
}
