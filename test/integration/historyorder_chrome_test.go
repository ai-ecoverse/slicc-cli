package integration

import (
	"context"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/cdp"
)

func historyOrderSubscribe(t *testing.T, r *hrChromeLockedOrdinaryResult) *cdp.Subscription {
	t.Helper()
	s := r.host.session
	for _, method := range []string{"Page.enable", "Runtime.enable", "DOM.enable"} {
		if err := s.Call(r.ctx, method, nil, nil); err != nil {
			t.Fatalf("observer %s: %v", method, err)
		}
	}
	if err := s.Call(r.ctx, "DOM.getDocument", map[string]any{"depth": 0}, nil); err != nil {
		t.Fatal(err)
	}
	return s.Client.Subscribe()
}

func historyCheckRestoreOrder(t *testing.T, r *hrChromeLockedOrdinaryResult, sub *cdp.Subscription) {
	t.Helper()
	ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
	defer cancel()
	var o restoreOrder
	for o.commit == 0 || o.persisted == 0 {
		select {
		case <-ctx.Done():
			t.Fatalf("no witnessed BFCache restore: start=%d restore=%d DOM=%d context=%d persisted-pageshow=%d", o.start, o.commit, o.dom, o.world, o.persisted)
		case e, ok := <-sub.Events():
			if !ok {
				t.Fatal("restore observer closed")
			}
			if e.SessionID == r.host.session.ID {
				o.observe(e, r.host.target, r.seven+"/seven-host?restore-order", r.seven)
			}
		}
	}
	t.Logf("observer event positions: start=%d restore=%d DOM=%d context=%d persisted-pageshow=%d", o.start, o.commit, o.dom, o.world, o.persisted)
	if !o.witnessed() {
		t.Fatal("did not observe a traversal start before restored document signals")
	}
}
