//go:build !windows

package integration

import (
	"bufio"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func wizardFiles(t *testing.T, socket bool) (*os.File, *os.File) {
	t.Helper()
	var parent, child *os.File
	if socket {
		fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, fd := range fds {
			unix.CloseOnExec(fd)
			if err := unix.SetNonblock(fd, true); err != nil {
				t.Fatal(err)
			}
		}
		parent = os.NewFile(uintptr(fds[0]), "requester")
		child = os.NewFile(uintptr(fds[1]), "review")
	} else {
		var err error
		child, parent, err = os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _ = parent.Close(); _ = child.Close() })
	return parent, child
}

func (fx *coldFixture) wizardFD(t *testing.T, bin string, file *os.File) *ttyProc {
	t.Helper()
	jkt := fx.jkt
	if jkt == "" {
		jkt = strings.Repeat("A", 43)
	}
	env := overrideEnv(fx.env, map[string]string{"SLICC_LEASE_HUB": fx.hub.srv.URL})
	p := startTTYFiles(t, bin, env, []*os.File{file}, "lease", "review", "--to", "jkt:"+jkt, "--allow", coldOrigin, "--for", "5m", "--pair-fd", "3")
	_ = file.Close()
	return p
}

func (fx *coldFixture) wizardBrowser(t *testing.T, p *ttyProc) {
	t.Helper()
	p.wait(t, 0, "Local browser address")
	p.keys(t, "\x1b[200~"+fx.endpoint+"\x1b[201~\r")
}

func pairCode(t *testing.T, p *ttyProc, f *os.File) string {
	t.Helper()
	p.wait(t, 0, "Connect to the requester")
	if err := f.SetReadDeadline(time.Now()); err != nil {
		t.Fatal(err)
	}
	if n, e := f.Read(make([]byte, 1)); n != 0 || !errors.Is(e, os.ErrDeadlineExceeded) {
		t.Fatalf("pairing stream used before Connect: n=%d err=%v", n, e)
	}
	if err := f.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	p.keys(t, "\r")
	line, err := bufio.NewReader(f).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	pin := strings.TrimSuffix(line, "\n")
	d, err := hex.DecodeString(pin)
	if err != nil || len(d) != 32 {
		t.Fatal("expected one full SHA-256 broker fingerprint")
	}
	return pin
}

func TestLeaseWizardPairFDRefusals(t *testing.T) {
	for _, tc := range []struct {
		name   string
		socket bool
		closed bool
	}{{"Pipe", false, false}, {"WrongHub", true, false}, {"ClosedSocket", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newColdFixture(t, false)
			peer, fd := wizardFiles(t, tc.socket)
			wrong := "slicc-pair-v1:" + fx.seven + ":https://different.example/join/private-row"
			if !tc.socket {
				if _, err := fmt.Fprintln(peer, wrong); err != nil {
					t.Fatal(err)
				}
			}
			p := fx.wizardFD(t, binary, fd)
			fx.wizardBrowser(t, p)
			if tc.socket {
				pairCode(t, p, peer)
				if tc.closed {
					_ = peer.Close()
				} else if _, err := fmt.Fprintln(peer, wrong); err != nil {
					t.Fatal(err)
				}
			} else {
				p.wait(t, 0, "already filled in")
				p.keys(t, "\r")
			}
			if !tc.closed {
				p.wait(t, 0, "this reply is not for")
				if !tc.socket {
					p.keys(t, "\x03")
				}
			}
			p.exit(t, 1, 10*time.Second)
			if tc.closed && !strings.Contains(p.text(), "no complete pairing reply") {
				t.Fatalf("unexpected close result: %s", p.text())
			}
			if strings.Contains(p.text(), "private-row") || fx.conns.Load() != 0 || len(coldEntries(t)) != 0 {
				t.Fatal("refusal exposed the reply, contacted the hub or started a broker")
			}
		})
	}
}

func shortDiscoveryBuild(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "cmd", "slicc", "lease.go")
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	const old = "leaseDiscovery     = 5 * time.Minute"
	if strings.Count(string(src), old) != 1 {
		t.Fatal("missing five-minute discovery bound")
	}
	tmp := t.TempDir()
	replacement := filepath.Join(tmp, "lease.go")
	if err = os.WriteFile(replacement, []byte(strings.Replace(string(src), old, "leaseDiscovery = 3 * time.Second", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	overlay := hsOverlay(t, tmp, map[string]string{path: replacement})
	out := filepath.Join(tmp, "slicc")
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "build", "-overlay", overlay, "-o", out, "./cmd/slicc")
	cmd.Dir = root
	if b, e := cmd.CombinedOutput(); e != nil {
		t.Fatalf("short wait build: %v: %s", e, b)
	}
	return out
}

func TestLeaseWizardWaitOnPairedBroker(t *testing.T) {
	bin := shortDiscoveryBuild(t)
	for _, name := range []string{"KeepWaitingSocket", "CancelPipe"} {
		t.Run(name, func(t *testing.T) {
			fx := newColdFixture(t, true)
			socket := name == "KeepWaitingSocket"
			peer, fd := wizardFiles(t, socket)
			reply := "slicc-pair-v1:" + fx.seven + ":" + fx.hub.joinURL(fx.tray)
			if !socket {
				if _, err := fmt.Fprintln(peer, reply); err != nil {
					t.Fatal(err)
				}
			}
			p := fx.wizardFD(t, bin, fd)
			fx.wizardBrowser(t, p)
			var pin string
			if socket {
				pin = pairCode(t, p, peer)
				if _, err := fmt.Fprintln(peer, reply); err != nil {
					t.Fatal(err)
				}
			} else {
				p.wait(t, 0, "already filled in")
				p.keys(t, "\r")
			}
			p.wait(t, 0, "Keep waiting")
			rows := coldEntries(t)
			if len(rows) != 1 || rows[0].Status == nil {
				t.Fatal("expected one paired broker")
			}
			row := rows[0]
			if socket && row.Status.Device != pin {
				t.Fatal("fingerprint on the inherited stream differed from the broker's")
			}
			if got := wizardList(t, row.Path); len(got.Active) != 0 || len(got.Pending) != 0 {
				t.Fatal("timeout changed grants or requests")
			}
			if socket {
				fx.page.waitUp(t, "")
				fx.pending(t, "leaseTest", 300)
				p.keys(t, "w")
				p.wait(t, 0, "Allow for 5 minutes")
				next := coldEntries(t)
				if len(next) != 1 || next[0].PID != row.PID || len(wizardList(t, row.Path).Active) != 0 {
					t.Fatal("Keep waiting changed the broker or approved the request")
				}
				p.keys(t, "d")
				p.exit(t, 0, 10*time.Second)
			} else {
				p.keys(t, "q")
				p.exit(t, 1, 10*time.Second)
			}
			gone(t)
			fx.secretsHidden(t, p)
		})
	}
}
