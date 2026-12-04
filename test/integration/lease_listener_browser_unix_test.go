//go:build darwin || linux

package integration

import (
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/ctl"
)

func TestLeaseListenerBrowserReviewDeadline(t *testing.T) {
	for _, tc := range []struct{ name, discovery, screen string }{{"running", "", "Enter an address manually"}, {"manual", "isolated", "Local browser address"}} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newColdFixture(t, false)
			dir := t.TempDir()
			ps := `#!/bin/sh
printf '%s\n' '4411 /fixture/chrome --remote-debugging-port=41321 --user-data-dir=/fixture/work'
`
			if e := os.WriteFile(filepath.Join(dir, "ps"), []byte(ps), 0700); e != nil {
				t.Fatal(e)
			}
			ticket := strings.Repeat("a", 24)
			var decisions atomic.Int32
			listener := ctl.NewHolder("lease-listener", "test")
			listener.Answer(ctl.OpReviewShow, func(ctl.Request) map[string]any {
				return map[string]any{"ok": true, "review": map[string]any{"ticket": ticket, "kind": "browser", "until": time.Now().Add(3 * time.Second).UnixMilli(), "origin": "https://worker.example", "thread": "test", "label": "Deadline", "requester": strings.Repeat("A", 43)}}
			})
			listener.Answer(ctl.OpReviewAnswer, func(ctl.Request) map[string]any { decisions.Add(1); return map[string]any{"ok": true} })
			srv, e := ctl.Serve(listener)
			if e != nil {
				t.Fatal(e)
			}
			t.Cleanup(srv.Close)
			env := overrideEnv(fx.env, map[string]string{"PATH": dir + string(os.PathListSeparator) + os.Getenv("PATH"), "SLICC_DISCOVERY": tc.discovery})
			p := startTTY(t, env, "lease", "review", "--pending", ticket)
			p.wait(t, 0, tc.screen)
			p.exit(t, 1, 6*time.Second)
			if !strings.Contains(p.text(), "review expired") || decisions.Load() != 0 {
				t.Fatalf("expired review sent %d decisions: %s", decisions.Load(), p.text())
			}
		})
	}
}
