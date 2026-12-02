package cdp

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const (
	failedHostTitle = "seven.sliccy.ai"
	failedProtected = "https://seven.sliccy.ai/missing"
	failedOrdinary  = "https://ordinary.test/missing"
	chromeErrorURL  = "chrome-error://chromewebdata/"
)

func failedLoadGuard(t *testing.T) *guard {
	t.Helper()
	o, err := protect.New([]string{"https://seven.sliccy.ai", "https://vault.sliccy.ai"})
	if err != nil {
		t.Fatal(err)
	}
	g := newGuard(o, nil)
	g.relaySession = "RELAY"
	g.targets["OPENER"] = &target{id: "OPENER", typ: "page", url: "https://ordinary.test/"}
	g.sessions["S-OPENER"] = &session{id: "S-OPENER", target: "OPENER", typ: "page"}
	return g
}

func clientPayloads(v browserVerdict) []string {
	var out []string
	if v.forward != nil {
		out = append(out, string(v.forward))
	}
	for _, b := range v.page {
		out = append(out, string(b))
	}
	return out
}

func payloadsContain(ss []string, sub string) bool {
	for _, s := range ss {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func pageStrings(page [][]byte) []string {
	out := make([]string, 0, len(page))
	for _, b := range page {
		out = append(out, string(b))
	}
	return out
}

func chromeErrorCreated(title, opener string) []byte {
	return encode(map[string]any{
		"method": "Target.targetCreated",
		"params": map[string]any{
			"targetInfo": map[string]any{
				"targetId": "POPUP", "type": "page", "url": chromeErrorURL, "title": title, "openerId": opener,
			},
		},
	})
}

func chromeErrorChanged(title, opener string) []byte {
	return encode(map[string]any{
		"method": "Target.targetInfoChanged",
		"params": map[string]any{
			"targetInfo": map[string]any{
				"targetId": "POPUP", "type": "page", "url": chromeErrorURL, "title": title, "openerId": opener,
			},
		},
	})
}

func chromeErrorAttached(title, opener string, waiting bool) []byte {
	return encode(map[string]any{
		"method": "Target.attachedToTarget",
		"params": map[string]any{
			"sessionId": "S-POPUP",
			"targetInfo": map[string]any{
				"targetId": "POPUP", "type": "page", "url": chromeErrorURL, "title": title, "openerId": opener,
			},
			"waitingForDebugger": waiting,
		},
	})
}

func emptyAttached(opener string) []byte {
	return encode(map[string]any{
		"method": "Target.attachedToTarget",
		"params": map[string]any{
			"sessionId":          "S-POPUP",
			"targetInfo":         map[string]any{"targetId": "POPUP", "type": "page", "url": "", "title": "", "openerId": opener},
			"waitingForDebugger": true,
		},
	})
}

func relayChromeErrorChanged(title, opener string) []byte {
	return encode(map[string]any{
		"sessionId": "RELAY",
		"method":    "Target.targetInfoChanged",
		"params": map[string]any{
			"targetInfo": map[string]any{
				"targetId": "POPUP", "type": "page", "url": chromeErrorURL, "title": title, "openerId": opener,
			},
		},
	})
}

func proveFailedLoad(t *testing.T, g *guard, unreachable string) [][]byte {
	t.Helper()
	nt := g.navTargets["POPUP"]
	if nt == nil {
		nt = &navTarget{target: "POPUP", session: "GUARD", ready: make(chan struct{})}
		g.navTargets["POPUP"] = nt
	}
	if nt.session == "" {
		nt.session = "GUARD"
	}
	if pop := g.targets["POPUP"]; pop != nil && pop.url == "" {
		pop.url = chromeErrorURL
	}
	g.beginConfirmLocked(nt)
	check := nt.confirm
	frame := map[string]any{
		"id": "POPUP", "url": chromeErrorURL, "securityOrigin": "://", "unreachableUrl": unreachable,
	}
	raw, _ := json.Marshal(map[string]any{"frameTree": map[string]any{"frame": frame}})
	return g.confirmedTargetLocked(nt, check, nt.revision, 0, message{Result: raw})
}

func assertNoFailedHost(t *testing.T, label string, payloads []string) {
	t.Helper()
	if payloadsContain(payloads, failedHostTitle) || payloadsContain(payloads, failedProtected) {
		t.Fatalf("%s leaked failed-load identity: %v", label, payloads)
	}
}

func TestFailedLoadCreatedBlanksUntilProof(t *testing.T) {
	g := failedLoadGuard(t)
	v := g.fromBrowser(chromeErrorCreated(failedHostTitle, "OPENER"))
	ps := clientPayloads(v)
	assertNoFailedHost(t, "targetCreated", ps)
	if !payloadsContain(ps, `"url":""`) && !payloadsContain(ps, `"url": ""`) {
		if len(ps) == 0 {
			return
		}
		t.Fatalf("pending failed-load listing should blank url: %v", ps)
	}
}

func TestFailedLoadAttachedHoldsUntilProof(t *testing.T) {
	g := failedLoadGuard(t)
	v := g.fromBrowser(chromeErrorAttached(failedHostTitle, "OPENER", false))
	ps := clientPayloads(v)
	if payloadsContain(ps, "attachedToTarget") {
		t.Fatalf("attachedToTarget announced before proof: %v", ps)
	}
	assertNoFailedHost(t, "attach-before-proof", ps)
	if g.held["S-POPUP"] == nil && g.sessions["S-POPUP"] != nil {
		t.Fatal("session admitted before proof")
	}
}

func TestFailedLoadEmptyThenRelayChangedHoldsTitle(t *testing.T) {
	g := failedLoadGuard(t)
	_ = g.fromBrowser(emptyAttached("OPENER"))
	if g.held["S-POPUP"] == nil {
		t.Fatal("empty-url attach was not held")
	}
	v := g.fromBrowser(relayChromeErrorChanged(failedHostTitle, "OPENER"))
	ps := clientPayloads(v)
	if payloadsContain(ps, "attachedToTarget") {
		t.Fatalf("relay change delivered attach before proof: %v", ps)
	}
	assertNoFailedHost(t, "relay-change", ps)
}

func TestFailedLoadEmptyThenNonRelayChangedBlanks(t *testing.T) {
	g := failedLoadGuard(t)
	_ = g.fromBrowser(emptyAttached("OPENER"))
	v := g.fromBrowser(chromeErrorChanged(failedHostTitle, "OPENER"))
	ps := clientPayloads(v)
	assertNoFailedHost(t, "non-relay-change", ps)
	if payloadsContain(ps, "attachedToTarget") {
		t.Fatalf("non-relay change announced attach: %v", ps)
	}
}

func TestFailedLoadProtectedProofHidesWithoutClientAttach(t *testing.T) {
	g := failedLoadGuard(t)
	_ = g.fromBrowser(chromeErrorAttached(failedHostTitle, "OPENER", true))
	_ = proveFailedLoad(t, g, failedProtected)
	page := pageStrings(g.takePendingPageLocked())
	assertSealedListing(t, g, failedProtected, page)
	if g.sessions["S-POPUP"] == nil || g.held["S-POPUP"] != nil || !payloadsContain(page, "attachedToTarget") {
		t.Fatalf("sealed session not published: %v", page)
	}
	v := g.fromBrowser(chromeErrorChanged(failedHostTitle, "OPENER"))
	assertSealedListing(t, g, failedProtected, clientPayloads(v))
}

func TestFailedLoadOrdinaryProofReleasesRealTitle(t *testing.T) {
	g := failedLoadGuard(t)
	_ = g.fromBrowser(chromeErrorAttached("ordinary.test", "OPENER", true))
	_ = proveFailedLoad(t, g, failedOrdinary)
	page := pageStrings(g.takePendingPageLocked())
	if g.targetProtectedLocked("POPUP") {
		t.Fatal("ordinary failed load was protected")
	}
	if g.sessions["S-POPUP"] == nil {
		t.Fatal("ordinary failed load stayed unattachable")
	}
	if !payloadsContain(page, "attachedToTarget") {
		t.Fatalf("ordinary proof did not announce attach: %v", page)
	}
	if !payloadsContain(page, `"title":"ordinary.test"`) && !payloadsContain(page, `"title": "ordinary.test"`) {
		t.Fatalf("ordinary proof lost the real title: %v", page)
	}
}

func TestFailedLoadUnreadableProofDelivers(t *testing.T) {
	g := failedLoadGuard(t)
	_ = g.fromBrowser(chromeErrorAttached(failedHostTitle, "OPENER", true))
	if pop := g.targets["POPUP"]; pop != nil {
		pop.url = chromeErrorURL
	}
	nt := &navTarget{target: "POPUP", session: "GUARD", ready: make(chan struct{})}
	g.navTargets["POPUP"] = nt
	g.beginConfirmLocked(nt)
	check := nt.confirm
	_ = g.confirmedTargetLocked(nt, check, nt.revision, 0, message{Error: json.RawMessage(`{"message":"boom"}`)})
	if g.sessions["S-POPUP"] == nil {
		t.Fatal("an unreadable proof of an error page whose unreachable URL is unknown is ordinary, but its session was not admitted")
	}
	assertFailedLoadOrdinary(t, "unreadable", "", g)
}

func TestFailedLoadDetachWhilePendingLeavesNoClientAttach(t *testing.T) {
	g := failedLoadGuard(t)
	_ = g.fromBrowser(chromeErrorAttached(failedHostTitle, "OPENER", true))
	v := g.fromBrowser([]byte(`{"method":"Target.detachedFromTarget","params":{"sessionId":"S-POPUP","targetId":"POPUP"}}`))
	ps := clientPayloads(v)
	if payloadsContain(ps, "attachedToTarget") || payloadsContain(ps, "detachedFromTarget") {
		t.Fatalf("pending detach raced into client attach pairing: %v", ps)
	}
	if g.sessions["S-POPUP"] != nil || g.held["S-POPUP"] != nil {
		t.Fatal("pending session remained after chrome detach")
	}
}

func TestFailedLoadGetTargetsBlanksPending(t *testing.T) {
	g := failedLoadGuard(t)
	_ = g.fromBrowser(chromeErrorCreated(failedHostTitle, "OPENER"))
	raw, _ := json.Marshal(map[string]any{
		"id": 1,
		"result": map[string]any{
			"targetInfos": []any{
				map[string]any{"targetId": "OPENER", "type": "page", "url": "https://ordinary.test/", "title": "ok"},
				map[string]any{"targetId": "POPUP", "type": "page", "url": chromeErrorURL, "title": failedHostTitle, "openerId": "OPENER"},
			},
		},
	})
	g.pending[callKey{"", 1}] = kindTargets
	v := g.fromBrowser(raw)
	if v.forward == nil {
		t.Fatal("getTargets reply dropped")
	}
	s := string(v.forward)
	if strings.Contains(s, failedHostTitle) {
		t.Fatalf("getTargets carried failed-load title: %s", s)
	}
}

func TestFailedLoadAttachEventBeforeConfirmReply(t *testing.T) {
	g := failedLoadGuard(t)
	_ = g.fromBrowser(chromeErrorAttached("ordinary.test", "OPENER", true))
	if g.held["S-POPUP"] == nil {
		t.Fatal("attach before confirm was not held")
	}
	if g.sessions["S-POPUP"] != nil {
		t.Fatal("client session admitted before confirm")
	}
	_ = proveFailedLoad(t, g, failedOrdinary)
	page := pageStrings(g.takePendingPageLocked())
	if g.sessions["S-POPUP"] == nil {
		t.Fatal("ordinary proof left target unattachable")
	}
	if !payloadsContain(page, "attachedToTarget") {
		t.Fatalf("attach before confirm never released: %v", page)
	}
}

func TestFailedLoadConfirmReplyBeforeAttachEvent(t *testing.T) {
	g := failedLoadGuard(t)
	_ = g.fromBrowser(chromeErrorCreated("ordinary.test", "OPENER"))
	if pop := g.targets["POPUP"]; pop == nil {
		t.Fatal("missing popup target")
	}
	_ = proveFailedLoad(t, g, failedOrdinary)
	v := g.fromBrowser(chromeErrorAttached("ordinary.test", "OPENER", false))
	ps := clientPayloads(v)
	if g.targetProtectedLocked("POPUP") {
		t.Fatal("ordinary proof was protected")
	}
	if g.sessions["S-POPUP"] == nil && !payloadsContain(ps, "attachedToTarget") {
		t.Fatalf("confirm-before-attach blocked ordinary attach: sessions=%v payloads=%v", g.sessions["S-POPUP"], ps)
	}
	assertNoFailedHost(t, "confirm-before-attach", ps)
}

func reattachChromeError(title string, waiting bool) []byte {
	return encode(map[string]any{
		"method": "Target.attachedToTarget",
		"params": map[string]any{
			"sessionId": "S-POPUP-2",
			"targetInfo": map[string]any{
				"targetId": "POPUP", "type": "page", "url": chromeErrorURL, "title": title, "openerId": "OPENER",
			},
			"waitingForDebugger": waiting,
		},
	})
}

func frameNavigatedChromeError(unreachable string) []byte {
	return encode(map[string]any{
		"sessionId": "GUARD",
		"method":    "Page.frameNavigated",
		"params": map[string]any{
			"frame": map[string]any{
				"id": "POPUP", "url": chromeErrorURL, "securityOrigin": "://", "unreachableUrl": unreachable,
			},
		},
	})
}

func TestFailedLoadOrdinaryThenProtectedBlanks(t *testing.T) {
	g := failedLoadGuard(t)
	_ = g.fromBrowser(chromeErrorAttached("ordinary.test", "OPENER", true))
	_ = proveFailedLoad(t, g, failedOrdinary)
	_ = g.takePendingPageLocked()
	v := g.fromBrowser(chromeErrorChanged(failedHostTitle, "OPENER"))
	assertNoFailedHost(t, "ordinary-then-protected-listing", clientPayloads(v))
	_ = g.fromBrowser(reattachChromeError(failedHostTitle, true))
	if g.sessions["S-POPUP-2"] != nil {
		t.Fatal("second failed load admitted a client session before proof")
	}
	ps := clientPayloads(g.fromBrowser(nil))
	assertNoFailedHost(t, "ordinary-then-protected-hold", ps)
	_ = proveFailedLoad(t, g, failedProtected)
	page := pageStrings(g.takePendingPageLocked())
	assertSealedListing(t, g, failedProtected, page)
	v = g.fromBrowser(chromeErrorChanged(failedHostTitle, "OPENER"))
	assertSealedListing(t, g, failedProtected, clientPayloads(v))
}

func TestFailedLoadProtectedThenOrdinaryReleases(t *testing.T) {
	g := failedLoadGuard(t)
	_ = g.fromBrowser(chromeErrorAttached(failedHostTitle, "OPENER", true))
	_ = proveFailedLoad(t, g, failedProtected)
	_ = g.takePendingPageLocked()
	v := g.fromBrowser(chromeErrorChanged("ordinary.test", "OPENER"))
	ps := clientPayloads(v)
	if payloadsContain(ps, failedHostTitle) {
		t.Fatalf("protected-then-ordinary listing kept prior title: %v", ps)
	}
	_ = g.fromBrowser(reattachChromeError("ordinary.test", true))
	_ = proveFailedLoad(t, g, failedOrdinary)
	page := pageStrings(g.takePendingPageLocked())
	if !payloadsContain(page, "attachedToTarget") {
		t.Fatalf("second ordinary proof did not announce attach: %v", page)
	}
	if !payloadsContain(page, `"title":"ordinary.test"`) && !payloadsContain(page, `"title": "ordinary.test"`) {
		t.Fatalf("second ordinary proof lost the real title: %v", page)
	}
	assertNoFailedHost(t, "protected-then-ordinary", page)
}

func TestFailedLoadTwoFailedLoadsBackToBack(t *testing.T) {
	g := failedLoadGuard(t)
	_ = g.fromBrowser(chromeErrorAttached("ordinary.test", "OPENER", true))
	_ = proveFailedLoad(t, g, failedOrdinary)
	_ = g.takePendingPageLocked()
	v := g.fromBrowser(chromeErrorChanged(failedHostTitle, "OPENER"))
	assertNoFailedHost(t, "back-to-back-first-listing", clientPayloads(v))
	_ = g.fromBrowser(reattachChromeError(failedHostTitle, true))
	_ = proveFailedLoad(t, g, failedProtected)
	assertSealedListing(t, g, failedProtected, pageStrings(g.takePendingPageLocked()))
	v = g.fromBrowser(chromeErrorChanged("ordinary2.test", "OPENER"))
	if payloadsContain(clientPayloads(v), failedHostTitle) {
		t.Fatalf("back-to-back third listing kept prior title: %v", clientPayloads(v))
	}
	_ = g.fromBrowser(reattachChromeError("ordinary2.test", true))
	_ = proveFailedLoad(t, g, "https://ordinary2.test/missing")
	page := pageStrings(g.takePendingPageLocked())
	if !payloadsContain(page, `"title":"ordinary2.test"`) && !payloadsContain(page, `"title": "ordinary2.test"`) {
		t.Fatalf("third failed load lost its title: %v", page)
	}
	assertNoFailedHost(t, "back-to-back-third", page)
}

func TestFailedLoadStaleProofDoesNotReleaseNewDocument(t *testing.T) {
	g := failedLoadGuard(t)
	_ = g.fromBrowser(chromeErrorAttached("ordinary.test", "OPENER", true))
	nt := g.navTargets["POPUP"]
	if nt == nil {
		nt = &navTarget{target: "POPUP", session: "GUARD", ready: make(chan struct{})}
		g.navTargets["POPUP"] = nt
	}
	nt.session = "GUARD"
	g.beginConfirmLocked(nt)
	stale := nt.confirm
	staleRev := nt.revision
	_ = g.fromBrowser(chromeErrorChanged(failedHostTitle, "OPENER"))
	_ = g.fromBrowser(frameNavigatedChromeError(failedProtected))
	assertNoFailedHost(t, "stale-after-nav-listing", clientPayloads(g.fromBrowser(chromeErrorChanged(failedHostTitle, "OPENER"))))
	frame := map[string]any{
		"id": "POPUP", "url": chromeErrorURL, "securityOrigin": "://", "unreachableUrl": failedOrdinary,
	}
	raw, _ := json.Marshal(map[string]any{"frameTree": map[string]any{"frame": frame}})
	_ = g.confirmedTargetLocked(nt, stale, staleRev, 0, message{Result: raw})
	page := pageStrings(g.takePendingPageLocked())
	if payloadsContain(page, "ordinary.test") {
		t.Fatalf("stale ordinary proof released the new document: %v", page)
	}
	assertNoFailedHost(t, "stale-proof", page)
	if g.sessions["S-POPUP"] != nil && payloadsContain(page, "attachedToTarget") {
		t.Fatalf("stale proof admitted attach for the new document: %v", page)
	}
}

func assertSealedListing(t *testing.T, g *guard, failed string, payloads []string) {
	t.Helper()
	if !g.sealedLocked("POPUP") {
		t.Fatal("error page was not sealed")
	}
	safe := redactURL(failed)
	for _, msg := range payloads {
		p, ok := decodeObject([]byte(msg))
		if !ok {
			t.Fatalf("bad message: %s", msg)
		}
		params, _ := p["params"].(map[string]any)
		if info, ok := params["targetInfo"].(map[string]any); ok {
			if info["url"] != safe || info["title"] != safe {
				t.Fatalf("metadata not origin-only for %q: %s", failed, msg)
			}
		}
		if safe != failed && strings.Contains(msg, failed) {
			t.Fatalf("failed URL disclosed: %s", msg)
		}
	}
}

func assertFailedLoadNotOrdinary(t *testing.T, label, unreachable string, g *guard) {
	t.Helper()
	st := g.errorProofOfLocked("POPUP")
	if st == errorProofOrdinary {
		t.Fatalf("%s: unreachable %q released as ordinary", label, unreachable)
	}
	page := pageStrings(g.takePendingPageLocked())
	if payloadsContain(page, `"title":"`+failedHostTitle+`"`) || payloadsContain(page, `"title": "`+failedHostTitle+`"`) {
		t.Fatalf("%s: restored stored title for unreachable %q: %v", label, unreachable, page)
	}
	assertSealedListing(t, g, unreachable, page)
}

func assertFailedLoadOrdinary(t *testing.T, label, unreachable string, g *guard) {
	t.Helper()
	if st := g.errorProofOfLocked("POPUP"); st != errorProofOrdinary {
		t.Fatalf("%s: unreachable %q is not protected, so the failed load is ordinary; proof=%v", label, unreachable, st)
	}
	page := pageStrings(g.takePendingPageLocked())
	if !payloadsContain(page, `"method":"Target.attachedToTarget"`) || !payloadsContain(page, `"title":"`+failedHostTitle+`"`) {
		t.Fatalf("%s: the ordinary failed load for %q was not delivered with its title: %v", label, unreachable, page)
	}
}

func TestFailedLoadVerdictUserinfoProtectedAtOrdinaryDelivered(t *testing.T) {
	g := failedLoadGuard(t)
	_ = g.fromBrowser(chromeErrorAttached(failedHostTitle, "OPENER", true))
	u := "https://seven.sliccy.ai@ordinary.test/missing"
	_ = proveFailedLoad(t, g, u)
	assertFailedLoadOrdinary(t, "userinfo-protected-at-ordinary", u, g)
}

func TestFailedLoadVerdictAboutBlankDelivered(t *testing.T) {
	g := failedLoadGuard(t)
	_ = g.fromBrowser(chromeErrorAttached(failedHostTitle, "OPENER", true))
	_ = proveFailedLoad(t, g, "about:blank")
	assertFailedLoadOrdinary(t, "about-blank", "about:blank", g)
}

func TestFailedLoadVerdictAboutSrcdocDelivered(t *testing.T) {
	g := failedLoadGuard(t)
	_ = g.fromBrowser(chromeErrorAttached(failedHostTitle, "OPENER", true))
	_ = proveFailedLoad(t, g, "about:srcdoc")
	assertFailedLoadOrdinary(t, "about-srcdoc", "about:srcdoc", g)
}

func TestFailedLoadVerdictDataURLDelivered(t *testing.T) {
	g := failedLoadGuard(t)
	_ = g.fromBrowser(chromeErrorAttached(failedHostTitle, "OPENER", true))
	_ = proveFailedLoad(t, g, "data:text/html,hi")
	assertFailedLoadOrdinary(t, "data-url", "data:text/html,hi", g)
}

func TestFailedLoadVerdictJavascriptURLDelivered(t *testing.T) {
	g := failedLoadGuard(t)
	_ = g.fromBrowser(chromeErrorAttached(failedHostTitle, "OPENER", true))
	_ = proveFailedLoad(t, g, "javascript:alert(1)")
	assertFailedLoadOrdinary(t, "javascript-url", "javascript:alert(1)", g)
}

func TestFailedLoadVerdictEmptyUnreachableDelivered(t *testing.T) {
	g := failedLoadGuard(t)
	_ = g.fromBrowser(chromeErrorAttached(failedHostTitle, "OPENER", true))
	_ = proveFailedLoad(t, g, "")
	assertFailedLoadOrdinary(t, "empty-unreachable", "", g)
}

func TestFailedLoadVerdictControlFormsStayHidden(t *testing.T) {
	controls := []struct {
		name string
		u    string
	}{
		{"plain-protected", failedProtected},
		{"blob-wrap", "blob:https://seven.sliccy.ai/uuid"},
		{"filesystem-wrap", "filesystem:https://seven.sliccy.ai/temporary/x"},
		{"view-source-wrap", "view-source:https://seven.sliccy.ai/missing"},
		{"userinfo-ordinary-at-protected", "https://ordinary@seven.sliccy.ai/missing"},
		{"encoded-at-hostish", "https://seven.sliccy.ai%40ordinary.test/missing"},
		{"uppercase-host", "HTTPS://SEVEN.SLICCY.AI/missing"},
		{"trailing-dot-host", "https://seven.sliccy.ai./missing"},
		{"default-https-port", "https://seven.sliccy.ai:443/missing"},
		{"nondefault-port", "https://seven.sliccy.ai:80/missing"},
		{"http-scheme", "http://seven.sliccy.ai/missing"},
	}
	for _, c := range controls {
		t.Run(c.name, func(t *testing.T) {
			g := failedLoadGuard(t)
			_ = g.fromBrowser(chromeErrorAttached(failedHostTitle, "OPENER", true))
			_ = proveFailedLoad(t, g, c.u)
			assertFailedLoadNotOrdinary(t, c.name, c.u, g)
		})
	}
}

func TestFailedLoadStaleErrorReplyKeepsNewHold(t *testing.T) {
	g := failedLoadGuard(t)
	_ = g.fromBrowser(chromeErrorAttached(failedHostTitle, "OPENER", true))
	nt := g.navTargets["POPUP"]
	if nt == nil {
		nt = &navTarget{target: "POPUP", session: "GUARD", ready: make(chan struct{})}
		g.navTargets["POPUP"] = nt
	}
	nt.session = "GUARD"
	g.beginConfirmLocked(nt)
	check := nt.confirm
	rev := nt.revision
	genAtConfirm := check.failedLoadGen
	if g.held["S-POPUP"] == nil {
		t.Fatal("expected held session")
	}
	g.errorProofGen["POPUP"] = genAtConfirm + 1
	g.setErrorProofLocked("POPUP", errorProofPending)
	_ = g.confirmedTargetLocked(nt, check, rev, 0, message{Error: json.RawMessage(`{"message":"stale"}`)})
	if g.errorProofOfLocked("POPUP") == errorProofFailed && g.held["S-POPUP"] == nil {
		t.Fatalf("stale error reply hid the hold despite generation bump: state=%d", g.errorProofOfLocked("POPUP"))
	}
}

func chromeErrorChangedURL(title, url, opener string) []byte {
	return encode(map[string]any{
		"method": "Target.targetInfoChanged",
		"params": map[string]any{
			"targetInfo": map[string]any{
				"targetId": "POPUP", "type": "page", "url": url, "title": title, "openerId": opener,
			},
		},
	})
}

func frameNavigatedChromeErrorTyped(unreachable, navType string) []byte {
	return encode(map[string]any{
		"sessionId": "GUARD",
		"method":    "Page.frameNavigated",
		"params": map[string]any{
			"type": navType,
			"frame": map[string]any{
				"id": "POPUP", "url": chromeErrorURL, "securityOrigin": "://", "unreachableUrl": unreachable,
			},
		},
	})
}

func TestFailedLoadBfcacheRestoreResetsProof(t *testing.T) {
	g := failedLoadGuard(t)
	_ = g.fromBrowser(chromeErrorCreated("ordinary.test", "OPENER"))
	delete(g.navTargets, "POPUP")
	g.setErrorProofLocked("POPUP", errorProofOrdinary)
	g.errorTitles["POPUP"] = "ordinary.test"
	gen0 := g.errorProofGenOfLocked("POPUP")
	g.sessions["GUARD"] = &session{id: "GUARD", target: "POPUP", typ: "page"}
	_ = g.fromBrowser(frameNavigatedChromeErrorTyped(failedProtected, "BackForwardCacheRestore"))
	if g.errorProofOfLocked("POPUP") == errorProofOrdinary && g.errorProofGenOfLocked("POPUP") == gen0 {
		t.Fatalf("bfcache restore left settled ordinary proof in place: state=%d gen=%d", g.errorProofOfLocked("POPUP"), g.errorProofGenOfLocked("POPUP"))
	}
}

func TestFailedLoadSameURLReloadResetsProof(t *testing.T) {
	g := failedLoadGuard(t)
	_ = g.fromBrowser(chromeErrorCreated(failedHostTitle, "OPENER"))
	delete(g.navTargets, "POPUP")
	g.setErrorProofLocked("POPUP", errorProofProtected)
	g.errorTitles["POPUP"] = failedHostTitle
	gen0 := g.errorProofGenOfLocked("POPUP")
	g.sessions["GUARD"] = &session{id: "GUARD", target: "POPUP", typ: "page"}
	_ = g.fromBrowser(frameNavigatedChromeErrorTyped(failedProtected, ""))
	if g.errorProofOfLocked("POPUP") == errorProofProtected && g.errorProofGenOfLocked("POPUP") == gen0 {
		t.Fatalf("same-url reload left settled protected proof in place: state=%d gen=%d", g.errorProofOfLocked("POPUP"), g.errorProofGenOfLocked("POPUP"))
	}
}

func TestFailedLoadHistoryRestoreResetsProof(t *testing.T) {
	g := failedLoadGuard(t)
	_ = g.fromBrowser(chromeErrorCreated("ordinary.test", "OPENER"))
	delete(g.navTargets, "POPUP")
	g.setErrorProofLocked("POPUP", errorProofOrdinary)
	g.errorTitles["POPUP"] = "ordinary.test"
	gen0 := g.errorProofGenOfLocked("POPUP")
	g.sessions["GUARD"] = &session{id: "GUARD", target: "POPUP", typ: "page"}
	_ = g.fromBrowser(frameNavigatedChromeErrorTyped(failedOrdinary, "Navigation"))
	if g.errorProofOfLocked("POPUP") == errorProofOrdinary && g.errorProofGenOfLocked("POPUP") == gen0 {
		t.Fatalf("history restore left settled ordinary proof in place: state=%d gen=%d", g.errorProofOfLocked("POPUP"), g.errorProofGenOfLocked("POPUP"))
	}
}

func TestFailedLoadDestroyClearsProofMaps(t *testing.T) {
	g := failedLoadGuard(t)
	_ = g.fromBrowser(chromeErrorAttached(failedHostTitle, "OPENER", true))
	_ = proveFailedLoad(t, g, failedProtected)
	_ = g.takePendingPageLocked()
	if g.errorProofOfLocked("POPUP") == errorProofNone {
		t.Fatal("expected settled proof before destroy")
	}
	g.errorTitles["POPUP"] = failedHostTitle
	g.destroyedLocked("POPUP")
	if g.errorProofOfLocked("POPUP") != errorProofNone {
		t.Fatalf("destroy left errorProof state=%d", g.errorProofOfLocked("POPUP"))
	}
	if g.errorProofGenOfLocked("POPUP") != 0 {
		t.Fatalf("destroy left errorProofGen=%d", g.errorProofGenOfLocked("POPUP"))
	}
	if g.errorTitles["POPUP"] != "" {
		t.Fatalf("destroy left errorTitles=%q", g.errorTitles["POPUP"])
	}
}

func TestFailedLoadNilHeldDoesNotPanic(t *testing.T) {
	g := failedLoadGuard(t)
	_ = g.fromBrowser(chromeErrorAttached("ordinary.test", "OPENER", true))
	g.held["nil-slot"] = nil
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("nil held entry panicked: %v", r)
		}
	}()
	_ = proveFailedLoad(t, g, failedOrdinary)
}

func assertClientSeesOnlyFailedOrigin(t *testing.T, label string, raw []byte, failedFull string) {
	t.Helper()
	s := string(raw)
	if strings.Contains(s, "/missing") || strings.Contains(s, "?q=") || strings.Contains(s, "#frag") || strings.Contains(s, "secret") {
		t.Fatalf("%s carried more than the failed origin: %s", label, s)
	}
	for _, key := range []string{"title", "name", "windowName", "suggestedFilename"} {
		if strings.Contains(s, `"`+key+`":"`+failedHostTitle+`"`) || strings.Contains(s, `"`+key+`": "`+failedHostTitle+`"`) {
			t.Fatalf("%s carried a failed-load %s: %s", label, key, s)
		}
	}
	if strings.Contains(s, `filename=\"`+failedHostTitle) || strings.Contains(s, `filename="`+failedHostTitle) || strings.Contains(s, "filename="+failedHostTitle) {
		t.Fatalf("%s carried a failed-load download filename: %s", label, s)
	}
	_ = failedFull
}

func attachedFailedLoadGuard(t *testing.T, failedFull string, protected bool) *guard {
	t.Helper()
	g := failedLoadGuard(t)
	_ = g.fromBrowser(encode(map[string]any{
		"method": "Target.attachedToTarget",
		"params": map[string]any{
			"sessionId":          "S-POPUP",
			"targetInfo":         map[string]any{"targetId": "POPUP", "type": "page", "url": "https://ordinary.test/", "title": "ok", "openerId": "OPENER"},
			"waitingForDebugger": false,
		},
	}))
	if g.sessions["S-POPUP"] == nil {
		t.Fatal("ordinary attach missing")
	}
	if g.navTargets["POPUP"] == nil {
		nt := &navTarget{target: "POPUP", session: "GUARD", ready: make(chan struct{})}
		g.navTargets["POPUP"] = nt
		g.navSessions["GUARD"] = nt
	}
	_ = g.fromBrowser(chromeErrorChanged(failedHostTitle, "OPENER"))
	if pop := g.targets["POPUP"]; pop != nil {
		pop.url = chromeErrorURL
	}
	nt := g.navTargets["POPUP"]
	_ = g.fromBrowser(encode(map[string]any{
		"sessionId": "GUARD",
		"method":    "Page.frameNavigated",
		"params": map[string]any{
			"frame": map[string]any{"id": "POPUP", "url": chromeErrorURL, "securityOrigin": "://", "unreachableUrl": failedFull},
		},
	}))
	if protected {
		g.setErrorProofLocked("POPUP", errorProofProtected)
	} else {
		g.setErrorProofLocked("POPUP", errorProofPending)
	}
	g.errorTitles["POPUP"] = failedHostTitle
	if nt.errorURL == "" {
		nt.errorURL = failedFull
	}
	if len(nt.failedURLs) == 0 {
		nt.failedURLs = []string{failedFull}
	}
	return g
}

func TestFailedLoadAttachedSessionPathsStayAtOrigin(t *testing.T) {
	failedFull := "https://seven.sliccy.ai/missing?q=secret#frag"
	type row struct {
		name string
		via  string
		raw  func(g *guard) []byte
	}
	rows := []row{
		{"Page.frameNavigated", "scrub", func(g *guard) []byte {
			return encode(map[string]any{"sessionId": "S-POPUP", "method": "Page.frameNavigated", "params": map[string]any{
				"frame": map[string]any{"id": "POPUP", "url": chromeErrorURL, "name": failedHostTitle, "securityOrigin": "https://seven.sliccy.ai", "unreachableUrl": failedFull},
			}})
		}},
		{"Page.windowOpen", "scrub", func(g *guard) []byte {
			return encode(map[string]any{"sessionId": "S-POPUP", "method": "Page.windowOpen", "params": map[string]any{
				"url": failedFull, "windowName": failedHostTitle, "windowFeatures": []any{"noopener"}, "userGesture": true,
			}})
		}},
		{"Page.downloadWillBegin", "scrub", func(g *guard) []byte {
			return encode(map[string]any{"sessionId": "S-POPUP", "method": "Page.downloadWillBegin", "params": map[string]any{
				"frameId": "POPUP", "guid": "dl1", "url": failedFull, "suggestedFilename": failedHostTitle,
			}})
		}},
		{"Browser.downloadWillBegin", "scrub", func(g *guard) []byte {
			return encode(map[string]any{"method": "Browser.downloadWillBegin", "params": map[string]any{
				"frameId": "POPUP", "guid": "dl2", "url": failedFull, "suggestedFilename": failedHostTitle,
			}})
		}},
		{"Network.contentDispositionFilename", "scrub", func(g *guard) []byte {
			return encode(map[string]any{"sessionId": "S-POPUP", "method": "Network.responseReceived", "params": map[string]any{
				"requestId": "r-cd", "response": map[string]any{
					"url": failedFull,
					"headers": map[string]any{
						"content-disposition": "attachment; filename=\"" + failedHostTitle + "\"",
					},
				},
			}})
		}},
		{"Page.frameStartedNavigating", "scrub", func(g *guard) []byte {
			return encode(map[string]any{"sessionId": "S-POPUP", "method": "Page.frameStartedNavigating", "params": map[string]any{
				"frameId": "POPUP", "url": failedFull,
			}})
		}},
		{"Page.getFrameTree", "scrub", func(g *guard) []byte {
			raw, _ := json.Marshal(map[string]any{"sessionId": "S-POPUP", "id": 21, "result": map[string]any{
				"frameTree": map[string]any{"frame": map[string]any{"id": "POPUP", "url": chromeErrorURL, "unreachableUrl": failedFull}},
			}})
			return raw
		}},
		{"Page.getNavigationHistory", "scrub", func(g *guard) []byte {
			raw, _ := json.Marshal(map[string]any{"sessionId": "S-POPUP", "id": 22, "result": map[string]any{
				"currentIndex": 0,
				"entries":      []any{map[string]any{"id": 1, "url": failedFull, "userTypedURL": failedFull, "title": failedHostTitle}},
			}})
			return raw
		}},
		{"Target.targetInfoChanged", "fromBrowser", func(g *guard) []byte {
			return chromeErrorChanged(failedHostTitle, "OPENER")
		}},
		{"Target.getTargetInfo", "fromBrowser", func(g *guard) []byte {
			g.pending[callKey{"", 23}] = kindTargetInfo
			raw, _ := json.Marshal(map[string]any{"id": 23, "result": map[string]any{
				"targetInfo": map[string]any{"targetId": "POPUP", "type": "page", "url": chromeErrorURL, "title": failedHostTitle},
			}})
			return raw
		}},
		{"Target.getTargets", "fromBrowser", func(g *guard) []byte {
			g.pending[callKey{"", 24}] = kindTargets
			raw, _ := json.Marshal(map[string]any{"id": 24, "result": map[string]any{
				"targetInfos": []any{map[string]any{"targetId": "POPUP", "type": "page", "url": chromeErrorURL, "title": failedHostTitle}},
			}})
			return raw
		}},
		{"DOM.getDocument", "scrub", func(g *guard) []byte {
			raw, _ := json.Marshal(map[string]any{"sessionId": "S-POPUP", "id": 25, "result": map[string]any{
				"root": map[string]any{"nodeId": 1, "documentURL": failedFull, "baseURL": failedFull},
			}})
			return raw
		}},
		{"Runtime.evaluate", "scrub", func(g *guard) []byte {
			raw, _ := json.Marshal(map[string]any{"sessionId": "S-POPUP", "id": 26, "result": map[string]any{
				"result": map[string]any{"type": "string", "value": failedFull},
			}})
			return raw
		}},
		{"Network.requestWillBeSent", "scrub", func(g *guard) []byte {
			return encode(map[string]any{"sessionId": "S-POPUP", "method": "Network.requestWillBeSent", "params": map[string]any{
				"requestId": "r1", "documentURL": failedFull, "request": map[string]any{"url": failedFull},
			}})
		}},
		{"Network.responseReceivedExtraInfo", "scrub", func(g *guard) []byte {
			return encode(map[string]any{"sessionId": "S-POPUP", "method": "Network.responseReceivedExtraInfo", "params": map[string]any{
				"requestId": "r1", "headers": map[string]any{"location": failedFull},
			}})
		}},
		{"Network.loadingFailed", "scrub", func(g *guard) []byte {
			return encode(map[string]any{"sessionId": "S-POPUP", "method": "Network.loadingFailed", "params": map[string]any{
				"requestId": "r1", "errorText": "net::ERR_NAME_NOT_RESOLVED", "type": "Document",
			}})
		}},
		{"Page.getResourceTree", "scrub", func(g *guard) []byte {
			raw, _ := json.Marshal(map[string]any{"sessionId": "S-POPUP", "id": 27, "result": map[string]any{
				"frameTree": map[string]any{"frame": map[string]any{"id": "POPUP", "url": chromeErrorURL, "unreachableUrl": failedFull}, "resources": []any{map[string]any{"url": failedFull}}},
			}})
			return raw
		}},
		{"Runtime.consoleAPICalled", "scrub", func(g *guard) []byte {
			return encode(map[string]any{"sessionId": "S-POPUP", "method": "Runtime.consoleAPICalled", "params": map[string]any{
				"type": "log", "args": []any{map[string]any{"type": "string", "value": "go " + failedFull}},
			}})
		}},
		{"Log.entryAdded", "scrub", func(g *guard) []byte {
			return encode(map[string]any{"sessionId": "S-POPUP", "method": "Log.entryAdded", "params": map[string]any{
				"entry": map[string]any{"text": "Navigate to " + failedFull, "url": failedFull},
			}})
		}},
	}
	for _, phase := range []string{"pending", "protected"} {
		for _, r := range rows {
			name := phase + "/" + r.name
			t.Run(name, func(t *testing.T) {
				g := attachedFailedLoadGuard(t, failedFull, phase == "protected")
				raw := r.raw(g)
				if r.via == "fromBrowser" {
					v := g.fromBrowser(raw)
					if v.forward != nil {
						assertClientSeesOnlyFailedOrigin(t, name, g.scrub(append([]byte(nil), v.forward...)), failedFull)
						return
					}
					for _, p := range v.page {
						assertClientSeesOnlyFailedOrigin(t, name, g.scrub(append([]byte(nil), p...)), failedFull)
					}
					return
				}
				assertClientSeesOnlyFailedOrigin(t, name, g.scrub(append([]byte(nil), raw...)), failedFull)
			})
		}
	}
}

func TestFailedLoadOrdinaryKeepsRealTitles(t *testing.T) {
	g := failedLoadGuard(t)
	_ = g.fromBrowser(chromeErrorAttached("ordinary.test", "OPENER", true))
	_ = proveFailedLoad(t, g, failedOrdinary)
	_ = g.takePendingPageLocked()
	if g.sessions["S-POPUP"] == nil {
		t.Fatal("ordinary proof left no client session")
	}
	if g.errorProofOfLocked("POPUP") != errorProofOrdinary {
		t.Fatalf("want ordinary proof, got %d", g.errorProofOfLocked("POPUP"))
	}
	nav := encode(map[string]any{"sessionId": "S-POPUP", "method": "Page.frameNavigated", "params": map[string]any{
		"frame": map[string]any{"id": "POPUP", "url": chromeErrorURL, "name": "ordinary.test", "securityOrigin": "://", "unreachableUrl": failedOrdinary},
	}})
	out := string(g.scrub(append([]byte(nil), nav...)))
	if !strings.Contains(out, `"name":"ordinary.test"`) && !strings.Contains(out, `"name": "ordinary.test"`) {
		t.Fatalf("ordinary frame.name was blanked: %s", out)
	}
	hist, _ := json.Marshal(map[string]any{"sessionId": "S-POPUP", "id": 31, "result": map[string]any{
		"currentIndex": 0,
		"entries":      []any{map[string]any{"id": 1, "url": failedOrdinary, "userTypedURL": failedOrdinary, "title": "ordinary.test"}},
	}})
	hout := string(g.scrub(hist))
	if !strings.Contains(hout, `"title":"ordinary.test"`) && !strings.Contains(hout, `"title": "ordinary.test"`) {
		t.Fatalf("ordinary history title was blanked: %s", hout)
	}
	openEvt := encode(map[string]any{"sessionId": "S-POPUP", "method": "Page.windowOpen", "params": map[string]any{
		"url": failedOrdinary, "windowName": "ordinary.test", "windowFeatures": []any{"noopener"}, "userGesture": true,
	}})
	oout := string(g.scrub(append([]byte(nil), openEvt...)))
	if !strings.Contains(oout, `"windowName":"ordinary.test"`) && !strings.Contains(oout, `"windowName": "ordinary.test"`) {
		t.Fatalf("ordinary windowName was blanked: %s", oout)
	}
	dl := encode(map[string]any{"sessionId": "S-POPUP", "method": "Page.downloadWillBegin", "params": map[string]any{
		"frameId": "POPUP", "guid": "dl-ord", "url": failedOrdinary, "suggestedFilename": "ordinary.test",
	}})
	dout := string(g.scrub(append([]byte(nil), dl...)))
	if !strings.Contains(dout, `"suggestedFilename":"ordinary.test"`) && !strings.Contains(dout, `"suggestedFilename": "ordinary.test"`) {
		t.Fatalf("ordinary suggestedFilename was blanked: %s", dout)
	}
	v := g.fromBrowser(chromeErrorChanged("ordinary.test", "OPENER"))
	ps := clientPayloads(v)
	if !payloadsContain(ps, `"title":"ordinary.test"`) && !payloadsContain(ps, `"title": "ordinary.test"`) {
		t.Fatalf("ordinary targetInfo title was blanked: %v", ps)
	}
}

func TestFailedLoadOrdinaryShapeFieldsUntouched(t *testing.T) {
	solo := failedLoadGuard(t)
	_ = solo.fromBrowser(encode(map[string]any{
		"method": "Target.attachedToTarget",
		"params": map[string]any{
			"sessionId":          "S-ORD",
			"targetInfo":         map[string]any{"targetId": "ORD", "type": "page", "url": "https://ordinary.test/docs", "title": "Docs"},
			"waitingForDebugger": false,
		},
	}))
	if solo.sessions["S-ORD"] == nil {
		t.Fatal("ordinary session missing")
	}
	assertOrdinaryShapeUntouched(t, "solo", solo)

	sib := failedLoadGuard(t)
	_ = sib.fromBrowser(encode(map[string]any{
		"method": "Target.attachedToTarget",
		"params": map[string]any{
			"sessionId":          "S-ORD",
			"targetInfo":         map[string]any{"targetId": "ORD", "type": "page", "url": "https://ordinary.test/docs", "title": "Docs"},
			"waitingForDebugger": false,
		},
	}))
	_ = sib.fromBrowser(encode(map[string]any{
		"method": "Target.attachedToTarget",
		"params": map[string]any{
			"sessionId":          "S-POPUP",
			"targetInfo":         map[string]any{"targetId": "POPUP", "type": "page", "url": "https://ordinary.test/", "title": "ok", "openerId": "OPENER"},
			"waitingForDebugger": false,
		},
	}))
	if sib.navTargets["POPUP"] == nil {
		nt := &navTarget{target: "POPUP", session: "GUARD", ready: make(chan struct{})}
		sib.navTargets["POPUP"] = nt
		sib.navSessions["GUARD"] = nt
	}
	_ = sib.fromBrowser(chromeErrorChanged(failedHostTitle, "OPENER"))
	if pop := sib.targets["POPUP"]; pop != nil {
		pop.url = chromeErrorURL
	}
	sib.setErrorProofLocked("POPUP", errorProofProtected)
	sib.errorTitles["POPUP"] = failedHostTitle
	if nt := sib.navTargets["POPUP"]; nt != nil {
		nt.errorURL = "https://seven.sliccy.ai/missing?q=secret#frag"
		nt.failedURLs = []string{"https://seven.sliccy.ai/missing?q=secret#frag"}
	}
	assertOrdinaryShapeUntouched(t, "sibling-of-protected-failed", sib)
}

func TestFailedLoadNonWireSnapshotShapeRefused(t *testing.T) {
	g := failedLoadGuard(t)
	_ = g.fromBrowser(encode(map[string]any{
		"method": "Target.attachedToTarget",
		"params": map[string]any{
			"sessionId":          "S-ORD",
			"targetInfo":         map[string]any{"targetId": "ORD", "type": "page", "url": "https://ordinary.test/docs", "title": "Docs"},
			"waitingForDebugger": false,
		},
	}))
	linkName := "ordinary.test"
	snap := map[string]any{"sessionId": "S-ORD", "id": 71, "result": map[string]any{
		"documents": []any{map[string]any{"nodes": map[string]any{"nodeName": []any{"A", "#text"}, "backendNodeId": []any{1, 2}}, "strings": []any{"href", linkName, "Click " + linkName}}},
	}}
	raw := encode(snap)
	g.mu.Lock()
	stripped, _ := g.applyChildDocStripLocked(raw, "DOMSnapshot.captureSnapshot", "S-ORD", nil)
	g.mu.Unlock()
	out := string(g.scrub(stripped))
	if !strings.Contains(out, `"error"`) || !strings.Contains(out, refusedTarget) {
		t.Fatalf("non-wire nested-strings snapshot shape must be refused: %s", out)
	}
}

func assertOrdinaryShapeUntouched(t *testing.T, label string, g *guard) {
	t.Helper()
	linkName := "ordinary.test"
	ax, _ := json.Marshal(map[string]any{"sessionId": "S-ORD", "id": 70, "result": map[string]any{
		"nodes": []any{
			map[string]any{"nodeId": "1", "role": map[string]any{"type": "role", "value": "link"}, "name": map[string]any{"type": "string", "value": linkName}},
			map[string]any{"nodeId": "2", "role": map[string]any{"type": "role", "value": "StaticText"}, "name": map[string]any{"type": "string", "value": linkName}},
		},
	}})
	axOut := string(g.scrub(ax))
	if !strings.Contains(axOut, linkName) {
		t.Fatalf("%s Accessibility.getFullAXTree blanked ordinary link name: %s", label, axOut)
	}
	snap, _ := json.Marshal(map[string]any{"sessionId": "S-ORD", "id": 71, "result": map[string]any{
		"documents": []any{map[string]any{
			"documentURL": 0, "baseURL": 0,
			"nodes": map[string]any{"nodeName": []any{"A", "#text"}, "backendNodeId": []any{1, 2}},
		}},
		"strings": []any{"https://ordinary.test/docs", "href", linkName, "Click " + linkName},
	}})
	g.mu.Lock()
	snapStripped, _ := g.applyChildDocStripLocked(snap, "DOMSnapshot.captureSnapshot", "S-ORD", nil)
	g.mu.Unlock()
	snapOut := string(g.scrub(snapStripped))
	if !strings.Contains(snapOut, linkName) {
		t.Fatalf("%s DOMSnapshot blanked ordinary strings: %s", label, snapOut)
	}
	doc, _ := json.Marshal(map[string]any{"sessionId": "S-ORD", "id": 72, "result": map[string]any{
		"root": map[string]any{"nodeId": 1, "documentURL": "https://ordinary.test/docs", "baseURL": "https://ordinary.test/docs", "nodeName": "HTML"},
	}})
	g.mu.Lock()
	docStripped, _ := g.applyChildDocStripLocked(doc, "DOM.getDocument", "S-ORD", nil)
	g.mu.Unlock()
	docOut := string(g.scrub(docStripped))
	if !strings.Contains(docOut, "ordinary.test/docs") {
		t.Fatalf("%s DOM.getDocument blanked ordinary urls: %s", label, docOut)
	}
	rt, _ := json.Marshal(map[string]any{"sessionId": "S-ORD", "id": 73, "result": map[string]any{
		"result": map[string]any{"type": "object", "value": map[string]any{"name": linkName, "title": linkName}},
	}})
	rtOut := string(g.scrub(rt))
	if !strings.Contains(rtOut, `"name":"`+linkName+`"`) && !strings.Contains(rtOut, `"name": "`+linkName+`"`) {
		t.Fatalf("%s Runtime result name blanked: %s", label, rtOut)
	}
	if !strings.Contains(rtOut, `"title":"`+linkName+`"`) && !strings.Contains(rtOut, `"title": "`+linkName+`"`) {
		t.Fatalf("%s Runtime result title blanked: %s", label, rtOut)
	}
	dl := encode(map[string]any{"sessionId": "S-ORD", "method": "Page.downloadWillBegin", "params": map[string]any{
		"frameId": "ORD", "guid": "dl-ord-shape", "url": "https://ordinary.test/file.bin", "suggestedFilename": "report-" + linkName + ".bin",
	}})
	dlOut := string(g.scrub(append([]byte(nil), dl...)))
	if !strings.Contains(dlOut, "report-"+linkName+".bin") {
		t.Fatalf("%s ordinary download filename blanked: %s", label, dlOut)
	}
	openEvt := encode(map[string]any{"sessionId": "S-ORD", "method": "Page.windowOpen", "params": map[string]any{
		"url": "https://ordinary.test/popup", "windowName": linkName, "windowFeatures": []any{"noopener", "width=400"}, "userGesture": true,
	}})
	openOut := string(g.scrub(append([]byte(nil), openEvt...)))
	if !strings.Contains(openOut, `"windowName":"`+linkName+`"`) && !strings.Contains(openOut, `"windowName": "`+linkName+`"`) {
		t.Fatalf("%s ordinary windowName blanked: %s", label, openOut)
	}
	if !strings.Contains(openOut, "width=400") {
		t.Fatalf("%s ordinary windowFeatures altered: %s", label, openOut)
	}
}

func TestFailedLoadAttachedSessionRecoveryCommands(t *testing.T) {
	failedFull := "https://seven.sliccy.ai/missing?q=secret#frag"
	for _, phase := range []string{"pending", "protected"} {
		t.Run(phase, func(t *testing.T) {
			g := attachedFailedLoadGuard(t, failedFull, phase == "protected")
			if g.sessions["S-POPUP"] == nil {
				t.Fatal("expected attached session")
			}
			if nt := g.navTargets["POPUP"]; nt != nil {
				nt.done = true
				nt.failed = false
				if nt.confirm != nil && !nt.confirm.done {
					nt.confirm.settle(false)
				}
			}
			g.opened["POPUP"] = true
			for i, call := range []struct {
				method  string
				session string
				params  map[string]any
			}{
				{"Page.navigate", "S-POPUP", map[string]any{"url": "https://ordinary.test/"}},
				{"Page.reload", "S-POPUP", map[string]any{}},
				{"Target.closeTarget", "", map[string]any{"targetId": "POPUP"}},
			} {
				id := int64(40 + i)
				v := g.fromCommand(&command{id: id, method: call.method, session: call.session, params: call.params}, id, true)
				if v.reply != nil && strings.Contains(string(v.reply), "refused") {
					t.Fatalf("%s refused during %s: %s", call.method, phase, v.reply)
				}
				if v.forward == nil && v.reply != nil && strings.Contains(string(v.reply), "error") {
					t.Fatalf("%s errored during %s: %s", call.method, phase, v.reply)
				}
				if v.forward == nil && v.reply == nil && v.wait == nil && v.closeProof == nil && v.history == nil {
					t.Fatalf("%s produced no verdict during %s", call.method, phase)
				}
			}
			_ = g.fromBrowser(chromeErrorChangedURL("ok", "https://ordinary.test/", "OPENER"))
			st := g.errorProofOfLocked("POPUP")
			if st == errorProofPending || st == errorProofProtected || st == errorProofFailed {
				t.Fatalf("%s: proof did not reset after navigate-away listing: state=%d", phase, st)
			}
		})
	}
}

func TestFailedLoadCarrierDropBeforeScrub(t *testing.T) {
	failedFull := "https://seven.sliccy.ai/missing?q=secret#frag"
	oauthURL := "https://seven.sliccy.ai/oauth?code=SECRET_OAUTH_CODE"
	type carrier struct {
		name   string
		raw    func(sessionID string) []byte
		secret string
	}
	carriers := []carrier{
		{"Page.windowOpen", func(sid string) []byte {
			m := map[string]any{"method": "Page.windowOpen", "params": map[string]any{
				"url": oauthURL, "windowName": failedHostTitle, "windowFeatures": []any{"noopener"}, "userGesture": true,
			}}
			if sid != "" {
				m["sessionId"] = sid
			}
			return encode(m)
		}, "SECRET_OAUTH_CODE"},
		{"Page.downloadWillBegin", func(sid string) []byte {
			m := map[string]any{"method": "Page.downloadWillBegin", "params": map[string]any{
				"frameId": "POPUP", "guid": "dl-drop", "url": oauthURL, "suggestedFilename": failedHostTitle,
			}}
			if sid != "" {
				m["sessionId"] = sid
			}
			return encode(m)
		}, "SECRET_OAUTH_CODE"},
		{"Browser.downloadWillBegin", func(sid string) []byte {
			m := map[string]any{"method": "Browser.downloadWillBegin", "params": map[string]any{
				"frameId": "POPUP", "guid": "dl-browser", "url": oauthURL, "suggestedFilename": failedHostTitle,
			}}
			if sid != "" {
				m["sessionId"] = sid
			}
			return encode(m)
		}, "SECRET_OAUTH_CODE"},
		{"Network.contentDispositionFilename", func(sid string) []byte {
			m := map[string]any{"method": "Network.responseReceived", "params": map[string]any{
				"requestId": "r-drop",
				"response": map[string]any{
					"url":     oauthURL,
					"headers": map[string]any{"content-disposition": "attachment; filename=\"" + failedHostTitle + "\""},
				},
			}}
			if sid != "" {
				m["sessionId"] = sid
			}
			return encode(m)
		}, "SECRET_OAUTH_CODE"},
	}
	for _, c := range carriers {
		t.Run(c.name+"/guard-session", func(t *testing.T) {
			g := attachedFailedLoadGuard(t, failedFull, true)
			nt := g.navTargets["POPUP"]
			if nt == nil {
				t.Fatal("missing nav target")
			}
			nt.session = "GUARD"
			g.navSessions["GUARD"] = nt
			v := g.fromBrowser(c.raw("GUARD"))
			ps := clientPayloads(v)
			if len(ps) > 0 {
				t.Fatalf("guard-session delivered to client: %v", ps)
			}
			if payloadsContain(ps, c.secret) {
				t.Fatalf("guard-session leaked secret: %v", ps)
			}
			v = g.fromBrowser(c.raw("RELAY"))
			ps = clientPayloads(v)
			if len(ps) > 0 {
				t.Fatalf("relay-session delivered to client: %v", ps)
			}
			if payloadsContain(ps, c.secret) {
				t.Fatalf("relay-session leaked secret: %v", ps)
			}
		})
		t.Run(c.name+"/blocked-session", func(t *testing.T) {
			g := attachedFailedLoadGuard(t, failedFull, true)
			delete(g.sessions, "S-POPUP")
			g.held["S-POPUP"] = &heldSession{id: "S-POPUP", target: "POPUP", typ: "page"}
			v := g.fromBrowser(c.raw("S-POPUP"))
			ps := clientPayloads(v)
			if len(ps) > 0 {
				t.Fatalf("held-session delivered to client: %v", ps)
			}
			g2 := attachedFailedLoadGuard(t, failedFull, true)
			delete(g2.sessions, "S-POPUP")
			g2.hidden["S-POPUP"] = true
			v = g2.fromBrowser(c.raw("S-POPUP"))
			ps = clientPayloads(v)
			if len(ps) > 0 {
				t.Fatalf("hidden-session delivered to client: %v", ps)
			}
			g3 := attachedFailedLoadGuard(t, failedFull, true)
			delete(g3.sessions, "S-POPUP")
			g3.refused["S-POPUP"] = true
			v = g3.fromBrowser(c.raw("S-POPUP"))
			ps = clientPayloads(v)
			if len(ps) > 0 {
				t.Fatalf("refused-session delivered to client: %v", ps)
			}
		})
		t.Run(c.name+"/delivered-session", func(t *testing.T) {
			g := attachedFailedLoadGuard(t, failedFull, true)
			sid := "S-POPUP"
			if c.name == "Browser.downloadWillBegin" {
				sid = ""
			}
			v := g.fromBrowser(c.raw(sid))
			var out []string
			if v.forward != nil {
				out = append(out, string(g.scrub(append([]byte(nil), v.forward...))))
			}
			for _, p := range v.page {
				out = append(out, string(g.scrub(append([]byte(nil), p...))))
			}
			if len(out) == 0 {
				t.Fatalf("delivered-session produced no client payload")
			}
			if payloadsContain(out, c.secret) {
				t.Fatalf("delivered-session kept secret after scrub: %v", out)
			}
			joined := strings.Join(out, "\n")
			for _, key := range []string{"windowName", "suggestedFilename"} {
				if strings.Contains(joined, `"`+key+`":"`+failedHostTitle+`"`) || strings.Contains(joined, `"`+key+`": "`+failedHostTitle+`"`) {
					t.Fatalf("delivered-session kept failed-load %s: %v", key, out)
				}
			}
			if strings.Contains(joined, `filename=\"`+failedHostTitle) || strings.Contains(joined, `filename="`+failedHostTitle) {
				t.Fatalf("delivered-session kept failed-load download filename: %v", out)
			}
		})
	}
}
