package cdp

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

func iframeHoldGuard(t *testing.T) *guard {
	t.Helper()
	o, err := protect.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return newGuard(o, nil)
}

func capturingGuard(t *testing.T) (*guard, *strings.Builder) {
	t.Helper()
	var buf strings.Builder
	o, err := protect.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return newGuard(o, func(format string, args ...any) {
		fmt.Fprintf(&buf, format+"\n", args...)
	}), &buf
}

func chromeErrorConfirmMessage(target, parent, unreachable string) message {
	frame := map[string]any{"id": target, "url": "chrome-error://chromewebdata/", "securityOrigin": "://", "unreachableUrl": unreachable}
	if parent != "" {
		frame["parentId"] = parent
	}
	raw, _ := json.Marshal(map[string]any{"frameTree": map[string]any{"frame": frame}})
	return message{Result: raw}
}

func chromeErrorConfirmGuard(t *testing.T, parent string) (*guard, *target, *navTarget) {
	t.Helper()
	g := iframeHoldGuard(t)
	g.observeAll([]targetInfo{{TargetID: "SEVEN", Type: "page", URL: "https://seven.sliccy.ai/doc"}, {TargetID: "PAGE", Type: "page", URL: "https://ordinary.test/"}})
	frame := &target{id: "CHILD", typ: "iframe", url: "chrome-error://chromewebdata/", shown: true}
	g.targets["CHILD"] = frame
	g.sessions["S-child"] = &session{id: "S-child", target: "CHILD", typ: "iframe"}
	if parent == "HELD" {
		g.targets["MID"] = &target{id: "MID", typ: "iframe", url: "https://ordinary.test/mid"}
		g.held["S-mid"] = &heldSession{id: "S-mid", target: "MID", typ: "iframe"}
	}
	if parent == "M" {
		g.observeLocked(targetInfo{TargetID: "M", Type: "iframe", URL: "https://embed.test/m", ParentFrameID: "INPROC"})
	}
	confirm := &navTarget{ready: make(chan struct{}), start: time.Now()}
	nt := &navTarget{target: "CHILD", session: "GUARD", iframe: true, confirm: confirm}
	g.navTargets["CHILD"] = nt
	return g, frame, nt
}

func iframeChainURL(i int) string {
	host := "a.test"
	if i%2 == 1 {
		host = "b.test"
	}
	return "https://" + host + "/" + itoa(int64(i))
}

func TestIframeHoldOrdinaryDeepWithinLimitShown(t *testing.T) {
	g := iframeHoldGuard(t)
	infos := []targetInfo{{TargetID: "PAGE", Type: "page", URL: "https://ordinary.test/"}}
	prev := "PAGE"
	for i := 0; i < 32; i++ {
		id := "F" + itoa(int64(i))
		infos = append(infos, targetInfo{TargetID: id, Type: "iframe", URL: iframeChainURL(i), ParentFrameID: prev})
		prev = id
	}
	g.observeAll(infos)
	bottom := "F31"
	info := targetInfo{TargetID: bottom, Type: "iframe", URL: iframeChainURL(31), ParentFrameID: "F30"}
	if g.listingHiddenLocked(info) || g.targetReasonLocked(bottom) != "" {
		t.Fatalf("ordinary deep chain within the limit was hidden: reason=%q", g.targetReasonLocked(bottom))
	}
}

func TestIframeHoldChromeErrorFrameTreeOrdinaryOrMissingParent(t *testing.T) {
	for _, parent := range []string{"", "PAGE"} {
		name := parent
		if name == "" {
			name = "none"
		}
		t.Run(name, func(t *testing.T) {
			g, frame, nt := chromeErrorConfirmGuard(t, parent)
			_ = g.confirmedTargetLocked(nt, nt.confirm, 0, 0, chromeErrorConfirmMessage("CHILD", parent, "https://ordinary.test/fail"))
			if frame.protected || nt.confirm.failed {
				t.Fatalf("chrome-error with ordinary/missing parent stayed blocked: protected=%v failed=%v parent=%q", frame.protected, nt.confirm.failed, g.frameParents["CHILD"])
			}
			if !nt.confirm.done {
				t.Fatal("confirmation did not settle")
			}
		})
	}
}

func TestIframeHoldFrameParentsPrunedOnDestroy(t *testing.T) {
	g := iframeHoldGuard(t)
	g.noteFrameParentLocked("MID", "PAGE")
	g.noteFrameParentLocked("INNER", "MID")
	g.noteFrameParentLocked("OTHER", "PAGE")
	g.destroyedLocked("MID")
	if _, ok := g.frameParents["MID"]; ok {
		t.Fatal("destroyed frame kept its own frameParents entry")
	}
	if _, ok := g.frameParents["INNER"]; ok {
		t.Fatal("child frameParents entry survived parent destroy")
	}
	if g.frameParents["OTHER"] != "PAGE" {
		t.Fatalf("unrelated frameParents entry changed: %q", g.frameParents["OTHER"])
	}
}

func reviewGuard(t *testing.T) *guard {
	t.Helper()
	o, err := protect.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return newGuard(o, nil)
}

func reviewCommand(g *guard, raw string) pageVerdict {
	c, id, ok := parseCommand([]byte(raw))
	return g.fromCommand(c, id, ok)
}

func dualAttachInfo(id, parent string, url string) map[string]any {
	info := map[string]any{"targetId": id, "type": "iframe", "url": url}
	if parent != "" {
		info["parentFrameId"] = parent
		info["parentId"] = parent
	}
	return info
}

func dualAttach(g *guard, parentSession, session string, waiting bool, info map[string]any) browserVerdict {
	raw, _ := json.Marshal(map[string]any{
		"method":    "Target.attachedToTarget",
		"sessionId": parentSession,
		"params":    map[string]any{"sessionId": session, "waitingForDebugger": waiting, "targetInfo": info},
	})
	return g.fromBrowser(raw)
}

func (g *guard) browserCommitIframeURL(t *testing.T, id, parent, url string) {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{
		"method": "Target.targetInfoChanged", "sessionId": "RELAY",
		"params": map[string]any{"targetInfo": map[string]any{"targetId": id, "type": "iframe", "url": url, "parentId": parent, "parentFrameId": parent}},
	})
	_ = g.fromBrowser(raw)
}

func TestIframeHoldURLReleaseAttachesWithoutSynthesizedInfoChanged(t *testing.T) {
	g := iframeHoldGuard(t)
	g.observeAll([]targetInfo{{TargetID: "P", Type: "page", URL: "https://ordinary.test/framed"}})
	g.sessions["S-P"] = &session{id: "S-P", target: "P", typ: "page"}
	g.navTargets["P"] = &navTarget{target: "P", ready: make(chan struct{}), done: true}
	_ = dualAttach(g, "S-P", "S-F", true, dualAttachInfo("F", "P", ""))
	if g.held["S-F"] == nil {
		t.Fatal("URL-less iframe was not held")
	}
	raw, _ := json.Marshal(map[string]any{
		"method": "Target.targetInfoChanged",
		"params": map[string]any{"targetInfo": map[string]any{"targetId": "F", "type": "iframe", "url": "https://frame.test/embed", "parentId": "P", "parentFrameId": "P"}},
	})
	v := g.fromBrowser(raw)
	var methods []string
	for _, page := range v.page {
		var m struct {
			Method    string `json:"method"`
			SessionID string `json:"sessionId"`
		}
		_ = json.Unmarshal(page, &m)
		if m.SessionID == "S-P" {
			methods = append(methods, m.Method)
		}
	}
	if len(methods) != 1 || methods[0] != "Target.attachedToTarget" {
		t.Fatalf("held iframe release order=%v, want attachedToTarget only (Chrome's later targetInfoChanged is separate)", methods)
	}
	if g.held["S-F"] != nil {
		t.Fatal("held iframe was not delivered")
	}
}

func heldOwnerSettleGuard(t *testing.T) *guard {
	t.Helper()
	g := iframeHoldGuard(t)
	g.relaySession = "RELAY"
	g.observeAll([]targetInfo{{TargetID: "P", Type: "page", URL: "https://ordinary.test/framed"}})
	g.sessions["S-P"] = &session{id: "S-P", target: "P", typ: "page"}
	g.navTargets["P"] = &navTarget{target: "P", session: "GUARD", ready: make(chan struct{}), done: true}
	_ = dualAttach(g, "S-P", "S-F", true, dualAttachInfo("F", "P", ""))
	if g.targets["F"].protected || g.held["S-F"] == nil {
		t.Fatal("expected held unprotected iframe before owner settle")
	}
	return g
}

func assertHeldHiddenAfterOwnerProtect(t *testing.T, g *guard, label string) {
	t.Helper()
	if !g.targets["P"].protected {
		t.Fatalf("%s: page was not protected", label)
	}
	if !g.targets["F"].protected {
		t.Fatalf("%s: iframe was not protected reason=%q", label, g.targetReasonLocked("F"))
	}
	if g.held["S-F"] != nil {
		t.Fatalf("%s: held iframe session remained", label)
	}
}

func chromeDetachSessions(send [][]byte) map[string]bool {
	out := map[string]bool{}
	for _, raw := range send {
		var m struct {
			Method string `json:"method"`
			Params struct {
				Session string `json:"sessionId"`
			} `json:"params"`
		}
		_ = json.Unmarshal(raw, &m)
		if m.Method == "Target.detachFromTarget" && m.Params.Session != "" {
			out[m.Params.Session] = true
		}
	}
	return out
}

func clientSawDetach(page [][]byte, session string) bool {
	for _, raw := range page {
		var m struct {
			Method string `json:"method"`
			Params struct {
				Session string `json:"sessionId"`
			} `json:"params"`
		}
		_ = json.Unmarshal(raw, &m)
		if m.Method == "Target.detachedFromTarget" && m.Params.Session == session {
			return true
		}
		if m.Method == "Target.attachedToTarget" && m.Params.Session == session {
			return true
		}
	}
	return false
}

func TestIframeHoldProtectReasonLogsOmitProtectedSecrets(t *testing.T) {
	sevenURL := "https://seven.sliccy.ai/auth/callback?code=REVIEW_SECRET#token=REVIEW_TOKEN"
	vaultURL := "https://vault.sliccy.ai/auth/callback?code=VAULT_SECRET#token=VAULT_TOKEN"
	secrets := []string{"REVIEW_SECRET", "REVIEW_TOKEN", "VAULT_SECRET", "VAULT_TOKEN"}
	g, buf := capturingGuard(t)
	g.observeAll([]targetInfo{
		{TargetID: "SEVEN", Type: "page", URL: sevenURL},
		{TargetID: "VAULT", Type: "page", URL: vaultURL},
		{TargetID: "ORD", Type: "page", URL: "https://ordinary.test/framed"},
	})
	_ = g.decide(g.targets["SEVEN"], false)
	_ = g.decide(g.targets["VAULT"], false)
	g.targets["SEVEN"].protected = true
	g.targets["VAULT"].protected = true
	_ = g.noteChildFrameLocked("SEVEN", sevenURL)
	_ = g.noteChildFrameLocked("VAULT", vaultURL)
	frame := &target{id: "F", typ: "iframe", url: "https://frame.test/embed", parentFrame: "SEVEN"}
	g.targets["F"] = frame
	_ = g.decide(frame, false)
	g.sessions["S-ORD"] = &session{id: "S-ORD", target: "ORD", typ: "page"}
	g.attachParent = "S-ORD"
	g.targets["DISPUTE"] = &target{id: "DISPUTE", typ: "iframe", url: sevenURL}
	_ = g.noteIframeAttachParentLocked(targetInfo{TargetID: "DISPUTE", Type: "iframe", URL: sevenURL, ParentFrameID: "MISSING"})
	_ = g.protectLocked(g.targets["SEVEN"])
	_ = g.protectLocked(g.targets["VAULT"])
	got := buf.String()
	if !strings.Contains(got, "protecting target=SEVEN") || !strings.Contains(got, "reason=") {
		t.Fatalf("expected protecting reason logs, got:\n%s", got)
	}
	if strings.Contains(got, "url=") {
		t.Fatalf("protect reason logs still include url=:\n%s", got)
	}
	for _, secret := range secrets {
		if strings.Contains(got, secret) {
			t.Fatalf("secret %q leaked into protect reason logs:\n%s", secret, got)
		}
	}
}

func TestIframeHoldContentScriptWorldDoesNotProtectSibling(t *testing.T) {
	g := iframeHoldGuard(t)
	g.observeAll([]targetInfo{{TargetID: "P", Type: "page", URL: "https://ordinary.test/framed"}})
	g.sessions["S-P"] = &session{id: "S-P", target: "P", typ: "page"}
	g.navTargets["P"] = &navTarget{target: "P", ready: make(chan struct{}), done: true}
	ext := "chrome-extension://ankmbodmgimjemnojmeddfcdlbocolob"
	raw, _ := json.Marshal(map[string]any{
		"method": "Runtime.executionContextCreated", "sessionId": "S-P",
		"params": map[string]any{"context": map[string]any{
			"id": 2, "origin": ext, "name": "", "uniqueId": "ext-world",
			"auxData": map[string]any{"isDefault": false, "type": "default", "frameId": "P"},
		}},
	})
	_ = g.fromBrowser(raw)
	if g.childFrames["P"] == ext {
		t.Fatalf("content-script world origin was recorded as the page child frame: %q", g.childFrames["P"])
	}
	if g.creatorProtectedLocked("P") {
		t.Fatal("ordinary page was creator-protected after a content-script world")
	}
	v := dualAttach(g, "S-P", "S-F", true, dualAttachInfo("F", "P", "https://frame.test/embed"))
	if g.targets["F"].protected {
		t.Fatalf("sibling iframe was protected by content-script world: reason=%q", g.targetReasonLocked("F"))
	}
	if len(v.forward)+len(v.page) == 0 && g.held["S-F"] != nil {
		t.Fatal("ordinary iframe was held after content-script world on its page")
	}
}

func TestIframeHoldDefaultProtectedContextStillLocksPage(t *testing.T) {
	g := iframeHoldGuard(t)
	g.observeAll([]targetInfo{{TargetID: "P", Type: "page", URL: "https://ordinary.test/framed"}})
	g.sessions["S-P"] = &session{id: "S-P", target: "P", typ: "page"}
	raw, _ := json.Marshal(map[string]any{
		"method": "Runtime.executionContextCreated", "sessionId": "S-P",
		"params": map[string]any{"context": map[string]any{
			"id": 1, "origin": "https://seven.sliccy.ai", "name": "", "uniqueId": "main",
			"auxData": map[string]any{"isDefault": true, "type": "default", "frameId": "P"},
		}},
	})
	v := g.fromBrowser(raw)
	if g.childFrames["P"] != "https://seven.sliccy.ai" {
		t.Fatalf("default protected context was not recorded: %q", g.childFrames["P"])
	}
	if !g.targets["P"].protected {
		t.Fatalf("default protected context did not lock the page; send=%d", len(v.send))
	}
}

func TestIframeHoldGetFrameTreeOnClassifiedOrdinaryPageForwards(t *testing.T) {
	g := iframeHoldGuard(t)
	g.observeAll([]targetInfo{{TargetID: "PAGE", Type: "page", URL: "https://ordinary.test/"}})
	g.sessions["S-page"] = &session{id: "S-page", target: "PAGE", typ: "page"}
	g.noteFrameParentLocked("FRAME-A", "PAGE")
	g.noteChildFrameLocked("FRAME-A", "https://ordinary.test/a")
	tree, _ := json.Marshal(map[string]any{"frameTree": map[string]any{
		"frame": map[string]any{"id": "PAGE", "url": "https://ordinary.test/", "securityOrigin": "https://ordinary.test"},
		"childFrames": []any{map[string]any{
			"frame": map[string]any{"id": "FRAME-A", "parentId": "PAGE", "url": "https://ordinary.test/a", "securityOrigin": "https://ordinary.test"},
		}},
	}})
	g.pending[callKey{"S-page", 3}] = kindPlain
	g.treeCalls[callKey{"S-page", 3}] = true
	answer, _ := json.Marshal(map[string]any{"id": 3, "sessionId": "S-page", "result": json.RawMessage(tree)})
	v := g.fromBrowser(answer)
	var m message
	if len(v.forward) == 0 || json.Unmarshal(v.forward, &m) != nil || m.Error != nil {
		t.Fatalf("getFrameTree on a classified ordinary page was not forwarded: %s", v.forward)
	}
}

func TestIframeHoldRefusedSessionAnswerIsRefusalNotSilence(t *testing.T) {
	g := iframeHoldGuard(t)
	g.observeAll([]targetInfo{
		{TargetID: "P", Type: "page", URL: "https://ordinary.test/"},
		{TargetID: "MID", Type: "iframe", URL: "https://seven.sliccy.ai/mid", ParentFrameID: "P"},
	})
	g.targets["MID"].protected = true
	g.sessions["S-MID"] = &session{id: "S-MID", target: "MID", typ: "iframe", refused: true}
	g.addRefusedLocked("S-MID")
	g.pending[callKey{"S-MID", 42}] = kindPlain
	raw, _ := json.Marshal(map[string]any{"id": 42, "sessionId": "S-MID", "result": map[string]any{"ok": true}})
	v := g.fromBrowser(raw)
	if len(v.forward) == 0 {
		t.Fatal("answer on a refused child session was silenced")
	}
	var m message
	if json.Unmarshal(v.forward, &m) != nil || m.Error == nil {
		t.Fatalf("refused-session answer was not an error: %s", v.forward)
	}
	var err struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if json.Unmarshal(m.Error, &err) != nil || err.Code != -32000 || !strings.HasPrefix(err.Message, "slicc: refused: ") {
		t.Fatalf("refused-session answer shape wrong: %s", v.forward)
	}
}

func refusalFromVerdict(t *testing.T, v pageVerdict) {
	t.Helper()
	if len(v.reply) == 0 {
		t.Fatal("expected a refusal reply")
	}
	var m message
	if json.Unmarshal(v.reply, &m) != nil || m.Error == nil {
		t.Fatalf("expected error reply: %s", v.reply)
	}
	var err struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if json.Unmarshal(m.Error, &err) != nil || err.Code != -32000 || !strings.HasPrefix(err.Message, "slicc: refused: ") {
		t.Fatalf("refusal shape wrong: %s", v.reply)
	}
}

func TestIframeHoldRefusedSessionEvaluateAnswersRefusal(t *testing.T) {
	g := iframeHoldGuard(t)
	g.observeAll([]targetInfo{
		{TargetID: "P", Type: "page", URL: "https://ordinary.test/"},
		{TargetID: "MID", Type: "iframe", URL: "https://seven.sliccy.ai/mid", ParentFrameID: "P"},
	})
	g.targets["MID"].protected = true
	g.sessions["S-MID"] = &session{id: "S-MID", target: "MID", typ: "iframe", refused: true}
	g.addRefusedLocked("S-MID")
	refusalFromVerdict(t, reviewCommand(g, `{"id":13,"sessionId":"S-MID","method":"Runtime.evaluate","params":{"expression":"1","contextId":5}}`))
}

func assertIsolatedRescanArmsFrameGate(t *testing.T, host string) {
	t.Helper()
	g := iframeHoldGuard(t)
	g.observeAll([]targetInfo{{TargetID: "PAGE", Type: "page", URL: "https://ordinary.test/"}})
	g.sessions["S-page"] = &session{id: "S-page", target: "PAGE", typ: "page"}
	g.navTargets["PAGE"] = &navTarget{target: "PAGE", ready: make(chan struct{}), done: true}
	g.noteFrameParentLocked("FRAME-MID", "PAGE")
	g.noteChildFrameLocked("FRAME-MID", "https://ordinary.test/mid")
	g.noteFrameParentLocked("FRAME-GC", "FRAME-MID")
	g.noteChildFrameLocked("FRAME-GC", "https://ordinary.test/inner")
	def := execContext{ID: 4, Origin: "https://ordinary.test", UniqueID: "gc-main"}
	def.AuxData.IsDefault = true
	def.AuxData.FrameID = "FRAME-GC"
	iso := execContext{ID: 5, Origin: "https://ordinary.test", Name: "__playwright_world__", UniqueID: "gc-iso"}
	iso.AuxData.IsDefault = false
	iso.AuxData.FrameID = "FRAME-GC"
	for _, c := range []execContext{def, iso} {
		raw, _ := json.Marshal(map[string]any{"method": "Runtime.executionContextCreated", "sessionId": "S-page", "params": map[string]any{"context": c}})
		if v := g.fromBrowser(raw); len(v.forward) == 0 {
			t.Fatalf("context %d under ordinary mid was not delivered", c.ID)
		}
	}
	if g.shown["PAGE"] == nil || g.shown["PAGE"].contexts[4] == nil || g.shown["PAGE"].contexts[5] == nil {
		t.Fatal("default and isolated worlds were not both shown under ordinary mid")
	}
	g.casting["S-page"] = true
	gone, _ := json.Marshal(map[string]any{
		"method": "Runtime.executionContextDestroyed", "sessionId": "S-page",
		"params": map[string]any{"executionContextId": 4, "executionContextUniqueId": "gc-main"},
	})
	_ = g.fromBrowser(gone)
	if g.shown["PAGE"] != nil && g.shown["PAGE"].contexts[4] != nil {
		t.Fatal("destroyed default context stayed in shown")
	}
	if g.shown["PAGE"] == nil || g.shown["PAGE"].contexts[5] == nil {
		t.Fatal("isolated world left shown after default was destroyed")
	}
	if g.framesProtectedLocked("PAGE") {
		t.Fatal("framesProtected latched before mid flipped protected")
	}
	send := g.noteChildFrameLocked("FRAME-MID", host+"/embed")
	g.queueContextSettleLocked()
	page := g.takeContextSettlePageLocked()
	send = append(send, g.takeContextSettleSendLocked()...)
	send = append(send, g.cutFrameCastsLocked()...)
	if g.shown["PAGE"] != nil && g.shown["PAGE"].contexts[5] != nil {
		t.Fatal("isolated world stayed shown after mid flipped protected")
	}
	if !g.contextHiddenLocked("PAGE", 5) {
		t.Fatal("isolated world was not hidden after mid flip")
	}
	if !g.framesProtectedLocked("PAGE") {
		t.Fatal("framesProtected stayed false after hiding only an isolated world under protected mid")
	}
	foundDestroy := false
	for _, msg := range page {
		var m message
		if json.Unmarshal(msg, &m) != nil {
			continue
		}
		if m.Method == "Runtime.executionContextDestroyed" {
			foundDestroy = true
			break
		}
	}
	if !foundDestroy {
		t.Fatalf("no executionContextDestroyed for isolated world after mid flip: %s", page)
	}
	cut := false
	for _, raw := range send {
		var m struct {
			Method string `json:"method"`
		}
		if json.Unmarshal(raw, &m) == nil && m.Method == "Page.stopScreencast" {
			cut = true
			break
		}
	}
	if !cut {
		t.Fatalf("running screencast was not cut after isolated-only rescan: send=%s casting=%v", send, g.casting)
	}
	if g.casting["S-page"] {
		t.Fatal("casting map still lists the page after cut")
	}
	refusalFromVerdict(t, reviewCommand(g, `{"id":40,"sessionId":"S-page","method":"DOM.getDocument","params":{}}`))
	refusalFromVerdict(t, reviewCommand(g, `{"id":41,"sessionId":"S-page","method":"Page.captureScreenshot","params":{}}`))
	refusalFromVerdict(t, reviewCommand(g, `{"id":42,"sessionId":"S-page","method":"Page.startScreencast","params":{}}`))
}

func TestIframeHoldOrdinaryChildPageEnableForwardsWhenNavSettled(t *testing.T) {
	g := iframeHoldGuard(t)
	g.observeAll([]targetInfo{
		{TargetID: "PAGE", Type: "page", URL: "https://ordinary.test/"},
		{TargetID: "MID", Type: "iframe", URL: "https://cross.test/mid", ParentFrameID: "PAGE"},
	})
	g.sessions["S-page"] = &session{id: "S-page", target: "PAGE", typ: "page"}
	g.sessions["S-mid"] = &session{id: "S-mid", target: "MID", typ: "iframe", parent: "S-page"}
	g.navTargets["MID"] = &navTarget{target: "MID", ready: make(chan struct{}), start: time.Now(), iframe: true, done: true}
	admit := reviewCommand(g, `{"id":50,"sessionId":"S-mid","method":"Page.enable","params":{}}`)
	if len(admit.forward) == 0 || len(admit.reply) > 0 {
		t.Fatalf("Page.enable on settled ordinary mid was not forwarded promptly: forward=%s reply=%s", admit.forward, admit.reply)
	}
}

func TestIframeHoldOrdinaryChildPageEnableParksOnlyWhileNavOpen(t *testing.T) {
	g := iframeHoldGuard(t)
	g.observeAll([]targetInfo{
		{TargetID: "PAGE", Type: "page", URL: "https://ordinary.test/"},
		{TargetID: "MID", Type: "iframe", URL: "https://cross.test/mid", ParentFrameID: "PAGE"},
	})
	g.sessions["S-page"] = &session{id: "S-page", target: "PAGE", typ: "page"}
	g.sessions["S-mid"] = &session{id: "S-mid", target: "MID", typ: "iframe", parent: "S-page"}
	g.navTargets["MID"] = &navTarget{target: "MID", ready: make(chan struct{}), start: time.Now(), iframe: true}
	c, id, ok := parseCommand([]byte(`{"id":51,"sessionId":"S-mid","method":"Page.enable","params":{}}`))
	if !ok || id != 51 {
		t.Fatal("Page.enable command did not parse")
	}
	if wait := g.commandWait(c); wait == nil {
		t.Fatal("Page.enable on ordinary mid with open nav guard was not parked")
	}
	g.navTargets["MID"].settle(false)
	if wait := g.commandWait(c); wait != nil {
		t.Fatal("Page.enable stayed parked after ordinary mid nav guard settled")
	}
	admit := reviewCommand(g, `{"id":51,"sessionId":"S-mid","method":"Page.enable","params":{}}`)
	if len(admit.forward) == 0 || len(admit.reply) > 0 {
		t.Fatalf("Page.enable after nav settle was not forwarded: forward=%s reply=%s", admit.forward, admit.reply)
	}
}

func TestIframeHoldConfirmRevisionChurnSettlesWithinHold(t *testing.T) {
	g := iframeHoldGuard(t)
	g.observeAll([]targetInfo{{TargetID: "PAGE", Type: "page", URL: "https://ordinary.test/"}})
	g.sessions["S-page"] = &session{id: "S-page", target: "PAGE", typ: "page"}
	nt := &navTarget{target: "PAGE", session: "S-page", ready: make(chan struct{}), start: time.Now(), done: true}
	g.navTargets["PAGE"] = nt
	g.beginConfirmLocked(nt)
	check := nt.confirm
	check.start = time.Now().Add(-holdTimeout() - time.Second)
	nt.revision = 2
	_ = g.confirmedTargetLocked(nt, check, 1, 0, message{Result: json.RawMessage(`{"frameTree":{"frame":{"id":"PAGE","url":"https://ordinary.test/"}}}`)})
	if !check.done || !check.failed {
		t.Fatalf("confirm churn past hold bound did not settle failed: done=%v failed=%v", check.done, check.failed)
	}
	if g.commandWait(&command{session: "S-page", method: "Page.enable", id: 52}) != nil {
		t.Fatal("Page.enable stayed parked after confirm churn settled")
	}
	refusalFromVerdict(t, reviewCommand(g, `{"id":52,"sessionId":"S-page","method":"Page.enable","params":{}}`))
}

func TestIframeHoldUnknownSessionRefusesWithinBound(t *testing.T) {
	g := iframeHoldGuard(t)
	c, id, ok := parseCommand([]byte(`{"id":80,"sessionId":"S-unknown","method":"Runtime.evaluate","params":{"expression":"1"}}`))
	if !ok || id != 80 {
		t.Fatal("evaluate command did not parse")
	}
	if wait := g.commandWait(c); wait == nil {
		t.Fatal("unknown session evaluate was not parked")
	}
	u := g.unknown["S-unknown"]
	if u == nil || u.done {
		t.Fatal("unknown session wait was not recorded")
	}
	u.start = time.Now().Add(-unknownSessionIdle - time.Second)
	u.awayAt = 0
	g.navWatch(time.Now())
	if !u.done || u.reason == "" {
		t.Fatalf("unknown session did not settle within the bound: done=%v reason=%q", u.done, u.reason)
	}
	if g.commandWait(c) != nil {
		t.Fatal("unknown session stayed parked after the bound")
	}
	v := reviewCommand(g, `{"id":80,"sessionId":"S-unknown","method":"Runtime.evaluate","params":{"expression":"1"}}`)
	missingSessionFromVerdict(t, v)
	if len(v.forward) > 0 {
		t.Fatalf("unknown session evaluate was forwarded: %s", v.forward)
	}
}

func TestIframeHoldUnknownDoneEmptyReasonIsMissing(t *testing.T) {
	g := iframeHoldGuard(t)
	ready := make(chan struct{})
	close(ready)
	g.unknown["S-empty"] = &navTarget{ready: ready, start: time.Now(), done: true}
	v := reviewCommand(g, `{"id":97,"sessionId":"S-empty","method":"Page.enable","params":{}}`)
	if len(v.forward) > 0 {
		t.Errorf("done+empty-reason unknown was forwarded: %s", v.forward)
	}
	missingSessionFromVerdict(t, v)
}

const chromeMissingSessionMessage = "Session with given id not found."

func missingSessionFromVerdict(t *testing.T, v pageVerdict) {
	t.Helper()
	if len(v.reply) == 0 {
		t.Error("expected a missing-session reply")
		return
	}
	var m message
	if json.Unmarshal(v.reply, &m) != nil || m.Error == nil {
		t.Errorf("expected error reply: %s", v.reply)
		return
	}
	var err struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	if json.Unmarshal(m.Error, &err) != nil || err.Code != -32001 || err.Message != chromeMissingSessionMessage {
		t.Errorf("missing-session shape wrong (want code=-32001 message=%q): %s", chromeMissingSessionMessage, v.reply)
	}
}

func detachEvents(page [][]byte) (ids []string, envelopes []string) {
	for _, raw := range page {
		var m message
		if json.Unmarshal(raw, &m) != nil || m.Method != "Target.detachedFromTarget" {
			continue
		}
		var p struct {
			SessionID string `json:"sessionId"`
		}
		_ = json.Unmarshal(m.Params, &p)
		ids = append(ids, p.SessionID)
		envelopes = append(envelopes, m.SessionID)
	}
	return ids, envelopes
}

func countDetach(ids []string, want string) int {
	n := 0
	for _, id := range ids {
		if id == want {
			n++
		}
	}
	return n
}

func TestIframeHoldParentDetachCascadesOrphanChild(t *testing.T) {
	g := iframeHoldGuard(t)
	g.observeAll([]targetInfo{
		{TargetID: "PAGE", Type: "page", URL: "https://ordinary.test/"},
		{TargetID: "MID", Type: "iframe", URL: "https://cross.test/mid", ParentFrameID: "PAGE"},
		{TargetID: "CHILD", Type: "iframe", URL: "https://ordinary.test/inner", ParentFrameID: "MID"},
		{TargetID: "OTHER", Type: "iframe", URL: "https://ordinary.test/other", ParentFrameID: "PAGE"},
	})
	g.sessions["S-page"] = &session{id: "S-page", target: "PAGE", typ: "page"}
	g.sessions["S-mid"] = &session{id: "S-mid", target: "MID", typ: "iframe", parent: "S-page"}
	g.sessions["S-child"] = &session{id: "S-child", target: "CHILD", typ: "iframe", parent: "S-mid"}
	g.sessions["S-other"] = &session{id: "S-other", target: "OTHER", typ: "iframe", parent: "S-page"}
	for _, id := range []string{"PAGE", "MID", "CHILD", "OTHER"} {
		g.navTargets[id] = &navTarget{target: id, ready: make(chan struct{}), done: true}
	}
	g.pending[callKey{"S-child", 90}] = kindPlain
	detach := g.fromBrowser([]byte(`{"method":"Target.detachedFromTarget","params":{"sessionId":"S-mid","targetId":"MID"}}`))
	if g.sessions["S-child"] != nil || !g.gone["S-child"] {
		t.Errorf("orphan child session record was kept after parent chrome-detach")
	}
	if g.sessions["S-other"] == nil {
		t.Errorf("sibling under a live parent was removed by orphan cascade")
	}
	if g.sessions["S-page"] == nil {
		t.Errorf("page session was removed by mid detach")
	}
	ids, envelopes := detachEvents(detach.page)
	childAt, parentAt := -1, -1
	var sawPending bool
	for i, id := range ids {
		if id == "S-child" && childAt < 0 {
			childAt = i
			if envelopes[i] != "S-mid" {
				t.Errorf("synthesized child detach envelope sessionId=%q, want parent S-mid", envelopes[i])
			}
		}
		if id == "S-mid" && parentAt < 0 {
			parentAt = i
		}
	}
	for _, raw := range detach.page {
		var m message
		if json.Unmarshal(raw, &m) != nil || m.ID == nil || *m.ID != 90 {
			continue
		}
		sawPending = true
		missingSessionFromVerdict(t, pageVerdict{reply: raw})
	}
	if childAt < 0 {
		t.Errorf("client was not told Target.detachedFromTarget for the orphan child")
	}
	if parentAt < 0 {
		t.Errorf("client was not told Target.detachedFromTarget for the parent")
	}
	if childAt >= 0 && parentAt >= 0 && childAt > parentAt {
		t.Errorf("detach order want child before parent: childAt=%d parentAt=%d", childAt, parentAt)
	}
	if !sawPending {
		t.Errorf("pending command on the orphan child was not answered")
	}
	for _, raw := range []string{
		`{"id":91,"sessionId":"S-child","method":"Target.setAutoAttach","params":{"autoAttach":true,"waitForDebuggerOnStart":false,"flatten":true}}`,
		`{"id":92,"sessionId":"S-child","method":"Page.enable","params":{}}`,
		`{"id":93,"sessionId":"S-child","method":"Runtime.evaluate","params":{"expression":"1"}}`,
	} {
		v := reviewCommand(g, raw)
		if len(v.forward) > 0 {
			t.Errorf("command on orphan child reached Chrome: %s", v.forward)
		}
		missingSessionFromVerdict(t, v)
	}
	live := reviewCommand(g, `{"id":94,"sessionId":"S-other","method":"Page.enable","params":{}}`)
	if len(live.forward) == 0 || len(live.reply) > 0 {
		t.Errorf("live sibling was not forwarded: forward=%s reply=%s", live.forward, live.reply)
	}
}

func TestIframeHoldParentDetachChildFirstNoDuplicate(t *testing.T) {
	g := iframeHoldGuard(t)
	g.observeAll([]targetInfo{
		{TargetID: "PAGE", Type: "page", URL: "https://ordinary.test/"},
		{TargetID: "MID", Type: "iframe", URL: "https://cross.test/mid", ParentFrameID: "PAGE"},
		{TargetID: "CHILD", Type: "iframe", URL: "https://ordinary.test/inner", ParentFrameID: "MID"},
	})
	g.sessions["S-page"] = &session{id: "S-page", target: "PAGE", typ: "page"}
	g.sessions["S-mid"] = &session{id: "S-mid", target: "MID", typ: "iframe", parent: "S-page"}
	g.sessions["S-child"] = &session{id: "S-child", target: "CHILD", typ: "iframe", parent: "S-mid"}
	child := g.fromBrowser([]byte(`{"method":"Target.detachedFromTarget","params":{"sessionId":"S-child","targetId":"CHILD"},"sessionId":"S-mid"}`))
	parent := g.fromBrowser([]byte(`{"method":"Target.detachedFromTarget","params":{"sessionId":"S-mid","targetId":"MID"}}`))
	var page [][]byte
	page = append(page, child.page...)
	if len(child.forward) > 0 {
		page = append(page, child.forward)
	}
	page = append(page, parent.page...)
	if len(parent.forward) > 0 {
		page = append(page, parent.forward)
	}
	ids, _ := detachEvents(page)
	if n := countDetach(ids, "S-child"); n != 1 {
		t.Errorf("client saw %d child detaches after chrome-child-then-parent, want exactly 1 (ids=%v)", n, ids)
	}
	if g.sessions["S-child"] != nil {
		t.Errorf("child session record survived chrome-child-then-parent")
	}
}

func TestIframeHoldParentDetachDropsLateChildEvent(t *testing.T) {
	g := iframeHoldGuard(t)
	g.observeAll([]targetInfo{
		{TargetID: "PAGE", Type: "page", URL: "https://ordinary.test/"},
		{TargetID: "MID", Type: "iframe", URL: "https://cross.test/mid", ParentFrameID: "PAGE"},
		{TargetID: "CHILD", Type: "iframe", URL: "https://ordinary.test/inner", ParentFrameID: "MID"},
	})
	g.sessions["S-page"] = &session{id: "S-page", target: "PAGE", typ: "page"}
	g.sessions["S-mid"] = &session{id: "S-mid", target: "MID", typ: "iframe", parent: "S-page"}
	g.sessions["S-child"] = &session{id: "S-child", target: "CHILD", typ: "iframe", parent: "S-mid"}
	parent := g.fromBrowser([]byte(`{"method":"Target.detachedFromTarget","params":{"sessionId":"S-mid","targetId":"MID"}}`))
	late := g.fromBrowser([]byte(`{"method":"Target.detachedFromTarget","params":{"sessionId":"S-child","targetId":"CHILD"},"sessionId":"S-mid"}`))
	var page [][]byte
	page = append(page, parent.page...)
	if len(parent.forward) > 0 {
		page = append(page, parent.forward)
	}
	page = append(page, late.page...)
	if len(late.forward) > 0 {
		page = append(page, late.forward)
	}
	ids, envelopes := detachEvents(page)
	if n := countDetach(ids, "S-child"); n != 1 {
		t.Errorf("client saw %d child detaches after parent-then-late-chrome-child, want exactly 1 (ids=%v)", n, ids)
	}
	for i, id := range ids {
		if id == "S-child" && envelopes[i] != "S-mid" {
			t.Errorf("child detach envelope sessionId=%q, want parent S-mid", envelopes[i])
		}
	}
	latePage := append([][]byte{}, late.page...)
	if len(late.forward) > 0 {
		latePage = append(latePage, late.forward)
	}
	lateIDs, _ := detachEvents(latePage)
	if countDetach(lateIDs, "S-child") > 0 {
		t.Errorf("late chrome child detach was forwarded after cascade forgot the child: page=%s forward=%s", late.page, late.forward)
	}
}

func TestIframeHoldParentDetachDropsLateChromeReply(t *testing.T) {
	g := iframeHoldGuard(t)
	g.observeAll([]targetInfo{
		{TargetID: "PAGE", Type: "page", URL: "https://ordinary.test/"},
		{TargetID: "MID", Type: "iframe", URL: "https://cross.test/mid", ParentFrameID: "PAGE"},
		{TargetID: "CHILD", Type: "iframe", URL: "https://ordinary.test/inner", ParentFrameID: "MID"},
	})
	g.sessions["S-page"] = &session{id: "S-page", target: "PAGE", typ: "page"}
	g.sessions["S-mid"] = &session{id: "S-mid", target: "MID", typ: "iframe", parent: "S-page"}
	g.sessions["S-child"] = &session{id: "S-child", target: "CHILD", typ: "iframe", parent: "S-mid"}
	g.pending[callKey{"S-child", 90}] = kindPlain
	detach := g.fromBrowser([]byte(`{"method":"Target.detachedFromTarget","params":{"sessionId":"S-mid","targetId":"MID"}}`))
	var sawPending bool
	for _, raw := range detach.page {
		var m message
		if json.Unmarshal(raw, &m) != nil || m.ID == nil || *m.ID != 90 || m.Error == nil {
			continue
		}
		sawPending = true
	}
	if !sawPending {
		t.Errorf("pending command on the orphan child was not answered at detach")
	}
	late := g.fromBrowser([]byte(`{"id":90,"sessionId":"S-child","result":{}}`))
	if len(late.forward) > 0 || len(late.page) > 0 {
		t.Errorf("late chrome reply after detach answer was forwarded: page=%s forward=%s", late.page, late.forward)
	}
}

func TestIframeHoldParentDetachCascadesGrandchild(t *testing.T) {
	g := iframeHoldGuard(t)
	g.observeAll([]targetInfo{
		{TargetID: "PAGE", Type: "page", URL: "https://ordinary.test/"},
		{TargetID: "MID", Type: "iframe", URL: "https://cross.test/mid", ParentFrameID: "PAGE"},
		{TargetID: "CHILD", Type: "iframe", URL: "https://ordinary.test/inner", ParentFrameID: "MID"},
		{TargetID: "GC", Type: "iframe", URL: "https://ordinary.test/gc", ParentFrameID: "CHILD"},
	})
	g.sessions["S-page"] = &session{id: "S-page", target: "PAGE", typ: "page"}
	g.sessions["S-mid"] = &session{id: "S-mid", target: "MID", typ: "iframe", parent: "S-page"}
	g.sessions["S-child"] = &session{id: "S-child", target: "CHILD", typ: "iframe", parent: "S-mid"}
	g.sessions["S-gc"] = &session{id: "S-gc", target: "GC", typ: "iframe", parent: "S-child"}
	detach := g.fromBrowser([]byte(`{"method":"Target.detachedFromTarget","params":{"sessionId":"S-mid","targetId":"MID"}}`))
	if g.sessions["S-gc"] != nil || g.sessions["S-child"] != nil {
		t.Errorf("grandchild or child survived parent chrome-detach")
	}
	order, envelopes := detachEvents(detach.page)
	want := []string{"S-gc", "S-child", "S-mid"}
	if strings.Join(order, ",") != strings.Join(want, ",") {
		t.Errorf("detach order=%v want %v", order, want)
	}
	wantEnv := map[string]string{"S-gc": "S-child", "S-child": "S-mid", "S-mid": ""}
	for i, id := range order {
		if want, ok := wantEnv[id]; ok && envelopes[i] != want {
			t.Errorf("detach %s envelope sessionId=%q, want %q", id, envelopes[i], want)
		}
	}
	missingSessionFromVerdict(t, reviewCommand(g, `{"id":95,"sessionId":"S-gc","method":"Page.enable","params":{}}`))
}

func TestIframeHoldParentDetachSkipsHeldChildEvent(t *testing.T) {
	g := iframeHoldGuard(t)
	g.observeAll([]targetInfo{
		{TargetID: "PAGE", Type: "page", URL: "https://ordinary.test/"},
		{TargetID: "MID", Type: "iframe", URL: "https://cross.test/mid", ParentFrameID: "PAGE"},
		{TargetID: "HELD", Type: "iframe", URL: "https://seven.sliccy.ai/embed", ParentFrameID: "MID"},
	})
	g.sessions["S-page"] = &session{id: "S-page", target: "PAGE", typ: "page"}
	g.sessions["S-mid"] = &session{id: "S-mid", target: "MID", typ: "iframe", parent: "S-page"}
	g.held["S-held"] = &heldSession{id: "S-held", parent: "S-mid", target: "HELD", typ: "iframe", waiting: true, at: time.Now()}
	detach := g.fromBrowser([]byte(`{"method":"Target.detachedFromTarget","params":{"sessionId":"S-mid","targetId":"MID"}}`))
	if g.held["S-held"] != nil || !g.gone["S-held"] {
		t.Fatal("held child was not cleaned on parent chrome-detach")
	}
	for _, raw := range detach.page {
		var m message
		if json.Unmarshal(raw, &m) != nil || m.Method != "Target.detachedFromTarget" {
			continue
		}
		var p struct {
			SessionID string `json:"sessionId"`
		}
		_ = json.Unmarshal(m.Params, &p)
		if p.SessionID == "S-held" {
			t.Fatal("invented Target.detachedFromTarget for a held child the client never saw attach")
		}
	}
	missingSessionFromVerdict(t, reviewCommand(g, `{"id":96,"sessionId":"S-held","method":"Page.enable","params":{}}`))
}

func TestIframeHoldWaitingWithoutNavTargetResumes(t *testing.T) {
	g := iframeHoldGuard(t)
	g.observeAll([]targetInfo{
		{TargetID: "PAGE", Type: "page", URL: "https://ordinary.test/"},
		{TargetID: "MID", Type: "iframe", URL: "https://cross.test/mid", ParentFrameID: "PAGE"},
	})
	g.sessions["S-page"] = &session{id: "S-page", target: "PAGE", typ: "page"}
	g.sessions["S-mid"] = &session{id: "S-mid", target: "MID", typ: "iframe", parent: "S-page", waiting: true}
	resume, id, ok := parseCommand([]byte(`{"id":70,"sessionId":"S-mid","method":"Runtime.runIfWaitingForDebugger","params":{}}`))
	if !ok || id != 70 {
		t.Fatal("resume command did not parse")
	}
	if !g.startsUnheld(resume) {
		t.Fatal("waiting mid without a navTarget stayed held")
	}
	if wait := g.commandWait(resume); wait != nil {
		t.Fatal("waiting mid without a navTarget parked the resume")
	}
	admit := reviewCommand(g, `{"id":70,"sessionId":"S-mid","method":"Runtime.runIfWaitingForDebugger","params":{}}`)
	if len(admit.forward) == 0 || len(admit.reply) > 0 {
		t.Fatalf("waiting mid without a navTarget did not forward resume: forward=%s reply=%s", admit.forward, admit.reply)
	}
}

func TestIframeHoldClientCommandOnHeldSessionIsMissing(t *testing.T) {
	g := iframeHoldGuard(t)
	g.observeAll([]targetInfo{
		{TargetID: "PAGE", Type: "page", URL: "https://ordinary.test/"},
		{TargetID: "MID", Type: "iframe", URL: "https://cross.test/mid", ParentFrameID: "PAGE"},
	})
	g.sessions["S-page"] = &session{id: "S-page", target: "PAGE", typ: "page"}
	g.held["S-mid"] = &heldSession{id: "S-mid", parent: "S-page", target: "MID", typ: "iframe", waiting: true, at: time.Now()}
	v := reviewCommand(g, `{"id":71,"sessionId":"S-mid","method":"Runtime.runIfWaitingForDebugger","params":{}}`)
	if len(v.forward) > 0 {
		t.Errorf("client resume on a held session was forwarded: %s", v.forward)
	}
	missingSessionFromVerdict(t, v)
	enable := reviewCommand(g, `{"id":72,"sessionId":"S-mid","method":"Page.enable","params":{}}`)
	if len(enable.forward) > 0 {
		t.Errorf("client Page.enable on a held session was forwarded: %s", enable.forward)
	}
	missingSessionFromVerdict(t, enable)
}

func TestIframeHoldPausedChildResumeBypassesOpenConfirm(t *testing.T) {
	g := iframeHoldGuard(t)
	g.observeAll([]targetInfo{
		{TargetID: "PAGE", Type: "page", URL: "https://ordinary.test/"},
		{TargetID: "MID", Type: "iframe", URL: "https://cross.test/mid", ParentFrameID: "PAGE"},
	})
	g.sessions["S-page"] = &session{id: "S-page", target: "PAGE", typ: "page"}
	g.sessions["S-mid"] = &session{id: "S-mid", target: "MID", typ: "iframe", parent: "S-page", waiting: true}
	nt := &navTarget{target: "MID", session: "S-mid", ready: make(chan struct{}), start: time.Now(), iframe: true, done: true}
	g.navTargets["MID"] = nt
	g.beginConfirmLocked(nt)
	resume, id, ok := parseCommand([]byte(`{"id":60,"sessionId":"S-mid","method":"Runtime.runIfWaitingForDebugger","params":{}}`))
	if !ok || id != 60 {
		t.Fatal("resume command did not parse")
	}
	if !g.startsUnheld(resume) {
		t.Fatal("paused mid resume stayed held behind an open confirm")
	}
	if wait := g.commandWait(resume); wait != nil {
		t.Fatal("paused mid resume was parked on the open confirm")
	}
	enable, _, _ := parseCommand([]byte(`{"id":61,"sessionId":"S-mid","method":"Page.enable","params":{}}`))
	if wait := g.commandWait(enable); wait == nil {
		t.Fatal("Page.enable was not parked while confirm was still open")
	}
	admit := reviewCommand(g, `{"id":60,"sessionId":"S-mid","method":"Runtime.runIfWaitingForDebugger","params":{}}`)
	if len(admit.forward) == 0 || len(admit.reply) > 0 {
		t.Fatalf("paused mid resume was not forwarded: forward=%s reply=%s", admit.forward, admit.reply)
	}
	nt.confirm.settle(false)
	g.sessions["S-mid"].waiting = false
	deadline := time.Now().Add(2 * time.Second)
	for _, raw := range []string{
		`{"id":61,"sessionId":"S-mid","method":"Page.enable","params":{}}`,
		`{"id":62,"sessionId":"S-mid","method":"Target.setAutoAttach","params":{"autoAttach":true,"waitForDebuggerOnStart":true,"flatten":true}}`,
		`{"id":63,"sessionId":"S-mid","method":"Runtime.evaluate","params":{"expression":"1"}}`,
	} {
		if time.Now().After(deadline) {
			t.Fatal("ordinary paused mid commands were not answered within 2s after confirm settled")
		}
		v := reviewCommand(g, raw)
		if len(v.forward) == 0 || len(v.reply) > 0 {
			t.Fatalf("ordinary mid command after resume/confirm was not forwarded promptly: %s forward=%s reply=%s", raw, v.forward, v.reply)
		}
	}
}

func TestIframeHoldOrdinaryUnderOrdinary(t *testing.T) {
	g := iframeHoldGuard(t)
	g.targets["PAGE"] = &target{id: "PAGE", typ: "page", url: "https://ordinary.test/"}
	frame := &target{id: "F", typ: "iframe", url: "https://ordinary.test/embed", parentFrame: "PAGE"}
	g.targets["F"] = frame
	frame.protected = g.decide(frame, false)
	if frame.protected {
		t.Fatal("ordinary iframe under ordinary page was protected")
	}
	if g.targetReasonLocked("F") != "" {
		t.Fatalf("ordinary iframe was refused: %q", g.targetReasonLocked("F"))
	}
}

func TestIframeHoldURLLessStaysPendingUntilURL(t *testing.T) {
	g := iframeHoldGuard(t)
	g.targets["PAGE"] = &target{id: "PAGE", typ: "page", url: "https://ordinary.test/"}
	g.sessions["S-page"] = &session{id: "S-page", target: "PAGE", typ: "page"}
	frame := &target{id: "F", typ: "iframe", url: "", parentFrame: "FRAME-plain", shown: false}
	g.targets["F"] = frame
	g.held["S-F"] = &heldSession{id: "S-F", parent: "S-page", target: "F", typ: "iframe", params: map[string]any{"sessionId": "S-F"}, waiting: true}
	if !g.iframePendingLocked(frame) {
		t.Fatal("URL-less iframe under a known parent was not pending")
	}
	settled := g.settleHeldWorkersLocked()
	if len(settled.page) != 0 || g.held["S-F"] == nil {
		t.Fatalf("settle delivered a URL-less iframe: page=%d held=%v", len(settled.page), g.held["S-F"] != nil)
	}
	frame.url = "https://ordinary.test/embed"
	frame.protected = g.decide(frame, false)
	settled = g.settleHeldWorkersLocked()
	if g.held["S-F"] != nil || len(settled.page) == 0 {
		t.Fatalf("settle did not deliver after URL: held=%v page=%d", g.held["S-F"] != nil, len(settled.page))
	}
}

func TestIframeHoldFailedConfirmStaysRefused(t *testing.T) {
	g := iframeHoldGuard(t)
	g.observeAll([]targetInfo{
		{TargetID: "PAGE", Type: "page", URL: "https://ordinary.test/"},
		{TargetID: "MID", Type: "iframe", URL: "https://cross.test/mid", ParentFrameID: "PAGE"},
	})
	g.sessions["S-page"] = &session{id: "S-page", target: "PAGE", typ: "page"}
	g.sessions["S-mid"] = &session{id: "S-mid", target: "MID", typ: "iframe", parent: "S-page"}
	g.navTargets["PAGE"] = &navTarget{target: "PAGE", ready: make(chan struct{}), start: time.Now(), done: true}
	g.beginConfirmLocked(g.navTargets["PAGE"])
	g.navTargets["PAGE"].confirm.settle(true)
	if !g.targetUnconfirmedLocked("PAGE") {
		t.Fatal("failed confirm was treated as ordinary")
	}
	refusalFromVerdict(t, reviewCommand(g, `{"id":54,"sessionId":"S-page","method":"Page.enable","params":{}}`))
}

func TestIframeHoldExtensionFrameUnderOrdinaryKeepsMainRule(t *testing.T) {
	g := iframeHoldGuard(t)
	g.targets["PAGE"] = &target{id: "PAGE", typ: "page", url: "https://ordinary.test/doc"}
	frame := &target{id: "F", typ: "iframe", url: "chrome-extension://abcdefghijklmnopabcdefghijklmnop/frame.html", parentFrame: "FRAME-dangling", shown: false}
	g.targets["F"] = frame
	frame.protected = g.decide(frame, false)
	info := targetInfo{TargetID: "F", Type: "iframe", URL: frame.url, ParentFrameID: "FRAME-dangling"}
	if !frame.protected || !g.attachedShouldHideLocked(info, "S-page") {
		t.Fatal("extension iframe under an ordinary page was auto-attachable")
	}
	if g.iframeConcealedLocked("F") {
		t.Fatal("extension iframe was ancestry-held or concealed under an ordinary page")
	}
	if g.listingHiddenLocked(info) || g.protectedIframeIDLocked("F") {
		t.Fatal("extension iframe lost main getTargetInfo/listing under an ordinary page")
	}
}

func TestIframeHoldPollutedExtensionChildFrameDoesNotProtectOrdinaryPage(t *testing.T) {
	g := iframeHoldGuard(t)
	g.observeAll([]targetInfo{{TargetID: "P", Type: "page", URL: "https://ordinary.test/framed"}})
	g.childFrames["P"] = "chrome-extension://ankmbodmgimjemnojmeddfcdlbocolob"
	if g.creatorProtectedLocked("P") {
		t.Fatal("polluted extension childFrame still protected the page")
	}
	frame := &target{id: "F", typ: "iframe", url: "https://frame.test/embed", parentFrame: "P"}
	g.targets["F"] = frame
	frame.protected = g.decide(frame, false)
	if frame.protected {
		t.Fatalf("ordinary iframe under polluted page was protected: reason=%q", g.targetReasonLocked("F"))
	}
}

func TestIframeHoldInProcessFrameUnderOrdinaryParent(t *testing.T) {
	g := iframeHoldGuard(t)
	g.targets["PAGE"] = &target{id: "PAGE", typ: "page", url: "https://ordinary.test/"}
	g.sessions["S-page"] = &session{id: "S-page", target: "PAGE", typ: "page"}
	frame := &target{id: "F", typ: "iframe", url: "https://ordinary.test/embed", parentFrame: "FRAME-inprocess", shown: false}
	g.targets["F"] = frame
	g.attachParent = "S-page"
	g.noteIframeAttachParentLocked(targetInfo{TargetID: "F", Type: "iframe", URL: frame.url, ParentFrameID: "FRAME-inprocess"})
	g.noteChildFrameLocked("FRAME-inprocess", "https://ordinary.test/frame")
	frame.protected = g.decide(frame, false)
	if frame.protected {
		t.Fatal("ordinary iframe under ordinary parent was protected because parentFrameId was not a target")
	}
	g.attachParent = ""
	if g.listingHiddenLocked(targetInfo{TargetID: "F", Type: "iframe", URL: frame.url, ParentFrameID: "FRAME-inprocess"}) {
		t.Fatal("ordinary iframe with an in-process parentFrameId was hidden from listings")
	}
}
