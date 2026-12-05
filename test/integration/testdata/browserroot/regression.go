package cdp

import (
	"encoding/json"
	"strings"
	"testing"

	sliccbrowsers "github.com/ai-ecoverse/slicc-browsers"
	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const (
	brRootA       = "BR-HOST-1"
	brRootB       = "BR-HOST-2"
	brRelayA      = "BR-HOST-3"
	brRelayB      = "BR-HOST-4"
	brPeer        = "BR-HOST-5"
	brDedicated   = "BR-HOST-6"
	brPage        = "BR-PAGE"
	brPageURL     = "https://page.ordinary.test/app"
	brWorker      = "BR-WORKER"
	brRootSession = "S-BR-ROOT"
	brDedSession  = "S-BR-DEDICATED"
	brCutSession  = "S-BR-CUT"
)

var brHosts = []string{brRootA, brRootB, brRelayA, brRelayB, brPeer}

type brWire struct {
	t      *testing.T
	g      *guard
	chrome []string
	client []string
}

func brGuard(t *testing.T, relay string) *brWire {
	t.Helper()
	o, err := protect.New([]string{"https://seven.sliccy.ai", "https://vault.sliccy.ai"})
	if err != nil {
		t.Fatal(err)
	}
	w := &brWire{t: t, g: newGuard(o, nil)}
	w.g.relaySession = relay
	w.g.flushAsync = func(send, page [][]byte) {}
	return w
}

func brInfo(id, typ, url string, attached bool) string {
	b, _ := json.Marshal(map[string]any{"targetId": id, "type": typ, "title": "", "url": url, "attached": attached, "canAccessOpener": false})
	return string(b)
}

func brBrowser(id string) string {
	return brInfo(id, "browser", "", true)
}

func brSnapshot(order []string) []targetInfo {
	var out []targetInfo
	for _, id := range order {
		out = append(out, targetInfo{TargetID: id, Type: "browser"})
	}
	return append(out, targetInfo{TargetID: brPage, Type: "page", URL: brPageURL, BrowserContextID: "CTX"}, targetInfo{TargetID: brWorker, Type: "service_worker", URL: "https://page.ordinary.test/sw.js", BrowserContextID: "CTX"})
}

func (w *brWire) deliver(out []byte) {
	if out = w.g.scrub(out); out != nil {
		w.client = append(w.client, string(out))
	}
}

func (w *brWire) in(raw string) {
	w.t.Helper()
	v := w.g.fromBrowser([]byte(raw))
	for _, m := range v.send {
		w.chrome = append(w.chrome, string(m))
	}
	if v.forward != nil {
		w.deliver(v.forward)
	}
	for _, m := range v.page {
		w.deliver(m)
	}
}

func (w *brWire) cmd(raw string) {
	w.t.Helper()
	c, id, ok := parseCommand([]byte(raw))
	v := w.g.fromCommand(c, id, ok)
	if v.blocks() {
		w.t.Fatalf("the command waits instead of being decided: %s", raw)
	}
	if v.reply != nil {
		w.deliver(v.reply)
	}
	for _, m := range v.send {
		w.chrome = append(w.chrome, string(m))
	}
	if v.forward != nil {
		w.chrome = append(w.chrome, string(v.forward))
	}
}

func (w *brWire) reset() {
	w.chrome, w.client = nil, nil
}

func (w *brWire) readRoot() int64 {
	w.t.Helper()
	var call struct {
		ID        int64           `json:"id"`
		Method    string          `json:"method"`
		SessionID *string         `json:"sessionId"`
		Params    json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal(w.g.beginRootRead(), &call); err != nil {
		w.t.Fatal(err)
	}
	if call.Method != "Target.getTargetInfo" || call.SessionID != nil || len(call.Params) != 0 || call.ID < relayIDBase {
		w.t.Fatalf("the root read is not a private Target.getTargetInfo without sessionId or targetId: %+v", call)
	}
	return call.ID
}

func (w *brWire) verify(root string) {
	w.t.Helper()
	id := w.readRoot()
	w.in(`{"id":` + itoa(id) + `,"result":{"targetInfo":` + brBrowser(root) + `}}`)
	w.g.endRootRead()
	if len(w.client) != 0 {
		w.t.Fatalf("the root read reached the client: %q", w.client)
	}
	w.reset()
}

func brStream(t *testing.T, root, relay string, order []string) *brWire {
	t.Helper()
	w := brGuard(t, "S-RELAY-"+relay)
	w.verify(root)
	w.g.observeAll(brSnapshot(order))
	return w
}

func brReverse(in []string) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[len(in)-1-i] = s
	}
	return out
}

func brListReply(id int, session string, order []string) string {
	var items []string
	for _, h := range order {
		items = append(items, brBrowser(h))
	}
	items = append(items, brInfo(brPage, "page", brPageURL, false), brInfo(brWorker, "service_worker", "https://page.ordinary.test/sw.js", false))
	return `{"id":` + itoa(int64(id)) + `,"result":{"targetInfos":[` + strings.Join(items, ",") + `]}` + brEnvelope(session) + `}`
}

func brEnvelope(session string) string {
	if session == "" {
		return ""
	}
	return `,"sessionId":"` + session + `"`
}

func brCreated(method, session, info string) string {
	return `{"method":"` + method + `","params":{"targetInfo":` + info + `}` + brEnvelope(session) + `}`
}

func (w *brWire) listed() []string {
	w.t.Helper()
	if len(w.client) != 1 {
		w.t.Fatalf("want one listing, got %q", w.client)
	}
	var m struct {
		Result struct {
			TargetInfos []struct {
				TargetID string `json:"targetId"`
				Type     string `json:"type"`
			} `json:"targetInfos"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(w.client[0]), &m); err != nil {
		w.t.Fatal(err)
	}
	var ids []string
	for _, ti := range m.Result.TargetInfos {
		ids = append(ids, ti.Type+":"+ti.TargetID)
	}
	return ids
}

func (w *brWire) list(id int, session string, order []string) []string {
	w.t.Helper()
	w.reset()
	w.cmd(`{"id":` + itoa(int64(id)) + `,"method":"Target.getTargets","params":{"filter":[{}]}` + brEnvelope(session) + `}`)
	if len(w.chrome) != 1 {
		w.t.Fatalf("Target.getTargets was not forwarded: %q %q", w.chrome, w.client)
	}
	w.reset()
	w.in(brListReply(id, session, order))
	return w.listed()
}

func (w *brWire) events(session string, order []string) []string {
	w.t.Helper()
	w.reset()
	for _, h := range order {
		w.in(brCreated("Target.targetCreated", session, brBrowser(h)))
		w.in(brCreated("Target.targetInfoChanged", session, brBrowser(h)))
	}
	w.in(brCreated("Target.targetCreated", session, brInfo(brPage, "page", brPageURL, false)))
	var got []string
	for _, raw := range w.client {
		var m struct {
			Method string `json:"method"`
			Params struct {
				TargetInfo struct {
					TargetID string `json:"targetId"`
					Type     string `json:"type"`
				} `json:"targetInfo"`
			} `json:"params"`
		}
		_ = json.Unmarshal([]byte(raw), &m)
		got = append(got, m.Method+":"+m.Params.TargetInfo.Type+":"+m.Params.TargetInfo.TargetID)
	}
	return got
}

func brSame(t *testing.T, what string, got, want []string) {
	t.Helper()
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("%s: got %q, want %q", what, got, want)
	}
}

func brSurface(t *testing.T) string {
	t.Helper()
	s := sliccbrowsers.Default().Refusals["surface.protected"]
	if s == "" {
		t.Fatal("the pinned catalog has no surface.protected refusal")
	}
	return s
}

func (w *brWire) refusedNoSend(raw, want string) {
	w.t.Helper()
	w.reset()
	w.cmd(raw)
	if len(w.chrome) != 0 {
		w.t.Fatalf("%s reached the browser: %q", raw, w.chrome)
	}
	var m struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if len(w.client) != 1 || json.Unmarshal([]byte(w.client[0]), &m) != nil || m.Error.Message != want {
		w.t.Fatalf("%s answered %q, want %q", raw, w.client, want)
	}
}

func brSameJSON(a, b string) bool {
	var x, y any
	if json.Unmarshal([]byte(a), &x) != nil || json.Unmarshal([]byte(b), &y) != nil {
		return false
	}
	p, _ := json.Marshal(x)
	q, _ := json.Marshal(y)
	return string(p) == string(q)
}

func (w *brWire) forwarded(raw string) {
	w.t.Helper()
	w.reset()
	w.cmd(raw)
	if len(w.client) != 0 || len(w.chrome) != 1 || !brSameJSON(w.chrome[0], raw) {
		w.t.Fatalf("%s was not forwarded as sent: chrome=%q client=%q", raw, w.chrome, w.client)
	}
}

func (w *brWire) sent(raw string) {
	w.t.Helper()
	w.reset()
	w.cmd(raw)
	if len(w.client) != 0 || len(w.chrome) != 1 {
		w.t.Fatalf("%s was not sent on: chrome=%q client=%q", raw, w.chrome, w.client)
	}
}

func brAttach(id int, target, session string) string {
	return `{"id":` + itoa(int64(id)) + `,"method":"Target.attachToTarget","params":{"targetId":"` + target + `","flatten":true}` + brEnvelope(session) + `}`
}

func brNamed(id int, method, target, session string) string {
	return `{"id":` + itoa(int64(id)) + `,"method":"` + method + `","params":{"targetId":"` + target + `"}` + brEnvelope(session) + `}`
}

func brAttached(parent, session, info string) string {
	return `{"method":"Target.attachedToTarget","params":{"sessionId":"` + session + `","targetInfo":` + info + `,"waitingForDebugger":false}` + brEnvelope(parent) + `}`
}

func (w *brWire) siblingsRefused(t *testing.T, base int, root string, session string, hosts ...string) {
	t.Helper()
	if len(hosts) == 0 {
		hosts = brHosts
	}
	for i, h := range hosts {
		if h == root {
			continue
		}
		w.refusedNoSend(brAttach(base+3*i, h, session), brSurface(t))
		w.refusedNoSend(brNamed(base+3*i+1, "Target.getTargetInfo", h, session), brSurface(t))
		w.refusedNoSend(brNamed(base+3*i+2, "Target.activateTarget", h, session), brSurface(t))
	}
}

func TestBrowserRootTwoStreamsListAndEventOrders(t *testing.T) {
	orders := [][]string{brHosts, brReverse(brHosts), {brPeer, brRelayB, brRootA, brRelayA, brRootB}}
	for i, order := range orders {
		a := brStream(t, brRootA, brRelayA, order)
		b := brStream(t, brRootB, brRelayB, brReverse(order))
		for _, s := range []struct {
			w    *brWire
			root string
		}{{a, brRootA}, {b, brRootB}} {
			brSame(t, "list order "+itoa(int64(i)), s.w.list(10+i, "", order), []string{"browser:" + s.root, "page:" + brPage, "service_worker:" + brWorker})
			brSame(t, "reversed list "+itoa(int64(i)), s.w.list(20+i, "", brReverse(order)), []string{"browser:" + s.root, "page:" + brPage, "service_worker:" + brWorker})
			brSame(t, "events "+itoa(int64(i)), s.w.events("", order), []string{"Target.targetCreated:browser:" + s.root, "Target.targetInfoChanged:browser:" + s.root, "Target.targetCreated:page:" + brPage})
			brSame(t, "reversed events "+itoa(int64(i)), s.w.events("", brReverse(order)), []string{"Target.targetCreated:browser:" + s.root, "Target.targetInfoChanged:browser:" + s.root, "Target.targetCreated:page:" + brPage})
			s.w.siblingsRefused(t, 100, s.root, "")
		}
	}
}

func TestBrowserRootPeerFirstSeenAttached(t *testing.T) {
	w := brGuard(t, "S-RELAY")
	w.verify(brRootA)
	w.in(brCreated("Target.targetCreated", "", brBrowser(brPeer)))
	w.in(brCreated("Target.targetCreated", "", brBrowser(brRelayA)))
	w.in(brCreated("Target.targetCreated", "", brBrowser(brRootA)))
	if len(w.client) != 1 || !strings.Contains(w.client[0], brRootA) {
		t.Fatalf("peers seen attached before the root reached the client: %q", w.client)
	}
	w.siblingsRefused(t, 10, brRootA, "", brPeer, brRelayA)
}

func TestBrowserRootMissingFromSnapshot(t *testing.T) {
	w := brGuard(t, "S-RELAY")
	w.verify(brRootA)
	w.g.observeAll(brSnapshot([]string{brPeer, brRelayA}))
	brSame(t, "listing without the root", w.list(1, "", []string{brPeer, brRelayA}), []string{"page:" + brPage, "service_worker:" + brWorker})
	brSame(t, "events", w.events("", []string{brPeer, brRootA}), []string{"Target.targetCreated:browser:" + brRootA, "Target.targetInfoChanged:browser:" + brRootA, "Target.targetCreated:page:" + brPage})
	w.forwarded(brAttach(2, brRootA, ""))
}

func TestBrowserRootSelfReadFailures(t *testing.T) {
	for _, c := range []struct {
		name, reply string
		seed        []targetInfo
	}{
		{"error", `{"error":{"code":-32601,"message":"not found"}}`, nil},
		{"page", `{"result":{"targetInfo":` + brInfo(brRootA, "page", brPageURL, true) + `}}`, nil},
		{"empty id", `{"result":{"targetInfo":` + brBrowser("") + `}}`, nil},
		{"no info", `{"result":{}}`, nil},
		{"contradicts its record", `{"result":{"targetInfo":` + brBrowser(brRootA) + `}}`, []targetInfo{{TargetID: brRootA, Type: "page", URL: brPageURL}}},
		{"other envelope", `{"result":{"targetInfo":` + brBrowser(brRootA) + `},"sessionId":"S-RELAY"}`, nil},
		{"unanswered", "", nil},
		{"late", "late", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := brGuard(t, "S-RELAY")
			if c.seed != nil {
				w.g.observeAll(c.seed)
			}
			id := w.readRoot()
			switch c.reply {
			case "", "late":
			default:
				w.in(`{"id":` + itoa(id) + `,` + strings.TrimPrefix(c.reply, "{"))
			}
			w.g.endRootRead()
			if c.reply == "late" {
				w.in(`{"id":` + itoa(id) + `,"result":{"targetInfo":` + brBrowser(brRootA) + `}}`)
			}
			w.reset()
			hosts := brHosts
			if c.seed != nil {
				hosts = brHosts[1:]
			}
			w.g.observeAll(brSnapshot(hosts))
			brSame(t, "listing", w.list(1, "", hosts), []string{"page:" + brPage, "service_worker:" + brWorker})
			brSame(t, "events", w.events("", hosts), []string{"Target.targetCreated:page:" + brPage})
			for i, h := range hosts {
				w.refusedNoSend(brAttach(10+i, h, ""), brSurface(t))
			}
		})
	}
}

func TestBrowserRootRetiresOnDestroyAndTypeChange(t *testing.T) {
	for _, c := range []struct{ name, event string }{
		{"destroyed publicly", `{"method":"Target.targetDestroyed","params":{"targetId":"` + brRootA + `"}}`},
		{"destroyed privately", `{"method":"Target.targetDestroyed","params":{"targetId":"` + brRootA + `"},"sessionId":"S-RELAY"}`},
		{"crashed", `{"method":"Target.targetCrashed","params":{"targetId":"` + brRootA + `","status":"crashed","errorCode":1}}`},
		{"type change", brCreated("Target.targetInfoChanged", "S-RELAY", brInfo(brRootA, "page", brPageURL, true))},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := brStream(t, brRootA, brRelayA, brHosts)
			w.forwarded(brAttach(1, brRootA, ""))
			w.reset()
			w.in(c.event)
			if strings.HasPrefix(c.name, "destroyed publicly") || c.name == "crashed" {
				if len(w.client) != 1 || !strings.Contains(w.client[0], brRootA) {
					t.Fatalf("the root's own end did not reach the client: %q", w.client)
				}
			}
			w.reset()
			w.in(brCreated("Target.targetCreated", "", brBrowser(brRootA)))
			w.in(brCreated("Target.targetCreated", "S-RELAY", brBrowser(brRootA)))
			w.in(brCreated("Target.targetInfoChanged", "", brBrowser(brRootA)))
			if len(w.client) != 0 {
				t.Fatalf("a retired root was announced again: %q", w.client)
			}
			brSame(t, "listing", w.list(2, "", brHosts), []string{"page:" + brPage, "service_worker:" + brWorker})
			for i, h := range brHosts {
				w.refusedNoSend(brAttach(10+i, h, ""), brSurface(t))
			}
			w.reset()
			w.in(`{"id":1,"result":{"sessionId":"` + brRootSession + `"}}`)
			w.g.mu.Lock()
			browser := w.g.browserSessions[brRootSession]
			w.g.mu.Unlock()
			if browser || len(w.client) != 1 || !strings.Contains(w.client[0], brSurface(t)) {
				t.Fatalf("a named attach answered after the root ended was granted: client=%q browser=%t", w.client, browser)
			}
		})
	}
}

func TestBrowserRootReconnectReadsAfresh(t *testing.T) {
	old := brStream(t, brRootA, brRelayA, brHosts)
	brSame(t, "first socket", old.list(1, "", brHosts), []string{"browser:" + brRootA, "page:" + brPage, "service_worker:" + brWorker})
	fresh := brStream(t, brRootB, brRelayB, brHosts)
	brSame(t, "second socket", fresh.list(1, "", brHosts), []string{"browser:" + brRootB, "page:" + brPage, "service_worker:" + brWorker})
	fresh.refusedNoSend(brAttach(2, brRootA, ""), brSurface(t))
}

func TestBrowserRootPrivateAndPublicEnvelopes(t *testing.T) {
	w := brStream(t, brRootA, brRelayA, brHosts)
	w.forwarded(`{"id":1,"method":"Target.attachToBrowserTarget"}`)
	w.reset()
	w.in(`{"id":1,"result":{"sessionId":"S-BR-B"}}`)
	w.reset()
	for _, h := range brHosts {
		w.in(brCreated("Target.targetCreated", "S-RELAY-"+brRelayA, brBrowser(h)))
	}
	w.in(brCreated("Target.targetCreated", "S-RELAY-"+brRelayA, brInfo(brPage, "page", brPageURL, false)))
	if len(w.client) != 0 {
		t.Fatalf("private discovery reached the client: %q", w.client)
	}
	for _, envelope := range []string{"", "S-BR-B"} {
		brSame(t, "public "+envelope, w.events(envelope, brHosts), []string{"Target.targetCreated:browser:" + brRootA, "Target.targetInfoChanged:browser:" + brRootA, "Target.targetCreated:page:" + brPage})
		brSame(t, "list "+envelope, w.list(5, envelope, brReverse(brHosts)), []string{"browser:" + brRootA, "page:" + brPage, "service_worker:" + brWorker})
	}
	w.reset()
	for _, h := range brHosts {
		w.in(`{"method":"Target.targetDestroyed","params":{"targetId":"` + h + `"}}`)
	}
	if len(w.client) != 1 || !strings.Contains(w.client[0], brRootA) {
		t.Fatalf("destroy events for other browser targets reached the client: %q", w.client)
	}
}

func TestBrowserRootNamedAttachPositive(t *testing.T) {
	w := brStream(t, brRootA, brRelayA, brHosts)
	w.forwarded(brAttach(7, brRootA, ""))
	w.reset()
	w.in(brAttached("", brRootSession, brBrowser(brRootA)))
	w.g.mu.Lock()
	early := w.g.browserSessions[brRootSession]
	w.g.mu.Unlock()
	if !early {
		t.Fatal("the root's session was not a browser session before its announcement was delivered")
	}
	w.in(`{"id":7,"result":{"sessionId":"` + brRootSession + `"}}`)
	if len(w.client) != 2 || !strings.Contains(w.client[0], "Target.attachedToTarget") || !strings.Contains(w.client[0], brRootA) || !strings.Contains(w.client[1], `"id":7`) || !strings.Contains(w.client[1], brRootSession) {
		t.Fatalf("the root attach reached the client as %q, want the announcement then the answer", w.client)
	}
	w.forwarded(`{"id":8,"method":"Browser.getVersion","sessionId":"` + brRootSession + `"}`)
	w.forwarded(`{"id":9,"method":"Target.getTargetInfo","sessionId":"` + brRootSession + `"}`)
	w.reset()
	w.in(`{"id":9,"result":{"targetInfo":` + brBrowser(brRootA) + `},"sessionId":"` + brRootSession + `"}`)
	if len(w.client) != 1 || !strings.Contains(w.client[0], brRootA) {
		t.Fatalf("the root session's own info: %q", w.client)
	}
	w.forwarded(`{"id":10,"method":"Target.detachFromTarget","params":{"sessionId":"` + brRootSession + `"}}`)
	w.siblingsRefused(t, 100, brRootA, brRootSession)
}

func TestBrowserRootDedicatedAttachSeparate(t *testing.T) {
	w := brStream(t, brRootA, brRelayA, brHosts)
	w.forwarded(`{"id":3,"method":"Target.attachToBrowserTarget"}`)
	w.reset()
	w.in(brCreated("Target.targetCreated", "S-RELAY-"+brRelayA, brBrowser(brDedicated)))
	w.in(brCreated("Target.targetCreated", "", brBrowser(brDedicated)))
	w.in(brAttached("", brDedSession, brBrowser(brDedicated)))
	w.in(`{"id":3,"result":{"sessionId":"` + brDedSession + `"}}`)
	if len(w.client) != 2 || !strings.Contains(w.client[0], "Target.attachedToTarget") || !strings.Contains(w.client[1], `"id":3`) {
		t.Fatalf("the dedicated session reached the client as %q", w.client)
	}
	w.g.mu.Lock()
	known := w.g.browserSessions[brDedSession]
	w.g.mu.Unlock()
	if !known {
		t.Fatal("the dedicated session is not a browser session")
	}
	w.forwarded(`{"id":20,"method":"Browser.getVersion","sessionId":"` + brDedSession + `"}`)
	w.sent(`{"id":21,"method":"Target.createBrowserContext","sessionId":"` + brDedSession + `"}`)
	w.forwarded(`{"id":22,"method":"Target.getTargets","sessionId":"` + brDedSession + `"}`)
	w.reset()
	w.in(`{"id":22,"result":{"targetInfos":[` + brBrowser(brDedicated) + `,` + brBrowser(brRootA) + `]},"sessionId":"` + brDedSession + `"}`)
	brSame(t, "listing on the dedicated session", w.listed(), []string{"browser:" + brRootA})
	w.forwarded(`{"id":23,"method":"Target.getTargetInfo","sessionId":"` + brDedSession + `"}`)
	w.reset()
	w.in(`{"id":23,"result":{"targetInfo":` + brBrowser(brDedicated) + `},"sessionId":"` + brDedSession + `"}`)
	if len(w.client) != 1 || !strings.Contains(w.client[0], "No target with given id found") {
		t.Fatalf("the dedicated session's target was shown: %q", w.client)
	}
	w.refusedNoSend(brAttach(24, brDedicated, ""), brSurface(t))
	w.refusedNoSend(brAttach(25, brDedicated, brDedSession), brSurface(t))
	w.forwarded(brAttach(26, brRootA, brDedSession))
}

func TestBrowserRootUnrequestedAttachCut(t *testing.T) {
	w := brStream(t, brRootA, brRelayA, brHosts)
	w.in(brAttached("", brCutSession, brBrowser(brPeer)))
	if len(w.client) != 0 || len(w.chrome) != 1 || !strings.Contains(w.chrome[0], "Target.detachFromTarget") || !strings.Contains(w.chrome[0], brCutSession) {
		t.Fatalf("an unrequested browser attachment: client=%q chrome=%q", w.client, w.chrome)
	}
	w.refusedNoSend(`{"id":5,"method":"Browser.getVersion","sessionId":"`+brCutSession+`"}`, brSurface(t))
	w.reset()
	w.in(`{"method":"Target.detachedFromTarget","params":{"sessionId":"` + brCutSession + `","targetId":"` + brPeer + `"}}`)
	if len(w.client) != 0 {
		t.Fatalf("the cut session's detach reached the client: %q", w.client)
	}
	const unknown = "BR-HOST-UNSEEN"
	w.forwarded(brAttach(6, unknown, ""))
	w.reset()
	w.in(brAttached("", "S-BR-UNSEEN", brBrowser(unknown)))
	w.in(`{"id":6,"result":{"sessionId":"S-BR-UNSEEN"}}`)
	if len(w.client) != 1 || !strings.Contains(w.client[0], brSurface(t)) || len(w.chrome) != 1 || !strings.Contains(w.chrome[0], "Target.detachFromTarget") {
		t.Fatalf("a named attach that turned out to be another browser target: client=%q chrome=%q", w.client, w.chrome)
	}
	w.forwarded(`{"id":7,"method":"Target.attachToBrowserTarget"}`)
	w.reset()
	w.in(brAttached("", "S-BR-RACE", brBrowser(unknown)))
	w.in(brAttached("", brDedSession, brBrowser(brDedicated)))
	w.in(`{"id":7,"result":{"sessionId":"` + brDedSession + `"}}`)
	if len(w.client) != 2 || !strings.Contains(w.client[0], brDedSession) {
		t.Fatalf("one dedicated attach let a second browser attachment through: %q", w.client)
	}
	w.forwarded(`{"id":8,"method":"Target.attachToBrowserTarget"}`)
	w.reset()
	w.in(brAttached("", "S-BR-STALE", brBrowser(brPeer)))
	w.in(`{"id":8,"result":{"sessionId":"S-BR-STALE"}}`)
	w.g.mu.Lock()
	stale := w.g.browserSessions["S-BR-STALE"]
	w.g.mu.Unlock()
	if stale || len(w.client) != 1 || !strings.Contains(w.client[0], brSurface(t)) {
		t.Fatalf("a dedicated answer naming a session on an older browser target: client=%q browser=%t", w.client, stale)
	}
}

func TestBrowserRootRelayAttachDuringSetup(t *testing.T) {
	w := brGuard(t, "")
	id := w.readRoot()
	w.in(`{"id":` + itoa(id) + `,"result":{"targetInfo":` + brBrowser(brRootA) + `}}`)
	w.in(brAttached("", "S-RELAY-SETUP", brBrowser(brRelayA)))
	if len(w.chrome) != 0 {
		t.Fatalf("the guard detached its own session during setup: %q", w.chrome)
	}
	w.g.setRelaySession("S-RELAY-SETUP")
	w.g.endRootRead()
	w.g.observeAll(brSnapshot(brHosts))
	brSame(t, "listing", w.list(1, "", brHosts), []string{"browser:" + brRootA, "page:" + brPage, "service_worker:" + brWorker})
}

func TestBrowserRootRecheckedAtDelivery(t *testing.T) {
	w := brStream(t, brRootA, brRelayA, brHosts)
	held := []string{
		brCreated("Target.targetCreated", "", brBrowser(brRootA)),
		brAttached("", brRootSession, brBrowser(brRootA)),
		`{"id":4,"result":{"targetInfo":` + brBrowser(brRootA) + `}}`,
	}
	for _, m := range held {
		if w.g.scrub([]byte(m)) == nil {
			t.Fatalf("the live root was not deliverable: %s", m)
		}
	}
	w.in(`{"method":"Target.targetDestroyed","params":{"targetId":"` + brRootA + `"},"sessionId":"S-RELAY-` + brRelayA + `"}`)
	for _, m := range held[:2] {
		if out := w.g.scrub([]byte(m)); out != nil {
			t.Fatalf("a record decided before the root ended was delivered: %s", out)
		}
	}
	if out := string(w.g.scrub([]byte(held[2]))); !strings.Contains(out, "No target with given id found") {
		t.Fatalf("an answer decided before the root ended was delivered: %s", out)
	}
	for _, m := range []string{brCreated("Target.targetCreated", "", brBrowser(brPeer)), brAttached("", "S-X", brBrowser(brPeer)), `{"method":"Target.targetDestroyed","params":{"targetId":"` + brPeer + `"}}`} {
		if out := w.g.scrub([]byte(m)); out != nil {
			t.Fatalf("another browser target was deliverable: %s", out)
		}
	}
	out := string(w.g.scrub([]byte(brListReply(9, "", brHosts))))
	for _, h := range brHosts {
		if strings.Contains(out, h) {
			t.Fatalf("a listing delivered browser target %s: %s", h, out)
		}
	}
}

func TestBrowserRootOrdinaryTargetsUnchanged(t *testing.T) {
	w := brStream(t, brRootA, brRelayA, brHosts)
	w.reset()
	w.in(brCreated("Target.targetCreated", "", brInfo("BR-PAGE-2", "page", "https://other.ordinary.test/", false)))
	w.in(`{"method":"Target.targetDestroyed","params":{"targetId":"BR-PAGE-2"}}`)
	w.in(`{"method":"Target.targetDestroyed","params":{"targetId":"BR-NEVER-SEEN"}}`)
	if len(w.client) != 3 {
		t.Fatalf("ordinary target events changed: %q", w.client)
	}
	w.forwarded(`{"id":1,"method":"Target.setAutoAttach","params":{"autoAttach":true,"waitForDebuggerOnStart":true,"flatten":true}}`)
	w.forwarded(`{"id":2,"method":"Target.setDiscoverTargets","params":{"discover":true,"filter":[{}]}}`)
	w.forwarded(brNamed(3, "Target.getTargetInfo", brPage, ""))
	w.forwarded(brNamed(4, "Target.getTargetInfo", brRootA, ""))
	w.forwarded(`{"id":5,"method":"Target.getTargetInfo"}`)
	w.reset()
	w.in(`{"id":5,"result":{"targetInfo":` + brBrowser(brRootA) + `}}`)
	if len(w.client) != 1 || !strings.Contains(w.client[0], brRootA) {
		t.Fatalf("the root's own info: %q", w.client)
	}
}
