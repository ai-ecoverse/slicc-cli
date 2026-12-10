package cdp

import (
	"encoding/json"
	"testing"

	sliccbrowsers "github.com/ai-ecoverse/slicc-browsers"
	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const (
	btPage           = "BT-PAGE"
	btPageSession    = "S-BT-PAGE"
	btGuardSession   = "S-BT-GUARD"
	btBrowserSession = "S-BT-BROWSER"
	btPageURL        = "https://page.ordinary.test/app"
	btBrowserTarget  = "BT-BROWSER-TARGET"
	btGoneTarget     = "BT-GONE"
	btFrameTarget    = "BT-FRAME"
	btFrameSession   = "S-BT-FRAME"
	btOtherTarget    = "BT-OTHER"
	btOtherSession   = "S-BT-OTHER"
	btNestedSession  = "S-BT-NESTED"
	btFetchRefused   = "slicc: refused: Fetch.enable on the browser intercepts seven's requests too"
)

var btChildren = []struct{ name, target, session, typ, url string }{
	{"iframe", "BT-IFRAME", "S-BT-IFRAME", "iframe", "https://frame.other.test/inner"},
	{"service_worker", "BT-SW", "S-BT-SW", "service_worker", "https://page.ordinary.test/sw.js"},
	{"worker", "BT-WORKER", "S-BT-WORKER", "worker", "https://page.ordinary.test/w.js"},
	{"shared_worker", "BT-SHARED", "S-BT-SHARED", "shared_worker", "https://page.ordinary.test/shared.js"},
}

type btWire struct {
	t      *testing.T
	g      *guard
	chrome []string
	client []string
}

func btNew(t *testing.T) *btWire {
	t.Helper()
	o, err := protect.New([]string{"https://seven.sliccy.ai", "https://vault.sliccy.ai"})
	if err != nil {
		t.Fatal(err)
	}
	w := &btWire{t: t}
	w.g = newGuard(o, nil)
	w.g.relaySession = "RELAY"
	w.g.flushAsync = func(send, page [][]byte) {}
	infos := []targetInfo{
		{TargetID: btPage, Type: "page", URL: btPageURL, BrowserContextID: "CTX"},
		{TargetID: btBrowserTarget, Type: "browser"},
		{TargetID: btGoneTarget, Type: "page", URL: "https://page.ordinary.test/gone", BrowserContextID: "CTX"},
		{TargetID: btFrameTarget, Type: "iframe", URL: "https://frame.other.test/oopif", ParentFrameID: btPage, BrowserContextID: "CTX"},
		{TargetID: btOtherTarget, Type: "page", URL: "https://other.ordinary.test/doc", BrowserContextID: "CTX"},
	}
	for _, c := range btChildren {
		info := targetInfo{TargetID: c.target, Type: c.typ, URL: c.url, BrowserContextID: "CTX"}
		if c.typ == "iframe" {
			info.ParentFrameID = btPage
		}
		infos = append(infos, info)
	}
	w.g.observeAll(infos)
	w.g.mu.Lock()
	w.g.sessions[btPageSession] = &session{id: btPageSession, target: btPage, typ: "page"}
	w.g.targets[btGoneTarget].gone = true
	nt := &navTarget{target: btPage, session: btGuardSession, ready: make(chan struct{}), done: true}
	w.g.navTargets[btPage] = nt
	w.g.navSessions[btGuardSession] = nt
	for _, c := range btChildren {
		w.g.sessions[c.session] = &session{id: c.session, target: c.target, parent: btPageSession, typ: c.typ}
		nt := &navTarget{target: c.target, session: btGuardSession + "-" + c.name, ready: make(chan struct{}), done: true, worker: c.typ != "iframe"}
		w.g.navTargets[c.target] = nt
		w.g.navSessions[nt.session] = nt
	}
	w.g.mu.Unlock()
	return w
}

func (w *btWire) reset() {
	w.chrome, w.client = nil, nil
}

func (w *btWire) cmd(raw string) pageVerdict {
	w.t.Helper()
	c, id, ok := parseCommand([]byte(raw))
	v := w.g.fromCommand(c, id, ok)
	if v.blocks() {
		w.t.Fatalf("the command waits instead of being decided: %s", raw)
	}
	if v.reply != nil {
		w.client = append(w.client, string(v.reply))
	}
	for _, m := range v.send {
		w.chrome = append(w.chrome, string(m))
	}
	if v.forward != nil {
		w.chrome = append(w.chrome, string(v.forward))
	}
	return v
}

func (w *btWire) in(raw string) {
	w.t.Helper()
	v := w.g.fromBrowser([]byte(raw))
	for _, m := range v.send {
		w.chrome = append(w.chrome, string(m))
	}
	if v.forward != nil {
		w.client = append(w.client, string(v.forward))
	}
	w.client = append(w.client, btStrings(v.page)...)
}

func btStrings(in [][]byte) []string {
	var out []string
	for _, m := range in {
		out = append(out, string(m))
	}
	return out
}

func btSession(session string) string {
	if session == "" {
		return ""
	}
	return `,"sessionId":"` + session + `"`
}

func btCommand(id int, method, session string) string {
	b, _ := json.Marshal(id)
	return `{"id":` + string(b) + `,"method":"` + method + `"` + btSession(session) + `}`
}

func btRefusal(id int, session, message string) string {
	b, _ := json.Marshal(map[string]any{"code": -32000, "message": message})
	n, _ := json.Marshal(id)
	return `{"error":` + string(b) + `,"id":` + string(n) + btSession(session) + `}`
}

func btSurface(t *testing.T) string {
	t.Helper()
	s := sliccbrowsers.Default().Refusals["surface.protected"]
	if s == "" {
		t.Fatal("the pinned catalog has no surface.protected refusal")
	}
	return s
}

func (w *btWire) mustForward(raw string) {
	w.t.Helper()
	w.reset()
	w.cmd(raw)
	if len(w.client) != 0 || len(w.chrome) != 1 || w.chrome[0] != raw {
		w.t.Fatalf("%s was not forwarded as sent: chrome=%q client=%q", raw, w.chrome, w.client)
	}
}

func (w *btWire) mustRefuse(id int, method, session, message string) {
	w.t.Helper()
	w.reset()
	w.cmd(btCommand(id, method, session))
	if len(w.chrome) != 0 {
		w.t.Fatalf("%s on %q reached the browser: %q", method, session, w.chrome)
	}
	if want := btRefusal(id, session, message); len(w.client) != 1 || w.client[0] != want {
		w.t.Fatalf("%s on %q answered %q, want %s", method, session, w.client, want)
	}
}

func (w *btWire) browserSession(id int) {
	w.t.Helper()
	w.mustForward(btCommand(id, "Target.attachToBrowserTarget", ""))
	w.in(`{"id":` + itoa(int64(id)) + `,"result":{"sessionId":"` + btBrowserSession + `"}}`)
	w.g.mu.Lock()
	known := w.g.browserSessions[btBrowserSession]
	w.g.mu.Unlock()
	if !known {
		w.t.Fatal("the session from the root's Target.attachToBrowserTarget is not tracked as a browser session")
	}
}

func TestBrowserTargetRootAndBrowserSessionForwarded(t *testing.T) {
	w := btNew(t)
	w.browserSession(1)
	w.mustForward(btCommand(2, "Target.attachToBrowserTarget", btBrowserSession))
	w.reset()
	w.in(`{"id":2,"result":{"sessionId":"` + btNestedSession + `"},"sessionId":"` + btBrowserSession + `"}`)
	w.mustDeliver(2, btBrowserSession, btNestedSession)
	w.g.mu.Lock()
	nested := w.g.browserSessions[btNestedSession]
	w.g.mu.Unlock()
	if !nested {
		t.Fatal("the session from the browser session's attach is not tracked as a browser session")
	}
	w.mustRefuse(5, "Fetch.enable", btNestedSession, btFetchRefused)
	w.mustRefuse(3, "Fetch.enable", btBrowserSession, btFetchRefused)
	w.mustRefuse(4, "Fetch.enable", "", btFetchRefused)
}

func TestBrowserTargetPageSessionRefused(t *testing.T) {
	w := btNew(t)
	w.mustForward(btCommand(1, "Page.enable", btPageSession))
	w.mustRefuse(2, "Target.attachToBrowserTarget", btPageSession, btSurface(t))
	w.g.mu.Lock()
	defer w.g.mu.Unlock()
	if len(w.g.browserSessions) != 0 {
		t.Fatalf("a page session's refused call left browser sessions: %v", w.g.browserSessions)
	}
}

func TestBrowserTargetChildSessionsRefused(t *testing.T) {
	for i, c := range btChildren {
		t.Run(c.name, func(t *testing.T) {
			w := btNew(t)
			w.mustForward(btCommand(10+i, "Runtime.enable", c.session))
			w.mustRefuse(20+i, "Target.attachToBrowserTarget", c.session, btSurface(t))
		})
	}
}

func TestBrowserTargetUnderBrowserSessionRefused(t *testing.T) {
	w := btNew(t)
	w.browserSession(1)
	w.g.mu.Lock()
	w.g.sessions[btPageSession].parent = btBrowserSession
	w.g.mu.Unlock()
	w.mustRefuse(2, "Target.attachToBrowserTarget", btPageSession, btSurface(t))
}

func TestBrowserTargetExposeRefusedEverywhere(t *testing.T) {
	w := btNew(t)
	w.browserSession(1)
	for i, session := range []string{"", btBrowserSession, btPageSession} {
		w.mustRefuse(30+i, "Target.exposeDevToolsProtocol", session, btSurface(t))
	}
}

func btAttach(id int, target, session string) string {
	n, _ := json.Marshal(id)
	return `{"id":` + string(n) + `,"method":"Target.attachToTarget","params":{"targetId":"` + target + `","flatten":true}` + btSession(session) + `}`
}

func (w *btWire) mustRefuseRaw(id int, raw, session, message string) {
	w.t.Helper()
	w.reset()
	w.cmd(raw)
	if len(w.chrome) != 0 {
		w.t.Fatalf("%s reached the browser: %q", raw, w.chrome)
	}
	if want := btRefusal(id, session, message); len(w.client) != 1 || w.client[0] != want {
		w.t.Fatalf("%s answered %q, want %s", raw, w.client, want)
	}
}

func (w *btWire) mustForwardAttach(id int, target, session string) {
	w.t.Helper()
	w.reset()
	w.cmd(btAttach(id, target, session))
	if len(w.client) != 0 || len(w.chrome) != 1 {
		w.t.Fatalf("the attach to %s on %q was not forwarded: chrome=%q client=%q", target, session, w.chrome, w.client)
	}
	var m struct {
		ID        int            `json:"id"`
		Method    string         `json:"method"`
		SessionID string         `json:"sessionId"`
		Params    map[string]any `json:"params"`
	}
	if err := json.Unmarshal([]byte(w.chrome[0]), &m); err != nil || m.ID != id || m.Method != "Target.attachToTarget" || m.SessionID != session || m.Params["targetId"] != target || m.Params["flatten"] != true {
		w.t.Fatalf("the browser saw another attach: %s", w.chrome[0])
	}
}

func TestBrowserTargetAttachFromChildRefused(t *testing.T) {
	callers := []string{btPageSession}
	for _, c := range btChildren {
		callers = append(callers, c.session)
	}
	for i, caller := range callers {
		for j, target := range []string{btBrowserTarget, btGoneTarget, "BT-UNKNOWN"} {
			t.Run(caller+"/"+target, func(t *testing.T) {
				w := btNew(t)
				id := 100 + 10*i + j
				w.mustRefuseRaw(id, btAttach(id, target, caller), caller, btSurface(t))
				w.g.mu.Lock()
				defer w.g.mu.Unlock()
				if len(w.g.browserSessions) != 0 {
					t.Fatalf("a refused attach left browser sessions: %v", w.g.browserSessions)
				}
			})
		}
	}
}

func TestBrowserTargetAttachTypeFromRecord(t *testing.T) {
	w := btNew(t)
	raw := `{"id":150,"method":"Target.attachToTarget","params":{"targetId":"` + btBrowserTarget + `","flatten":true,"type":"page","targetInfo":{"type":"page"}},"sessionId":"` + btPageSession + `"}`
	w.mustRefuseRaw(150, raw, btPageSession, btSurface(t))
}

func (w *btWire) mustDeliver(id int, envelope, session string) {
	w.t.Helper()
	var m struct {
		ID        *int   `json:"id"`
		SessionID string `json:"sessionId"`
		Result    struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
		Error json.RawMessage `json:"error"`
	}
	if len(w.client) != 1 || json.Unmarshal([]byte(w.client[0]), &m) != nil || m.ID == nil || *m.ID != id || m.SessionID != envelope || m.Result.SessionID != session || m.Error != nil {
		w.t.Fatalf("the client got %q, want id %d on %q with session %s", w.client, id, envelope, session)
	}
}

func (w *btWire) confirmDocument(target, typ, url string) {
	w.t.Helper()
	for _, raw := range w.chrome {
		var m struct {
			ID        int64          `json:"id"`
			Method    string         `json:"method"`
			SessionID string         `json:"sessionId"`
			Params    map[string]any `json:"params"`
		}
		if json.Unmarshal([]byte(raw), &m) != nil || m.Method != "Target.getTargetInfo" || m.SessionID != "RELAY" || m.Params["targetId"] != target {
			continue
		}
		info, _ := json.Marshal(map[string]any{"targetId": target, "type": typ, "url": url, "title": "", "attached": true, "browserContextId": "CTX"})
		w.in(`{"id":` + itoa(m.ID) + `,"result":{"targetInfo":` + string(info) + `},"sessionId":"RELAY"}`)
		return
	}
	w.t.Fatalf("no document confirmation was asked for %s: %q", target, w.chrome)
}

func TestBrowserTargetOrdinaryAttachForwarded(t *testing.T) {
	for i, c := range []struct{ name, target, session, typ, url string }{
		{"oopif", btFrameTarget, btFrameSession, "iframe", "https://frame.other.test/oopif"},
		{"page", btOtherTarget, btOtherSession, "page", "https://other.ordinary.test/doc"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := btNew(t)
			w.g.mu.Lock()
			nt := &navTarget{target: c.target, session: btGuardSession + "-" + c.name, ready: make(chan struct{}), done: true, worker: false}
			w.g.navTargets[c.target] = nt
			w.g.navSessions[nt.session] = nt
			w.g.mu.Unlock()
			id := 160 + i
			w.mustForwardAttach(id, c.target, btPageSession)
			w.reset()
			reply := `{"id":` + itoa(int64(id)) + `,"result":{"sessionId":"` + c.session + `"},"sessionId":"` + btPageSession + `"}`
			w.in(reply)
			if len(w.client) != 0 {
				t.Fatalf("the attach answer reached the client before its document was confirmed: %q", w.client)
			}
			w.confirmDocument(c.target, c.typ, c.url)
			w.mustDeliver(id, btPageSession, c.session)
			w.g.mu.Lock()
			browser := w.g.browserSessions[c.session]
			w.g.mu.Unlock()
			if browser {
				t.Fatal("an ordinary attach was tracked as a browser session")
			}
			w.mustForward(btCommand(170+i, "Runtime.enable", c.session))
		})
	}
}

func (w *btWire) verifyRoot(target string) {
	w.t.Helper()
	var call struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(w.g.beginRootRead(), &call); err != nil {
		w.t.Fatal(err)
	}
	w.in(`{"id":` + itoa(call.ID) + `,"result":{"targetInfo":{"targetId":"` + target + `","type":"browser","url":"","title":"","attached":true}}}`)
	w.g.endRootRead()
	w.reset()
}

func TestBrowserTargetRootAttachNeedsVerifiedRoot(t *testing.T) {
	w := btNew(t)
	w.mustRefuseRaw(169, btAttach(169, btBrowserTarget, ""), "", btSurface(t))
	w.g.mu.Lock()
	defer w.g.mu.Unlock()
	if len(w.g.browserSessions) != 0 {
		t.Fatalf("a refused attach left browser sessions: %v", w.g.browserSessions)
	}
}

func TestBrowserTargetRootAttachRegistersBrowserSession(t *testing.T) {
	w := btNew(t)
	w.verifyRoot(btBrowserTarget)
	w.mustForwardAttach(170, btBrowserTarget, "")
	w.g.mu.Lock()
	before := w.g.browserSessions[btBrowserSession]
	w.g.mu.Unlock()
	if before {
		t.Fatal("the browser session was tracked before the answer")
	}
	w.reset()
	w.in(`{"id":170,"result":{"sessionId":"` + btBrowserSession + `"}}`)
	w.g.mu.Lock()
	known := w.g.browserSessions[btBrowserSession]
	w.g.mu.Unlock()
	if !known {
		t.Fatalf("the session from the root's attach to the browser target is not tracked as a browser session; client=%q", w.client)
	}
	w.mustRefuse(171, "Fetch.enable", btBrowserSession, btFetchRefused)
}

func btScoped(id int, method, params, session string) string {
	return `{"id":` + itoa(int64(id)) + `,"method":"` + method + `"` + params + btSession(session) + `}`
}

func btCallers() []struct{ name, session string } {
	callers := []struct{ name, session string }{{"root", ""}, {"browser", btBrowserSession}, {"page", btPageSession}}
	for _, c := range btChildren {
		callers = append(callers, struct{ name, session string }{c.name, c.session})
	}
	return callers
}

var btDownloadForms = []string{
	`,"params":{"behavior":"deny"}`,
	`,"params":{"behavior":"default"}`,
	`,"params":{"behavior":"allow","downloadPath":"/tmp/bt"}`,
	`,"params":{"behavior":"allowAndName","downloadPath":"/tmp/bt","eventsEnabled":true}`,
	`,"params":{"behavior":"deny","browserContextId":"CTX"}`,
}

func TestBrowserTargetCacheAndPageDownloadsRefused(t *testing.T) {
	for i, caller := range btCallers() {
		forms := []struct{ method, params string }{{"Network.clearBrowserCache", ""}}
		for _, p := range btDownloadForms {
			forms = append(forms, struct{ method, params string }{"Page.setDownloadBehavior", p})
		}
		for j, f := range forms {
			t.Run(caller.name+"/"+f.method+itoa(int64(j)), func(t *testing.T) {
				w := btNew(t)
				w.browserSession(1)
				id := 200 + 10*i + j
				w.mustRefuseRaw(id, btScoped(id, f.method, f.params, caller.session), caller.session, btSurface(t))
			})
		}
	}
}

func TestBrowserTargetDownloadBehaviorFromChildRefused(t *testing.T) {
	for i, caller := range btCallers()[2:] {
		for j, p := range btDownloadForms {
			t.Run(caller.name+itoa(int64(j)), func(t *testing.T) {
				w := btNew(t)
				w.browserSession(1)
				id := 300 + 10*i + j
				w.mustRefuseRaw(id, btScoped(id, "Browser.setDownloadBehavior", p, caller.session), caller.session, btSurface(t))
			})
		}
	}
}

func TestBrowserTargetDownloadBehaviorBrowserRouteUnchanged(t *testing.T) {
	for i, session := range []string{"", btBrowserSession} {
		for j, p := range btDownloadForms {
			w := btNew(t)
			w.browserSession(1)
			id := 400 + 10*i + j
			w.mustForward(btScoped(id, "Browser.setDownloadBehavior", p, session))
		}
	}
}

func TestBrowserTargetProcessControls(t *testing.T) {
	btCheckSurfaceControls(t, []struct{ method, params string }{
		{"Browser.crash", ""}, {"Browser.crashGpuProcess", ""},
		{"Browser.executeBrowserCommand", `,"params":{"commandId":"closeTabSearch"}`},
		{"Target.setRemoteLocations", `,"params":{"locations":[]}`},
		{"Tethering.bind", `,"params":{"port":12345}`}, {"Tethering.unbind", `,"params":{"port":12345}`}, {"Tethering.unknown", ""},
		{"Memory.setPressureNotificationsSuppressed", `,"params":{"suppressed":false}`},
		{"Memory.simulatePressureNotification", `,"params":{"level":"moderate"}`},
		{"Memory.forciblyPurgeJavaScriptMemory", ""}, {"Memory.prepareForLeakDetection", ""}, {"Memory.getDOMCountersForLeakDetection", ""},
		{"Memory.startSampling", ""}, {"Memory.stopSampling", ""}, {"Memory.getBrowserSamplingProfile", ""},
		{"Memory.getSamplingProfile", ""}, {"Memory.getAllTimeSamplingProfile", ""}, {"Tracing.requestMemoryDump", ""},
	})
}

func TestBrowserTargetManagementControls(t *testing.T) {
	const app = `,"params":{"manifestId":"https://page.ordinary.test/app"}`
	const storage = `,"params":{"id":"BT-EXT","storageArea":"local"}`
	btCheckSurfaceControls(t, []struct{ method, params string }{
		{"Browser.setDockTile", `,"params":{"badgeLabel":"test"}`},
		{"Security.setIgnoreCertificateErrors", `,"params":{"ignore":true}`}, {"Security.setIgnoreCertificateErrors", `,"params":{"ignore":false}`},
		{"Security.setOverrideCertificateErrors", `,"params":{"override":true}`}, {"Security.setOverrideCertificateErrors", `,"params":{"override":false}`},
		{"Extensions.getExtensions", ""}, {"Extensions.loadUnpacked", `,"params":{"path":"fixture"}`}, {"Extensions.uninstall", `,"params":{"id":"BT-EXT"}`},
		{"Extensions.triggerAction", `,"params":{"id":"BT-EXT","targetId":"BT-OTHER"}`}, {"Extensions.getStorageItems", storage}, {"Extensions.clearStorageItems", storage},
		{"Extensions.setStorageItems", `,"params":{"id":"BT-EXT","storageArea":"local","values":{}}`}, {"Extensions.removeStorageItems", `,"params":{"id":"BT-EXT","storageArea":"local","keys":[]}`},
		{"Extensions.unknown", ""},
		{"PWA.changeAppUserSettings", app}, {"PWA.install", app}, {"PWA.launch", app}, {"PWA.uninstall", app}, {"PWA.openCurrentPageInApp", app},
		{"PWA.launchFilesInApp", `,"params":{"manifestId":"https://page.ordinary.test/app","files":["fixture"]}`},
	})
}

func TestBrowserTargetSharedDiagnostics(t *testing.T) {
	btCheckSurfaceControls(t, []struct{ method, params string }{
		{"Browser.getBrowserCommandLine", ""}, {"SystemInfo.getInfo", ""}, {"SystemInfo.getProcessInfo", ""},
		{"Browser.getHistograms", ""}, {"Browser.getHistograms", `,"params":{"query":"Fixture","delta":true}`},
		{"Browser.getHistogram", `,"params":{"name":"Fixture"}`}, {"Browser.getHistogram", `,"params":{"name":"Fixture","delta":true}`},
	})
}

func TestBrowserTargetManagementNeighbors(t *testing.T) {
	w := btNew(t)
	w.mustForward(btScoped(1, "PWA.getOsAppState", `,"params":{"manifestId":"https://page.ordinary.test/app"}`, ""))
	w.mustForward(btCommand(2, "Security.enable", btPageSession))
}

func btCheckSurfaceControls(t *testing.T, forms []struct{ method, params string }) {
	t.Helper()
	for _, caller := range btCallers() {
		for i, f := range forms {
			t.Run(caller.name+"/"+f.method, func(t *testing.T) {
				w := btNew(t)
				w.browserSession(1)
				id := 10 + i
				w.mustRefuseRaw(id, btScoped(id, f.method, f.params, caller.session), caller.session, btSurface(t))
				w.mustForward(btCommand(id+1, "Browser.getVersion", caller.session))
			})
		}
	}
}

func TestBrowserTargetCacheSettingUnchanged(t *testing.T) {
	w := btNew(t)
	w.mustRefuseRaw(260, btScoped(260, "Network.setExtraHTTPHeaders", `,"params":{"headers":{"X-Test":"1"}}`, btPageSession), btPageSession, "slicc: refused: "+refusedSessionSettings)
}

func TestBrowserTargetCancelDownloadScope(t *testing.T) {
	params := `,"params":{"browserContextId":"CTX","guid":"BT-GUID"}`
	for i, caller := range btCallers()[2:] {
		t.Run(caller.name, func(t *testing.T) {
			w := btNew(t)
			w.browserSession(1)
			id := 500 + i
			w.mustRefuseRaw(id, btScoped(id, "Browser.cancelDownload", params, caller.session), caller.session, btSurface(t))
		})
	}
	for i, session := range []string{"", btBrowserSession} {
		w := btNew(t)
		w.browserSession(1)
		w.mustForward(btScoped(520+i, "Browser.cancelDownload", params, session))
	}
}
