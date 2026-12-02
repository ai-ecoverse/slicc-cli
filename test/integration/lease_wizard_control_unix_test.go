//go:build !windows

package integration

import (
	"encoding/json"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/ctl"
	"github.com/ai-ecoverse/slicc-cli/internal/lease"
)

func wizardList(t *testing.T, path string) lease.Snapshot {
	t.Helper()
	var got lease.Snapshot
	if err := json.Unmarshal([]byte(rawCtl(t, path, ctl.OpLeaseList)), &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func checkWarmWizard(t *testing.T, fx *coldFixture, path, firstLease, jkt, request, origin string) {
	t.Helper()
	start := func() *ttyProc {
		return startTTY(t, fx.env, "lease", "review", "--to", "jkt:"+jkt, "--allow", origin, "--for", "10m")
	}
	p := start()
	p.wait(t, 0, "Allow for 10 minutes")
	mark := len(p.text())
	p.keys(t, "\r\t")
	p.wait(t, mark, "›")
	before := wizardList(t, path)
	if len(before.Pending) != 1 || before.Pending[0].Request != request || len(before.Active) != 1 || before.Active[0].Lease != firstLease {
		t.Fatal("Enter changed a grant before the explicit decision")
	}
	p.keys(t, "d")
	p.exit(t, 0, 10*time.Second)
	var outcome string
	fx.page.eval("otherHolder.grant()", &outcome)
	if outcome != "E_DENIED" {
		t.Fatalf("warm Deny returned %q", outcome)
	}
	fx.pendingAt(t, "otherHolder", origin, 600)
	p = start()
	p.wait(t, 0, "Allow for 10 minutes")
	p.keys(t, "a")
	p.wait(t, 0, "Revoke access now")
	fx.page.eval("otherHolder.grant()", &outcome)
	second := outcome
	list := wizardList(t, path)
	i := slices.IndexFunc(list.Active, func(a lease.Active) bool { return a.Lease == second && a.JKT == jkt })
	if i < 0 || len(list.Active) != 2 || firstLease == second {
		t.Fatal("warm Allow did not issue a second distinct grant")
	}
	if remaining := time.Until(time.Unix(list.Active[i].Exp, 0)); remaining < 9*time.Minute || remaining > 10*time.Minute {
		t.Fatalf("wrong deadline: %s left", remaining)
	}
	if !strings.Contains(p.text(), "Access remaining: 9:") && !strings.Contains(p.text(), "Access remaining: 10:00") {
		t.Fatal("Live did not show the ten-minute grant countdown")
	}
	p.keys(t, "r")
	p.exit(t, 0, 10*time.Second)
	after := wizardList(t, path)
	if len(after.Active) != 1 || after.Active[0].Lease != firstLease {
		t.Fatalf("warm revoke did not spare the other grant: %+v", after.Active)
	}
	fx.page.eval("otherHolder.connect()", &outcome)
	if outcome != "E_REVOKED" {
		t.Fatalf("holder reused revoked grant: %q", outcome)
	}
}

func TestLeaseWizardReplaceIdle(t *testing.T) {
	for _, tc := range []struct {
		name, state, change string
		wantStop            bool
	}{
		{"Dialing", ctl.StateDialing, "", true}, {"ReconnectBackoff", ctl.StateReconnecting, "", true},
		{"NowConnected", ctl.StateReconnecting, "connected", false}, {"NewPending", ctl.StateDialing, "pending", false},
		{"NewActive", ctl.StateReconnecting, "active", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newColdFixture(t, false)
			h := ctl.NewHolder("follow", "fixture")
			h.Update(func(st *ctl.Status) { st.Offers = []string{lease.Cap}; st.State = tc.state })
			var changed, stopped atomic.Bool
			for _, op := range []string{ctl.OpLeaseApprove, ctl.OpLeaseDeny, ctl.OpLeaseRevoke} {
				h.Answer(op, func(ctl.Request) map[string]any { return map[string]any{"ok": false} })
			}
			h.Answer(ctl.OpLeaseList, func(ctl.Request) map[string]any {
				s := lease.Snapshot{}
				if changed.Load() {
					switch tc.change {
					case "active":
						s.Active = []lease.Active{{Lease: "other"}}
					case "pending":
						s.Pending = []lease.Pending{{Request: "other"}}
					}
				}
				return map[string]any{"ok": true, "active": s.Active, "pending": s.Pending}
			})
			h.Answer(ctl.OpStop, func(ctl.Request) map[string]any { stopped.Store(true); return map[string]any{"ok": true} })
			srv, err := ctl.Serve(h)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(srv.Close)
			p := startTTY(t, fx.env, "lease", "review", "--to", "jkt:"+strings.Repeat("A", 43), "--allow", coldOrigin, "--for", "5m")
			p.wait(t, 0, "Stop previous pairing and continue")
			changed.Store(true)
			if tc.change == "connected" {
				h.SetState(ctl.StateConnected)
			}
			p.keys(t, "s")
			if tc.wantStop {
				p.wait(t, 0, "Local browser address")
				p.keys(t, "\x03")
			}
			p.exit(t, 1, 10*time.Second)
			if stopped.Load() != tc.wantStop {
				t.Fatalf("stop dispatched=%t, want %t", stopped.Load(), tc.wantStop)
			}
			if !tc.wantStop && (!strings.Contains(p.text(), "not stopped") || strings.Contains(p.text(), "Local browser address")) {
				t.Fatal("continued without a fresh idle route")
			}
		})
	}
}
