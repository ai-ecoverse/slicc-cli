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
	fx.env = overrideEnv(fx.env, map[string]string{"PATH": dir + string(os.PathListSeparator) + os.Getenv("PATH"), "SLICC_DISCOVERY": ""})
	p := fx.review(t)
	p.wait(t, 0, "Choose the browser where you are signed in")
	p.keys(t, "j")
	p.wait(t, 0, "personal")
	p.keys(t, "\r")
	if !strings.Contains(p.wait(t, 0, "Local link label:"), "Selected browser: http://127.0.0.1:41322") {
		t.Fatal("wrong selected session")
	}
	p.keys(t, "bad name!\n")
	p.wait(t, 0, "Try again")
	p.keys(t, "SLICC\n")
	if !strings.Contains(p.wait(t, 0, coldHubPrompt), "Pairing label: slicc") {
		t.Fatal("uppercase label was not accepted")
	}
	p.keys(t, "\n")
	if !strings.Contains(p.wait(t, 0, coldRequesterPrompt), "Broker SHA-256 fingerprint for https://www.sliccy.ai:") {
		t.Fatal("wrong default hub")
	}
	p.keys(t, "\x04")
	p.exit(t, 1, 10*time.Second)
	p = fx.review(t)
	p.wait(t, 0, "Choose the browser where you are signed in")
	p.keys(t, "q")
	p.exit(t, 1, 10*time.Second)
	if !p.saw("browser selection cancelled", "nothing was issued") || len(coldEntries(t)) != 0 {
		t.Fatal("cancel started a broker or advanced review")
	}
}
