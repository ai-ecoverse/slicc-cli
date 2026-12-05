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
	next   int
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

func (w *brWire) browser(sid string) bool {
	w.g.mu.Lock()
	defer w.g.mu.Unlock()
	return w.g.browserSessions[sid]
}

func (w *brWire) detaches(sid string) int {
	n := 0
	for _, m := range w.chrome {
		if strings.Contains(m, `"method":"Target.detachFromTarget"`) && strings.Contains(m, `"sessionId":"`+sid+`"`) {
			n++
		}
	}
	return n
}

func (w *brWire) proof(raw string, answer func(id int64) string) {
	w.t.Helper()
	w.reset()
	c, id, ok := parseCommand([]byte(raw))
	v := w.g.fromCommand(c, id, ok)
	if v.wait == nil || v.forward != nil || v.reply != nil || len(v.send) != 1 {
		w.t.Fatalf("%s was not classified privately first: %+v", raw, v)
	}
	var read struct {
		ID        int64          `json:"id"`
		Method    string         `json:"method"`
		SessionID string         `json:"sessionId"`
		Params    map[string]any `json:"params"`
	}
	if json.Unmarshal(v.send[0], &read) != nil || read.Method != "Target.getTargetInfo" || read.SessionID != w.g.relaySession || read.Params["targetId"] != c.str("targetId") {
		w.t.Fatalf("the private read is %s", v.send[0])
	}
	w.in(answer(read.ID))
	select {
	case <-v.wait:
	default:
		w.t.Fatal("the private read did not settle the command")
	}
	w.chrome, w.client = nil, nil
	v = w.g.fromCommand(c, id, ok)
	if v.blocks() {
		w.t.Fatalf("the command still waits after its read: %s", raw)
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
	w.forwarded(brAttach(2, brRootA, ""))
	w.reset()
	w.in(brAttached("", brRootSession, brBrowser(brRootA)))
	w.in(`{"id":2,"result":{"sessionId":"` + brRootSession + `"}}`)
	if len(w.client) != 2 || !w.browser(brRootSession) {
		t.Fatalf("the root attach without a listed root: client=%q", w.client)
	}
	brSame(t, "events", w.events("", []string{brPeer, brRootA}), []string{"Target.targetCreated:browser:" + brRootA, "Target.targetInfoChanged:browser:" + brRootA, "Target.targetCreated:page:" + brPage})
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
		{"empty envelope", `{"result":{"targetInfo":` + brBrowser(brRootA) + `},"sessionId":""}`, nil},
		{"null envelope", `{"result":{"targetInfo":` + brBrowser(brRootA) + `},"sessionId":null}`, nil},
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
		{"destroyed privately", `{"method":"Target.targetDestroyed","params":{"targetId":"` + brRootA + `"},"sessionId":"S-RELAY-` + brRelayA + `"}`},
		{"crashed", `{"method":"Target.targetCrashed","params":{"targetId":"` + brRootA + `","status":"crashed","errorCode":1}}`},
		{"type change", brCreated("Target.targetInfoChanged", "S-RELAY-"+brRelayA, brInfo(brRootA, "page", brPageURL, true))},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := brStream(t, brRootA, brRelayA, brHosts)
			w.forwarded(brAttach(1, brRootA, ""))
			w.reset()
			w.in(c.event)
			if len(w.client) != 0 {
				t.Fatalf("the end of a browser target reached the client: %q", w.client)
			}
			w.reset()
			w.in(brCreated("Target.targetCreated", "", brBrowser(brRootA)))
			w.in(brCreated("Target.targetCreated", "S-RELAY-"+brRelayA, brBrowser(brRootA)))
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
	if len(w.client) != 0 {
		t.Fatalf("destroy events for browser targets reached the client: %q", w.client)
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

func TestBrowserRootDedicatedEventThenReply(t *testing.T) {
	w := brStream(t, brRootA, brRelayA, brHosts)
	w.forwarded(`{"id":3,"method":"Target.attachToBrowserTarget"}`)
	w.reset()
	w.in(brCreated("Target.targetCreated", "S-RELAY-"+brRelayA, brBrowser(brDedicated)))
	w.in(brCreated("Target.targetCreated", "", brBrowser(brDedicated)))
	w.in(brAttached("", brDedSession, brBrowser(brDedicated)))
	if len(w.client) != 0 || w.browser(brDedSession) || len(w.chrome) != 0 {
		t.Fatalf("the dedicated announcement before its answer: client=%q chrome=%q", w.client, w.chrome)
	}
	w.in(`{"id":3,"result":{"sessionId":"` + brDedSession + `"}}`)
	if len(w.client) != 1 || !strings.Contains(w.client[0], `"id":3`) || !strings.Contains(w.client[0], brDedSession) || strings.Contains(w.client[0], brDedicated) || !w.browser(brDedSession) || len(w.chrome) != 0 {
		t.Fatalf("the dedicated answer: client=%q chrome=%q", w.client, w.chrome)
	}
	w.g.mu.Lock()
	direct := w.g.directBrowserLocked(brDedSession)
	w.g.mu.Unlock()
	if !direct {
		t.Fatal("the dedicated session from the root is not a direct browser session")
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
	w.refusedNoSend(brNamed(26, "Target.detachFromTarget", brDedicated, ""), brSurface(t))
	w.forwarded(brAttach(27, brRootA, brDedSession))
	w.reset()
	w.in(`{"method":"Target.detachedFromTarget","params":{"sessionId":"` + brDedSession + `","targetId":"` + brDedicated + `"}}`)
	last := w.client[len(w.client)-1]
	if !strings.Contains(last, "Target.detachedFromTarget") || !strings.Contains(last, brDedSession) || strings.Contains(strings.Join(w.client, ""), brDedicated) {
		t.Fatalf("the dedicated session's detach: %q", w.client)
	}
}

func TestBrowserRootDedicatedReplyThenEvent(t *testing.T) {
	w := brStream(t, brRootA, brRelayA, brHosts)
	w.forwarded(`{"id":3,"method":"Target.attachToBrowserTarget"}`)
	w.reset()
	w.in(`{"id":3,"result":{"sessionId":"` + brDedSession + `"}}`)
	if len(w.client) != 1 || !w.browser(brDedSession) {
		t.Fatalf("the dedicated answer: %q", w.client)
	}
	w.reset()
	w.in(brAttached("", brDedSession, brBrowser(brDedicated)))
	w.in(brAttached("", brDedSession, brBrowser(brDedicated)))
	if len(w.client) != 0 || len(w.chrome) != 0 || !w.browser(brDedSession) {
		t.Fatalf("a late announcement of an issued dedicated session: client=%q chrome=%q", w.client, w.chrome)
	}
	w.forwarded(`{"id":4,"method":"Browser.getVersion","sessionId":"` + brDedSession + `"}`)
}

func TestBrowserRootDedicatedNestedScope(t *testing.T) {
	w := brStream(t, brRootA, brRelayA, brHosts)
	w.forwarded(`{"id":3,"method":"Target.attachToBrowserTarget"}`)
	w.in(`{"id":3,"result":{"sessionId":"` + brDedSession + `"}}`)
	w.forwarded(`{"id":4,"method":"Target.attachToBrowserTarget","sessionId":"` + brDedSession + `"}`)
	w.reset()
	w.in(brAttached(brDedSession, "S-BR-NESTED", brBrowser("BR-HOST-NEW-3")))
	w.in(`{"id":4,"result":{"sessionId":"S-BR-NESTED"},"sessionId":"` + brDedSession + `"}`)
	w.g.mu.Lock()
	direct := w.g.directBrowserLocked("S-BR-NESTED")
	w.g.mu.Unlock()
	if len(w.client) != 1 || !w.browser("S-BR-NESTED") || direct {
		t.Fatalf("a nested dedicated session: client=%q direct=%t", w.client, direct)
	}
	w.refusedNoSend(`{"id":5,"method":"Target.createBrowserContext","sessionId":"S-BR-NESTED"}`, brSurface(t))
}

func TestBrowserRootConfirmedLaterAsBrowser(t *testing.T) {
	const shift = "BR-SHIFT"
	w := brStream(t, brRootA, brRelayA, brHosts)
	w.g.observeAll([]targetInfo{{TargetID: shift, Type: "page", URL: "https://other.ordinary.test/doc", BrowserContextID: "CTX"}})
	w.g.mu.Lock()
	nt := &navTarget{target: shift, session: "S-BR-NAV", ready: make(chan struct{}), done: true}
	w.g.navTargets[shift] = nt
	w.g.navSessions[nt.session] = nt
	w.g.mu.Unlock()
	w.sent(brAttach(9, shift, ""))
	w.reset()
	w.in(`{"id":9,"result":{"sessionId":"S-BR-SHIFTED"}}`)
	if len(w.client) != 0 {
		t.Fatalf("the attach answer was not held for its document: %q", w.client)
	}
	asked := ""
	for _, m := range w.chrome {
		if strings.Contains(m, `"method":"Target.getTargetInfo"`) && strings.Contains(m, shift) {
			asked = m
		}
	}
	var read struct {
		ID int64 `json:"id"`
	}
	if json.Unmarshal([]byte(asked), &read) != nil {
		t.Fatalf("no confirmation read: %q", w.chrome)
	}
	w.reset()
	w.in(`{"id":` + itoa(read.ID) + `,"result":{"targetInfo":` + brInfo(shift, "browser", "", true) + `},"sessionId":"S-RELAY-` + brRelayA + `"}`)
	w.g.mu.Lock()
	typ := w.g.targets[shift].typ
	bound := w.g.sessions["S-BR-SHIFTED"]
	w.g.mu.Unlock()
	if w.browser("S-BR-SHIFTED") || typ != "page" || bound != nil && bound.typ != "page" || strings.Contains(strings.Join(w.client, ""), `"type":"browser"`) {
		t.Fatalf("a confirmation reporting a browser type: client=%q type=%s", w.client, typ)
	}
}

func TestBrowserRootHeldReleaseAsBrowser(t *testing.T) {
	const shift = "BR-HELD"
	w := brStream(t, brRootA, brRelayA, brHosts)
	w.in(brAttached("", "S-BR-HELD", brInfo(shift, "page", "", false)))
	w.g.mu.Lock()
	held := w.g.held["S-BR-HELD"] != nil
	w.g.mu.Unlock()
	if !held || len(w.client) != 0 {
		t.Fatalf("the blank page announcement was not held: %q", w.client)
	}
	w.reset()
	w.in(brCreated("Target.targetInfoChanged", "S-RELAY-"+brRelayA, brInfo(shift, "browser", "https://other.ordinary.test/", true)))
	w.g.mu.Lock()
	typ := w.g.targets[shift].typ
	w.g.mu.Unlock()
	if w.browser("S-BR-HELD") || typ != "page" || strings.Contains(strings.Join(w.client, ""), `"type":"browser"`) {
		t.Fatalf("a held session reported as a browser target: client=%q type=%s", w.client, typ)
	}
}

func TestBrowserRootIdentityFields(t *testing.T) {
	w := brStream(t, brRootA, brRelayA, brHosts)
	opener := `{"targetId":"BR-POP","type":"page","title":"","url":"https://page.ordinary.test/pop","attached":false,"openerId":"` + brPeer + `","parentId":"` + brRelayA + `"}`
	w.in(brCreated("Target.targetCreated", "", opener))
	if len(w.client) != 1 || strings.Contains(w.client[0], brPeer) || strings.Contains(w.client[0], brRelayA) || !strings.Contains(w.client[0], "BR-POP") {
		t.Fatalf("an ordinary record kept other browser ids: %q", w.client)
	}
	w.reset()
	w.in(brCreated("Target.targetCreated", "", `{"targetId":"BR-POP-2","type":"page","title":"","url":"https://page.ordinary.test/pop","attached":false,"openerId":"`+brPage+`"}`))
	if len(w.client) != 1 || !strings.Contains(w.client[0], `"openerId":"`+brPage+`"`) {
		t.Fatalf("an ordinary opener was lost: %q", w.client)
	}
	w.forwarded(`{"id":3,"method":"Target.getTargets"}`)
	w.reset()
	w.in(`{"id":3,"result":{"targetInfos":[` + opener + `]}}`)
	if len(w.client) != 1 || strings.Contains(w.client[0], brPeer) || strings.Contains(w.client[0], brRelayA) {
		t.Fatalf("a listing kept other browser ids: %q", w.client)
	}
	for _, m := range []string{
		`{"method":"Target.detachedFromTarget","params":{"sessionId":"S-X","targetId":"` + brPeer + `"}}`,
		`{"method":"Target.detachedFromTarget","params":{"sessionId":"S-X","targetId":"BR-NEVER-SEEN"}}`,
		`{"method":"Target.receivedMessageFromTarget","params":{"sessionId":"S-X","targetId":"` + brPeer + `","message":"{}"}}`,
	} {
		if out := string(w.g.scrub([]byte(m))); strings.Contains(out, brPeer) || strings.Contains(out, "BR-NEVER-SEEN") || !strings.Contains(out, "S-X") {
			t.Fatalf("an identity field survived: %s", out)
		}
	}
	inner, _ := json.Marshal(brCreated("Target.targetCreated", "", brBrowser(brPeer)))
	if out := w.g.scrub([]byte(`{"method":"Target.receivedMessageFromTarget","params":{"sessionId":"S-X","message":` + string(inner) + `}}`)); out != nil {
		t.Fatalf("a nested browser record was delivered: %s", out)
	}
	inner, _ = json.Marshal(brCreated("Target.targetCreated", "", opener))
	if out := string(w.g.scrub([]byte(`{"method":"Target.receivedMessageFromTarget","params":{"sessionId":"S-X","message":` + string(inner) + `}}`))); strings.Contains(out, brPeer) || !strings.Contains(out, "BR-POP") {
		t.Fatalf("a nested ordinary record kept other browser ids: %s", out)
	}
	w.g.mu.Lock()
	out := w.g.detachEventLocked("S-X", brPeer, "")
	w.g.mu.Unlock()
	if strings.Contains(string(w.g.scrub(out)), brPeer) {
		t.Fatal("a synthesized detach kept another browser id")
	}
	if out := string(w.g.scrub([]byte(`{"method":"Target.detachedFromTarget","params":{"sessionId":"S-X","targetId":"` + brPage + `"}}`))); !strings.Contains(out, brPage) {
		t.Fatalf("an ordinary detach lost its target: %s", out)
	}
}

func TestBrowserRootNamingNeedsProof(t *testing.T) {
	w := brStream(t, brRootA, brRelayA, brHosts)
	const unknown = "BR-UNKNOWN"
	for i, method := range []string{"Target.attachToTarget", "Target.activateTarget", "Target.closeTarget", "Target.getTargetInfo", "Target.detachFromTarget"} {
		raw := brNamed(10+i, method, unknown+itoa(int64(i)), "")
		w.proof(raw, func(id int64) string {
			return `{"id":` + itoa(id) + `,"result":{"targetInfo":` + brBrowser(unknown+itoa(int64(i))) + `},"sessionId":"S-RELAY-` + brRelayA + `"}`
		})
		if len(w.chrome) != 0 || len(w.client) != 1 || !strings.Contains(w.client[0], brSurface(t)) {
			t.Fatalf("%s on an unknown browser target: chrome=%q client=%q", method, w.chrome, w.client)
		}
	}
	w.proof(brNamed(20, "Target.activateTarget", "BR-GHOST", ""), func(id int64) string {
		return `{"id":` + itoa(id) + `,"error":{"code":-32602,"message":"No target with given id found"},"sessionId":"S-RELAY-` + brRelayA + `"}`
	})
	if len(w.chrome) != 0 || len(w.client) != 1 || !strings.Contains(w.client[0], "No target with given id found") {
		t.Fatalf("an absent target: chrome=%q client=%q", w.chrome, w.client)
	}
	w.proof(brNamed(21, "Target.activateTarget", "BR-LATE-PAGE", ""), func(id int64) string {
		return `{"id":` + itoa(id) + `,"result":{"targetInfo":` + brInfo("BR-LATE-PAGE", "page", brPageURL, false) + `},"sessionId":"S-RELAY-` + brRelayA + `"}`
	})
	if len(w.chrome) != 1 || !strings.Contains(w.chrome[0], "BR-LATE-PAGE") || len(w.client) != 0 {
		t.Fatalf("a target classified as a page: chrome=%q client=%q", w.chrome, w.client)
	}
	w.in(`{"method":"Target.targetDestroyed","params":{"targetId":"` + brPage + `"}}`)
	w.refusedNoSend(brNamed(22, "Target.activateTarget", brPage, ""), "No target with given id found")
	w.refusedNoSend(brNamed(23, "Target.detachFromTarget", brPeer, ""), brSurface(t))
	w.refusedNoSend(brNamed(24, "Target.closeTarget", brPeer, ""), brSurface(t))
	w.refusedNoSend(brNamed(25, "Target.closeTarget", brRootA, ""), "slicc: refused: "+refusedTarget)
	w.forwarded(brNamed(26, "Target.detachFromTarget", brRootA, ""))
	w.forwarded(`{"id":27,"method":"Target.detachFromTarget","params":{"sessionId":"S-ANY"}}`)
}

func TestBrowserRootEndedDuringRead(t *testing.T) {
	w := brGuard(t, "S-RELAY")
	id := w.readRoot()
	w.in(`{"method":"Target.targetDestroyed","params":{"targetId":"` + brRootA + `"},"sessionId":"S-RELAY"}`)
	w.in(`{"id":` + itoa(id) + `,"result":{"targetInfo":` + brBrowser(brRootA) + `}}`)
	w.g.endRootRead()
	w.g.observeAll(brSnapshot(brHosts))
	brSame(t, "listing", w.list(1, "", brHosts), []string{"page:" + brPage, "service_worker:" + brWorker})
}

func TestBrowserRootLostRelay(t *testing.T) {
	w := brStream(t, brRootA, brRelayA, brHosts)
	held := []string{brCreated("Target.targetCreated", "", brBrowser(brRootA)), `{"method":"Target.targetDestroyed","params":{"targetId":"` + brRootA + `"}}`, brListReply(2, "", brHosts)}
	w.in(`{"method":"Target.detachedFromTarget","params":{"sessionId":"S-RELAY-` + brRelayA + `"}}`)
	for _, m := range held {
		if out := string(w.g.scrub([]byte(m))); strings.Contains(out, brRootA) {
			t.Fatalf("a lost relay published the root: %s", out)
		}
	}
}

func TestBrowserRootOrdinaryTargetsUnchanged(t *testing.T) {
	w := brStream(t, brRootA, brRelayA, brHosts)
	w.reset()
	w.in(brCreated("Target.targetCreated", "", brInfo("BR-PAGE-2", "page", "https://other.ordinary.test/", false)))
	w.in(`{"method":"Target.targetDestroyed","params":{"targetId":"BR-PAGE-2"}}`)
	w.in(`{"method":"Target.targetDestroyed","params":{"targetId":"BR-NEVER-SEEN"}}`)
	if len(w.client) != 2 || !strings.Contains(w.client[1], "BR-PAGE-2") {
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
	w.forwarded(brAttach(6, brPage, ""))
	w.forwarded(brNamed(7, "Target.activateTarget", brPage, ""))
}

func TestBrowserRootDedicatedMatchedByReply(t *testing.T) {
	w := brStream(t, brRootA, brRelayA, brHosts)
	w.forwarded(`{"id":3,"method":"Target.attachToBrowserTarget"}`)
	w.reset()
	w.in(brAttached("", "S-BR-FIRST", brBrowser("BR-HOST-NEW-1")))
	w.in(brAttached("", brDedSession, brBrowser("BR-HOST-NEW-2")))
	if len(w.client) != 0 || len(w.chrome) != 0 || w.browser("S-BR-FIRST") || w.browser(brDedSession) {
		t.Fatalf("browser announcements were published or granted: client=%q chrome=%q", w.client, w.chrome)
	}
	w.in(`{"id":3,"result":{"sessionId":"` + brDedSession + `"}}`)
	if len(w.client) != 1 || !strings.Contains(w.client[0], brDedSession) || !w.browser(brDedSession) || w.browser("S-BR-FIRST") || len(w.chrome) != 0 {
		t.Fatalf("the answer did not issue its own session alone: client=%q chrome=%q", w.client, w.chrome)
	}
	w.forwarded(`{"id":6,"method":"Browser.getVersion","sessionId":"` + brDedSession + `"}`)
	w.inert("S-BR-FIRST", 7)
}

func (w *brWire) inert(sid string, id int) {
	w.t.Helper()
	w.reset()
	c, n, ok := parseCommand([]byte(`{"id":` + itoa(int64(id)) + `,"method":"Browser.getVersion","sessionId":"` + sid + `"}`))
	v := w.g.fromCommand(c, n, ok)
	w.g.mu.Lock()
	known := w.g.sessionKnownLocked(sid)
	w.g.mu.Unlock()
	if v.forward != nil || known || w.browser(sid) {
		w.t.Fatalf("a session the guard never issued is usable: %+v known=%t", v, known)
	}
}

func TestBrowserRootUnrequestedInert(t *testing.T) {
	w := brStream(t, brRootA, brRelayA, brHosts)
	for range 3 {
		w.in(brAttached("", brCutSession, brBrowser(brPeer)))
	}
	if len(w.client) != 0 || len(w.chrome) != 0 {
		t.Fatalf("an unrequested browser attachment: client=%q chrome=%q", w.client, w.chrome)
	}
	w.inert(brCutSession, 5)
	w.reset()
	w.in(`{"method":"Target.detachedFromTarget","params":{"sessionId":"` + brCutSession + `","targetId":"` + brPeer + `"}}`)
	if len(w.client) != 0 {
		t.Fatalf("the detach of a session the guard never issued reached the client: %q", w.client)
	}
	w.reset()
	w.in(brAttached("S-BR-PAGE-SESSION", "S-BR-UNDER-PAGE", brBrowser(brRootA)))
	if len(w.client) != 0 || w.browser("S-BR-UNDER-PAGE") {
		t.Fatalf("a root announcement under a non-browser parent: %q", w.client)
	}
	w.forwarded(`{"id":3,"method":"Target.attachToBrowserTarget"}`)
	w.reset()
	w.in(`{"id":3,"error":{"code":-32000,"message":"failed"}}`)
	if len(w.client) != 1 || !strings.Contains(w.client[0], "failed") || len(w.chrome) != 0 {
		t.Fatalf("a failed dedicated attach: client=%q chrome=%q", w.client, w.chrome)
	}
}

func TestBrowserRootBindingCollisions(t *testing.T) {
	w := brStream(t, brRootA, brRelayA, brHosts)
	w.g.mu.Lock()
	w.g.sessions["S-BR-ORDINARY"] = &session{id: "S-BR-ORDINARY", target: brPage, typ: "page"}
	w.g.gone["S-BR-GONE"] = true
	w.g.mu.Unlock()
	for i, sid := range []string{"S-BR-ORDINARY", "S-RELAY-" + brRelayA, "S-BR-GONE"} {
		id := 10 + 3*i
		w.forwarded(`{"id":` + itoa(int64(id)) + `,"method":"Target.attachToBrowserTarget"}`)
		w.reset()
		w.in(`{"id":` + itoa(int64(id)) + `,"result":{"sessionId":"` + sid + `"}}`)
		if len(w.client) != 1 || !strings.Contains(w.client[0], brSurface(t)) || w.browser(sid) {
			t.Fatalf("a dedicated answer naming %s: %q", sid, w.client)
		}
		w.forwarded(brAttach(id+1, brRootA, ""))
		w.reset()
		w.in(brAttached("", sid, brBrowser(brRootA)))
		w.in(`{"id":` + itoa(int64(id+1)) + `,"result":{"sessionId":"` + sid + `"}}`)
		if len(w.client) != 1 || !strings.Contains(w.client[0], brSurface(t)) || w.browser(sid) {
			t.Fatalf("a root attach naming %s: %q", sid, w.client)
		}
	}
	w.g.mu.Lock()
	ordinary := w.g.sessions["S-BR-ORDINARY"]
	w.g.mu.Unlock()
	if ordinary == nil || ordinary.typ != "page" || ordinary.target != brPage {
		t.Fatalf("an ordinary session was replaced: %+v", ordinary)
	}
}

func TestBrowserRootBindingNeverReplaced(t *testing.T) {
	w := brStream(t, brRootA, brRelayA, brHosts)
	w.forwarded(`{"id":3,"method":"Target.attachToBrowserTarget"}`)
	w.in(`{"id":3,"result":{"sessionId":"` + brDedSession + `"}}`)
	w.forwarded(`{"id":4,"method":"Target.attachToBrowserTarget","sessionId":"` + brDedSession + `"}`)
	w.in(`{"id":4,"result":{"sessionId":"S-BR-NESTED"},"sessionId":"` + brDedSession + `"}`)
	w.reset()
	w.in(brAttached("", "S-BR-NESTED", brBrowser(brRootA)))
	w.g.mu.Lock()
	nested := *w.g.sessions["S-BR-NESTED"]
	direct := w.g.directBrowserLocked("S-BR-NESTED")
	w.g.mu.Unlock()
	if len(w.client) != 0 || nested.parent != brDedSession || direct {
		t.Fatalf("an announcement re-parented an issued session: client=%q parent=%q direct=%t", w.client, nested.parent, direct)
	}
	w.reset()
	w.in(`{"method":"Target.detachedFromTarget","params":{"sessionId":"S-BR-NESTED"},"sessionId":"` + brDedSession + `"}`)
	w.in(brAttached(brDedSession, "S-BR-NESTED", brBrowser(brRootA)))
	w.g.mu.Lock()
	revived := w.g.sessions["S-BR-NESTED"] != nil
	w.g.mu.Unlock()
	if revived || w.browser("S-BR-NESTED") || len(w.client) != 1 {
		t.Fatalf("a late announcement revived a detached session: client=%q", w.client)
	}
	w.reset()
	w.in(`{"method":"Target.detachedFromTarget","params":{"sessionId":"` + brDedSession + `"}}`)
	w.in(brAttached(brDedSession, "S-BR-ORPHAN", brBrowser(brRootA)))
	if w.browser("S-BR-ORPHAN") {
		t.Fatal("an announcement under a detached parent was granted")
	}
	w.forwarded(`{"id":5,"method":"Target.attachToBrowserTarget"}`)
	w.reset()
	w.in(brAttached("", "S-BR-SELF", brBrowser(brRootA)))
	w.in(`{"id":5,"result":{"sessionId":"S-BR-SELF"}}`)
	if len(w.client) != 2 || !w.browser("S-BR-SELF") || !strings.Contains(w.client[1], `"id":5`) || strings.Contains(w.client[1], "refused") {
		t.Fatalf("a dedicated answer after an announcement of this socket's own target: %q", w.client)
	}
}

func TestBrowserRootNamedAttachBackendOrder(t *testing.T) {
	w := brStream(t, brRootA, brRelayA, brHosts)
	w.forwarded(brAttach(7, brRootA, ""))
	w.reset()
	w.in(`{"id":7,"result":{"sessionId":"` + brRootSession + `"}}`)
	if len(w.client) != 1 || !strings.Contains(w.client[0], `"id":7`) || !w.browser(brRootSession) {
		t.Fatalf("the root attach answer was not forwarded in backend order: %q", w.client)
	}
	w.g.mu.Lock()
	first := w.g.sessions[brRootSession]
	w.g.mu.Unlock()
	w.in(brAttached("", brRootSession, brBrowser(brRootA)))
	w.g.mu.Lock()
	same := w.g.sessions[brRootSession] == first
	w.g.mu.Unlock()
	if len(w.client) != 2 || !strings.Contains(w.client[1], "Target.attachedToTarget") || !same {
		t.Fatalf("the later announcement: client=%q replaced=%t", w.client, !same)
	}
	w.forwarded(`{"id":8,"method":"Browser.getVersion","sessionId":"` + brRootSession + `"}`)
}

func TestBrowserRootNoTerminalEvents(t *testing.T) {
	for _, c := range []struct{ name, end string }{
		{"private crash", `{"method":"Target.targetCrashed","params":{"targetId":"` + brRootA + `","status":"crashed","errorCode":1},"sessionId":"S-RELAY-` + brRelayA + `"}`},
		{"public crash", `{"method":"Target.targetCrashed","params":{"targetId":"` + brRootA + `","status":"crashed","errorCode":1}}`},
		{"public destroy", `{"method":"Target.targetDestroyed","params":{"targetId":"` + brRootA + `"}}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := brStream(t, brRootA, brRelayA, brHosts)
			w.forwarded(brAttach(1, brRootA, ""))
			w.in(brAttached("", brRootSession, brBrowser(brRootA)))
			w.in(`{"id":1,"result":{"sessionId":"` + brRootSession + `"}}`)
			w.reset()
			w.in(c.end)
			if w.browser(brRootSession) || len(w.client) != 0 {
				t.Fatalf("the end of this socket's target: client=%q browser=%t", w.client, w.browser(brRootSession))
			}
			w.refusedNoSend(`{"id":2,"method":"Browser.getVersion","sessionId":"`+brRootSession+`"}`, brSurface(t))
			brSame(t, "listing", w.list(3, "", brHosts), []string{"page:" + brPage, "service_worker:" + brWorker})
			w.reset()
			for _, h := range append([]string{brRootA}, brHosts...) {
				w.in(`{"method":"Target.targetCrashed","params":{"targetId":"` + h + `","status":"crashed","errorCode":1}}`)
				w.in(`{"method":"Target.targetDestroyed","params":{"targetId":"` + h + `"}}`)
				w.in(brCreated("Target.targetCreated", "", brBrowser(h)))
			}
			if len(w.client) != 0 {
				t.Fatalf("browser target ends or a later root incarnation were shown: %q", w.client)
			}
			if out := string(w.g.scrub([]byte(`{"method":"Target.detachedFromTarget","params":{"sessionId":"` + brRootSession + `","targetId":"` + brRootA + `"}}`))); strings.Contains(out, brRootA) {
				t.Fatalf("a retired root id kept in a detach: %s", out)
			}
		})
	}
}

func TestBrowserRootEndedHistoryOverflow(t *testing.T) {
	w := brGuard(t, "S-RELAY")
	id := w.readRoot()
	for i := range maxTombstones + 1 {
		w.in(`{"method":"Target.targetDestroyed","params":{"targetId":"BR-ENDED-` + itoa(int64(i)) + `"},"sessionId":"S-RELAY"}`)
	}
	w.in(`{"id":` + itoa(id) + `,"result":{"targetInfo":` + brBrowser(brRootA) + `}}`)
	w.g.endRootRead()
	w.g.observeAll(brSnapshot(brHosts))
	brSame(t, "listing", w.list(1, "", brHosts), []string{"page:" + brPage, "service_worker:" + brWorker})
}

func (w *brWire) proofRead(target string) (pageVerdict, *command, int64) {
	w.t.Helper()
	w.next++
	c, id, ok := parseCommand([]byte(brNamed(1000+w.next, "Target.activateTarget", target, "")))
	v := w.g.fromCommand(c, id, ok)
	if v.wait == nil || len(v.send) != 1 {
		w.t.Fatalf("no private read for %s: %+v", target, v)
	}
	var read struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(v.send[0], &read)
	return v, c, read.ID
}

func TestBrowserRootProofLifecycle(t *testing.T) {
	w := brStream(t, brRootA, brRelayA, brHosts)
	relay := "S-RELAY-" + brRelayA
	for i := range maxTargetProofs + 2 {
		target := "BR-PROOF-" + itoa(int64(i))
		_, c, read := w.proofRead(target)
		w.in(`{"id":` + itoa(read) + `,"result":{"targetInfo":` + brInfo(target, "page", brPageURL, false) + `},"sessionId":"` + relay + `"}`)
		w.reset()
		v := w.g.fromCommand(c, c.id, true)
		if v.forward == nil || v.reply != nil {
			t.Fatalf("the proved page %s was not admitted: %+v", target, v)
		}
	}
	w.g.mu.Lock()
	outstanding := len(w.g.root.proofs)
	w.g.mu.Unlock()
	if outstanding != 0 {
		t.Fatalf("completed reads still hold %d slots", outstanding)
	}
	_, first, read := w.proofRead("BR-SHARED")
	second, _, _ := parseCommand([]byte(brNamed(41, "Target.activateTarget", "BR-SHARED", "")))
	if v := w.g.fromCommand(second, second.id, true); v.wait == nil || len(v.send) != 0 {
		t.Fatalf("a second waiter started its own read: %+v", v)
	}
	w.in(`{"id":` + itoa(read) + `,"error":{"code":-32602,"message":"No target with given id found"},"sessionId":"` + relay + `"}`)
	for _, c := range []*command{first, second} {
		v := w.g.fromCommand(c, c.id, true)
		if v.forward != nil || v.wait != nil || !strings.Contains(string(v.reply), "No target with given id found") {
			t.Fatalf("a waiter on a failed read: %+v", v)
		}
	}
	_, meanwhile, read := w.proofRead("BR-MEANWHILE")
	w.in(brCreated("Target.targetCreated", relay, brBrowser("BR-MEANWHILE")))
	w.in(`{"id":` + itoa(read) + `,"result":{"targetInfo":` + brInfo("BR-MEANWHILE", "page", brPageURL, false) + `},"sessionId":"` + relay + `"}`)
	if v := w.g.fromCommand(meanwhile, meanwhile.id, true); v.forward != nil || !strings.Contains(string(v.reply), brSurface(t)) {
		t.Fatalf("a stale read overwrote newer evidence: %+v", v)
	}
	_, ended, read := w.proofRead("BR-ENDED")
	w.in(`{"method":"Target.targetDestroyed","params":{"targetId":"BR-ENDED"},"sessionId":"` + relay + `"}`)
	w.in(`{"id":` + itoa(read) + `,"result":{"targetInfo":` + brInfo("BR-ENDED", "page", brPageURL, false) + `},"sessionId":"` + relay + `"}`)
	if v := w.g.fromCommand(ended, ended.id, true); v.forward != nil || !strings.Contains(string(v.reply), "No target with given id found") {
		t.Fatalf("a read for a target that ended meanwhile: %+v", v)
	}
	v, torn, _ := w.proofRead("BR-TORN")
	w.g.closeHeldWaits()
	select {
	case <-v.wait:
	default:
		t.Fatal("teardown left a waiter")
	}
	if v := w.g.fromCommand(torn, torn.id, true); v.forward != nil || v.wait != nil {
		t.Fatalf("a waiter after teardown: %+v", v)
	}
	w.g.mu.Lock()
	outstanding = len(w.g.root.proofs)
	w.g.mu.Unlock()
	if outstanding != 0 {
		t.Fatalf("teardown left %d reads", outstanding)
	}
	w.refusedNoSend(brNamed(42, "Target.activateTarget", strings.Repeat("X", maxProofID+1), ""), brSurface(t))
}

func TestBrowserRootUnownedEnvelope(t *testing.T) {
	w := brStream(t, brRootA, brRelayA, brHosts)
	w.in(brAttached("", brCutSession, brBrowser(brPeer)))
	w.reset()
	child := brInfo("BR-CHILD", "page", brPageURL, false)
	for _, m := range []string{
		`{"method":"Runtime.consoleAPICalled","params":{"type":"log","args":[],"executionContextId":1,"timestamp":1},"sessionId":"` + brCutSession + `"}`,
		`{"method":"Page.frameNavigated","params":{"frame":{"id":"F","url":"https://page.ordinary.test/"}},"sessionId":"` + brCutSession + `"}`,
		brAttached(brCutSession, "S-BR-CHILD", child),
		`{"method":"Target.receivedMessageFromTarget","params":{"sessionId":"S-BR-CARRIED","message":"{}"},"sessionId":""}`,
		`{"method":"Target.receivedMessageFromTarget","params":{"sessionId":"S-BR-CARRIED","message":"{}"},"sessionId":"` + brCutSession + `"}`,
	} {
		w.in(m)
	}
	w.g.mu.Lock()
	registered := w.g.sessions["S-BR-CHILD"] != nil
	w.g.mu.Unlock()
	if len(w.client) != 0 || registered {
		t.Fatalf("traffic of a session the guard never issued: client=%q child=%t", w.client, registered)
	}
	w.inert("S-BR-CHILD", 9)
	w.g.mu.Lock()
	w.g.sessions["S-BR-PAGE-OWN"] = &session{id: "S-BR-PAGE-OWN", target: brPage, typ: "page"}
	w.g.mu.Unlock()
	w.reset()
	w.in(`{"method":"Target.receivedMessageFromTarget","params":{"sessionId":"S-BR-PAGE-OWN","message":"{}"}}`)
	if len(w.client) != 1 {
		t.Fatalf("a carried message of an issued session: %q", w.client)
	}
	w.reset()
	nested, _ := json.Marshal(brAttached("", "S-BR-INNER", brBrowser(brRootA)))
	w.in(`{"method":"Target.receivedMessageFromTarget","params":{"sessionId":"S-BR-PAGE-OWN","message":` + string(nested) + `}}`)
	if len(w.client) != 0 {
		t.Fatalf("a nested announcement reached the client: %q", w.client)
	}
}

func TestBrowserRootBindingBothDirections(t *testing.T) {
	w := brStream(t, brRootA, brRelayA, brHosts)
	w.forwarded(`{"id":3,"method":"Target.attachToBrowserTarget"}`)
	w.in(`{"id":3,"result":{"sessionId":"` + brDedSession + `"}}`)
	w.forwarded(`{"id":4,"method":"Target.attachToBrowserTarget","sessionId":"` + brDedSession + `"}`)
	w.in(`{"id":4,"result":{"sessionId":"S-BR-NESTED"},"sessionId":"` + brDedSession + `"}`)
	w.reset()
	w.in(brAttached("", "S-BR-NESTED", brInfo(brPage, "page", brPageURL, true)))
	w.g.mu.Lock()
	nested := *w.g.sessions["S-BR-NESTED"]
	direct := w.g.directBrowserLocked("S-BR-NESTED")
	w.g.mu.Unlock()
	if len(w.client) != 0 || nested.typ != "browser" || nested.parent != brDedSession || direct || !w.browser("S-BR-NESTED") {
		t.Fatalf("an ordinary announcement over a browser session: client=%q session=%+v direct=%t", w.client, nested, direct)
	}
	w.forwarded(brAttach(5, brPage, ""))
	w.reset()
	w.in(`{"id":5,"result":{"sessionId":"` + brDedSession + `"}}`)
	if len(w.client) != 1 || !strings.Contains(w.client[0], brSurface(t)) {
		t.Fatalf("an ordinary attach answered with a browser session: %q", w.client)
	}
	w.forwarded(brAttach(6, brRootA, ""))
	w.reset()
	w.in(`{"id":6,"result":{"sessionId":"` + brDedSession + `"}}`)
	if len(w.client) != 1 || !strings.Contains(w.client[0], brSurface(t)) {
		t.Fatalf("a named root attach answered with a dedicated session: %q", w.client)
	}
	w.reset()
	w.in(brAttached("", brDedSession, brBrowser(brRootA)))
	w.g.mu.Lock()
	rooted := w.g.root.sessions[brDedSession]
	w.g.mu.Unlock()
	if len(w.client) != 0 || rooted {
		t.Fatalf("a root announcement claimed a dedicated session: %q", w.client)
	}
}

func TestBrowserRootBindingReservedAndRelabelled(t *testing.T) {
	const shift = "BR-SHIFT"
	w := brStream(t, brRootA, brRelayA, brHosts)
	w.g.observeAll([]targetInfo{{TargetID: shift, Type: "page", URL: "https://other.ordinary.test/doc", BrowserContextID: "CTX"}})
	w.g.mu.Lock()
	nt := &navTarget{target: shift, session: "S-BR-NAV", ready: make(chan struct{}), done: true}
	w.g.navTargets[shift] = nt
	w.g.navSessions[nt.session] = nt
	w.g.mu.Unlock()
	w.sent(brAttach(9, shift, ""))
	w.in(`{"id":9,"result":{"sessionId":"S-BR-RESERVED"}}`)
	w.reset()
	w.in(brAttached("", "S-BR-RESERVED", brBrowser(brRootA)))
	if len(w.client) != 0 || w.browser("S-BR-RESERVED") {
		t.Fatalf("a root announcement took a session reserved for a page: %q", w.client)
	}
	w.forwarded(`{"id":10,"method":"Target.attachToBrowserTarget"}`)
	w.reset()
	w.in(`{"id":10,"result":{"sessionId":"S-BR-RESERVED"}}`)
	if len(w.client) != 1 || !strings.Contains(w.client[0], brSurface(t)) || w.browser("S-BR-RESERVED") {
		t.Fatalf("a dedicated answer took a reserved session: %q", w.client)
	}
	w.reset()
	w.in(brAttached("", "S-BR-FOREIGN", brBrowser(brPeer)))
	w.in(brAttached("", "S-BR-FOREIGN", brInfo(brPeer, "page", brPageURL, true)))
	w.in(brCreated("Target.targetInfoChanged", "", brInfo(brPeer, "page", brPageURL, true)))
	w.g.mu.Lock()
	relabelled := w.g.sessions["S-BR-FOREIGN"] != nil || w.g.targets[brPeer].typ != "browser"
	w.g.mu.Unlock()
	if len(w.client) != 0 || relabelled {
		t.Fatalf("a live browser target was relabelled in place: %q", w.client)
	}
	w.in(`{"method":"Target.targetDestroyed","params":{"targetId":"` + brPeer + `"},"sessionId":"S-RELAY-` + brRelayA + `"}`)
	w.in(brCreated("Target.targetCreated", "S-RELAY-"+brRelayA, brInfo(brPeer, "page", brPageURL, false)))
	w.forwarded(brAttach(11, brPeer, ""))
	w.reset()
	w.in(brAttached("", "S-BR-NEW-PAGE", brInfo(brPeer, "page", brPageURL, true)))
	w.g.mu.Lock()
	kept := w.g.sessions["S-BR-NEW-PAGE"] != nil || w.g.held["S-BR-NEW-PAGE"] != nil || w.g.reservedLocked("S-BR-NEW-PAGE")
	w.g.mu.Unlock()
	if !kept {
		t.Fatalf("a new ordinary incarnation was dropped: client=%q", w.client)
	}
}

func TestBrowserRootDetachEndsWithoutPublishing(t *testing.T) {
	w := brStream(t, brRootA, brRelayA, brHosts)
	w.in(brAttached("", "S-BR-NOID", brBrowser(brPeer)))
	w.forwarded(`{"id":3,"method":"Target.attachToBrowserTarget"}`)
	w.reset()
	w.in(`{"method":"Target.detachedFromTarget","params":{"sessionId":"S-BR-NOID"}}`)
	w.g.mu.Lock()
	gone := w.g.gone["S-BR-NOID"]
	w.g.mu.Unlock()
	if len(w.client) != 0 || !gone {
		t.Fatalf("a never-issued detach: client=%q gone=%t", w.client, gone)
	}
	w.in(`{"id":3,"result":{"sessionId":"S-BR-NOID"}}`)
	if len(w.client) != 1 || !strings.Contains(w.client[0], brSurface(t)) || w.browser("S-BR-NOID") {
		t.Fatalf("a dedicated answer after its session ended: %q", w.client)
	}
	w.forwarded(`{"id":4,"method":"Target.attachToBrowserTarget"}`)
	w.in(`{"id":4,"result":{"sessionId":"` + brDedSession + `"}}`)
	w.forwarded(`{"id":5,"method":"Target.attachToBrowserTarget","sessionId":"` + brDedSession + `"}`)
	w.in(`{"id":5,"result":{"sessionId":"S-BR-NESTED"},"sessionId":"` + brDedSession + `"}`)
	w.reset()
	w.in(`{"method":"Target.detachedFromTarget","params":{"sessionId":"` + brDedSession + `"}}`)
	if w.browser("S-BR-NESTED") || w.browser(brDedSession) || len(w.client) == 0 {
		t.Fatalf("a dedicated parent's detach left its child: client=%q", w.client)
	}
}

func TestBrowserRootLossAndRevocation(t *testing.T) {
	w := brStream(t, brRootA, brRelayA, brHosts)
	w.forwarded(brAttach(1, brRootA, ""))
	w.in(brAttached("", brRootSession, brBrowser(brRootA)))
	w.in(`{"id":1,"result":{"sessionId":"` + brRootSession + `"}}`)
	w.forwarded(`{"id":2,"method":"Target.attachToBrowserTarget","sessionId":"` + brRootSession + `"}`)
	w.in(`{"id":2,"result":{"sessionId":"S-BR-UNDER-ROOT"},"sessionId":"` + brRootSession + `"}`)
	w.forwarded(`{"id":3,"method":"Target.attachToBrowserTarget"}`)
	w.in(`{"id":3,"result":{"sessionId":"` + brDedSession + `"}}`)
	if !w.browser("S-BR-UNDER-ROOT") || !w.browser(brDedSession) {
		t.Fatal("the setup sessions are not browser sessions")
	}
	w.in(`{"method":"Target.targetDestroyed","params":{"targetId":"` + brRootA + `"},"sessionId":"S-RELAY-` + brRelayA + `"}`)
	if w.browser(brRootSession) || w.browser("S-BR-UNDER-ROOT") || !w.browser(brDedSession) {
		t.Fatalf("retirement: root=%t under=%t dedicated=%t", w.browser(brRootSession), w.browser("S-BR-UNDER-ROOT"), w.browser(brDedSession))
	}
	w.forwarded(`{"id":4,"method":"Target.attachToBrowserTarget","sessionId":"` + brDedSession + `"}`)
	w.in(`{"method":"Target.detachedFromTarget","params":{"sessionId":"S-RELAY-` + brRelayA + `"}}`)
	w.reset()
	w.in(`{"id":4,"result":{"sessionId":"S-BR-AFTER-LOSS"},"sessionId":"` + brDedSession + `"}`)
	if w.browser("S-BR-AFTER-LOSS") || len(w.client) != 1 || !strings.Contains(w.client[0], "refused") {
		t.Fatalf("a dedicated answer after relay loss: %q", w.client)
	}
}

func TestBrowserRootQueuedWaitersShareTheRead(t *testing.T) {
	w := brStream(t, brRootA, brRelayA, brHosts)
	relay := "S-RELAY-" + brRelayA
	_, first, read := w.proofRead("BR-QUEUED")
	queued, _, _ := parseCommand([]byte(brNamed(60, "Target.activateTarget", "BR-QUEUED", "")))
	ready := w.g.commandWait(queued)
	if ready == nil || queued.proof == nil {
		t.Fatal("a command queued behind the read did not join it")
	}
	w.in(`{"id":` + itoa(read) + `,"error":{"code":-32602,"message":"No target with given id found"},"sessionId":"` + relay + `"}`)
	select {
	case <-ready:
	default:
		t.Fatal("the queued command was not released by the read")
	}
	if w.g.commandWait(queued) != nil {
		t.Fatal("the queued command still waits")
	}
	for _, c := range []*command{first, queued} {
		v := w.g.fromCommand(c, c.id, true)
		if v.forward != nil || v.wait != nil || len(v.send) != 0 || !strings.Contains(string(v.reply), "No target with given id found") {
			t.Fatalf("a waiter on the shared read: %+v", v)
		}
	}
}

func TestBrowserRootReservationNotOwnerUntilConfirmed(t *testing.T) {
	const doc = "BR-DOC"
	w := brStream(t, brRootA, brRelayA, brHosts)
	w.g.observeAll([]targetInfo{{TargetID: doc, Type: "page", URL: "https://other.ordinary.test/doc", BrowserContextID: "CTX"}})
	w.g.mu.Lock()
	nt := &navTarget{target: doc, session: "S-BR-DOC-NAV", ready: make(chan struct{}), done: true}
	w.g.navTargets[doc] = nt
	w.g.navSessions[nt.session] = nt
	w.g.mu.Unlock()
	w.sent(brAttach(9, doc, ""))
	w.in(`{"id":9,"result":{"sessionId":"S-BR-DOC"}}`)
	asked := ""
	for _, m := range w.chrome {
		if strings.Contains(m, `"method":"Target.getTargetInfo"`) && strings.Contains(m, doc) {
			asked = m
		}
	}
	var read struct {
		ID int64 `json:"id"`
	}
	if json.Unmarshal([]byte(asked), &read) != nil {
		t.Fatalf("no confirmation read: %q", w.chrome)
	}
	w.reset()
	early := `{"method":"Runtime.executionContextsCleared","params":{},"sessionId":"S-BR-DOC"}`
	w.in(early)
	if len(w.client) != 0 || len(w.chrome) != 0 {
		t.Fatalf("a message on a reserved session before confirmation: client=%q chrome=%q", w.client, w.chrome)
	}
	w.in(`{"id":` + itoa(read.ID) + `,"result":{"targetInfo":` + brInfo(doc, "page", "https://other.ordinary.test/doc", true) + `},"sessionId":"S-RELAY-` + brRelayA + `"}`)
	if len(w.client) != 1 || !strings.Contains(w.client[0], `"id":9`) || strings.Contains(strings.Join(w.client, ""), "executionContextsCleared") {
		t.Fatalf("the confirmed attachment: %q", w.client)
	}
	w.reset()
	w.in(early)
	if len(w.client) != 1 || !strings.Contains(w.client[0], "executionContextsCleared") {
		t.Fatalf("the first message after confirmation: %q", w.client)
	}
}

func TestBrowserRootReservedPrivateHoldDropped(t *testing.T) {
	const doc = "BR-DOC-2"
	w := brStream(t, brRootA, brRelayA, brHosts)
	w.g.observeAll([]targetInfo{{TargetID: doc, Type: "page", URL: "https://other.ordinary.test/doc", BrowserContextID: "CTX"}})
	w.g.mu.Lock()
	nt := &navTarget{target: doc, session: "S-BR-DOC2-NAV", ready: make(chan struct{}), done: true}
	w.g.navTargets[doc] = nt
	w.g.navSessions[nt.session] = nt
	w.g.mu.Unlock()
	w.sent(brAttach(9, doc, ""))
	w.in(brAttached("", "S-BR-LATER-NAV", brInfo(doc, "page", "https://other.ordinary.test/doc", true)))
	w.in(`{"id":9,"result":{"sessionId":"S-BR-CLIENT"}}`)
	asked := ""
	for _, m := range w.chrome {
		if strings.Contains(m, `"method":"Target.getTargetInfo"`) && strings.Contains(m, doc) {
			asked = m
		}
	}
	var read struct {
		ID int64 `json:"id"`
	}
	if json.Unmarshal([]byte(asked), &read) != nil {
		t.Fatalf("no confirmation read: %q", w.chrome)
	}
	w.g.mu.Lock()
	later := &navTarget{target: doc, session: "S-BR-LATER-NAV", ready: make(chan struct{}), done: true}
	w.g.navSessions[later.session] = later
	w.g.mu.Unlock()
	w.reset()
	w.in(`{"id":` + itoa(read.ID) + `,"result":{"targetInfo":` + brInfo(doc, "page", "https://other.ordinary.test/doc", true) + `},"sessionId":"S-RELAY-` + brRelayA + `"}`)
	joined := strings.Join(w.client, "")
	w.g.mu.Lock()
	installed := w.g.sessions["S-BR-LATER-NAV"] != nil
	client := w.g.sessions["S-BR-CLIENT"] != nil
	w.g.mu.Unlock()
	if strings.Contains(joined, "S-BR-LATER-NAV") || installed || !client || !strings.Contains(joined, `"id":9`) {
		t.Fatalf("a held attachment on a private session: client=%q installed=%t", w.client, installed)
	}
}
