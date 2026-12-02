//go:build !windows

package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSignedLeaseRunningBrowserPicker(t *testing.T) {
	fx := newColdFixture(t, false)
	dir := t.TempDir()
	ps := `#!/bin/sh
printf '%s\n' '4411 /fixture/chrome --remote-debugging-port=41321 --user-data-dir=/fixture/work' '4412 /fixture/chrome --remote-debugging-port=41322 --user-data-dir=/fixture/personal'
`
	if err := os.WriteFile(filepath.Join(dir, "ps"), []byte(ps), 0700); err != nil {
		t.Fatal(err)
	}
	env := overrideEnv(fx.env, map[string]string{"PATH": dir + string(os.PathListSeparator) + os.Getenv("PATH"), "SLICC_DISCOVERY": "", "SLICC_LEASE_HUB": fx.hub.srv.URL})
	start := func() *ttyProc {
		return startTTY(t, env, "lease", "review", "--to", "jkt:"+strings.Repeat("A", 43), "--allow", coldOrigin, "--for", "5m")
	}
	p := start()
	p.wait(t, 0, "Enter an address manually")
	p.keys(t, "j\r")
	if s := p.wait(t, 0, "Requester’s pairing reply (hidden)"); !strings.Contains(s, "personal") || strings.Contains(s, "Local link label:") || strings.Contains(s, coldHubPrompt) {
		t.Fatal("wrong browser or unexpected setup prompt")
	}
	p.keys(t, "\x1b[200~not-a-pair-reply\x1b[201~\r")
	p.wait(t, 0, "paste the whole pairing reply")
	p.keys(t, "\x1b[200~slicc-pair-v1:"+strings.Repeat("1", 64)+":https://wrong.example/join/secret\x1b[201~\r")
	p.wait(t, 0, "this reply is not for")
	p.keys(t, "\x03")
	p.exit(t, 1, 10*time.Second)
	if strings.Contains(p.text(), "/join/secret") || fx.conns.Load() != 0 || len(coldEntries(t)) != 0 {
		t.Fatal("invalid pairing disclosed a secret, dialed the hub or created a broker")
	}
	p = start()
	p.wait(t, 0, "Enter an address manually")
	p.keys(t, "m")
	p.wait(t, 0, "Local browser address")
	p.keys(t, "https://not-a-browser.example\r")
	p.wait(t, 0, "use a local HTTP address and port")
	p.keys(t, fx.endpoint+"\r")
	p.wait(t, 0, "Requester’s pairing reply (hidden)")
	p.keys(t, "\x03")
	p.exit(t, 1, 10*time.Second)
	p = start()
	p.wait(t, 0, "Enter an address manually")
	p.keys(t, "q")
	p.exit(t, 1, 10*time.Second)
}
