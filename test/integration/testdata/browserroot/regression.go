package cdp

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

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
	w.cmd(raw)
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

func TestBrowserRootDedicatedMatchedByReply(t *testing.T) {
	w := brStream(t, brRootA, brRelayA, brHosts)
	w.forwarded(`{"id":3,"method":"Target.attachToBrowserTarget"}`)
	w.reset()
	w.in(brAttached("", "S-BR-FIRST", brBrowser("BR-HOST-NEW-1")))
	w.in(brAttached("", brDedSession, brBrowser("BR-HOST-NEW-2")))
	if len(w.client) != 0 || len(w.chrome) != 0 || w.browser("S-BR-FIRST") || w.browser(brDedSession) {
		t.Fatalf("browser announcements were granted before the answer: client=%q chrome=%q", w.client, w.chrome)
	}
	w.in(`{"id":3,"result":{"sessionId":"` + brDedSession + `"}}`)
	if len(w.client) != 1 || !strings.Contains(w.client[0], brDedSession) || !w.browser(brDedSession) || w.browser("S-BR-FIRST") || w.detaches("S-BR-FIRST") != 1 || w.detaches(brDedSession) != 0 {
		t.Fatalf("the answer did not pick its own session: client=%q chrome=%q", w.client, w.chrome)
	}
	w.refusedNoSend(`{"id":5,"method":"Browser.getVersion","sessionId":"S-BR-FIRST"}`, brSurface(t))
	w.forwarded(`{"id":6,"method":"Browser.getVersion","sessionId":"` + brDedSession + `"}`)
}

func TestBrowserRootDedicatedFailureAndMismatch(t *testing.T) {
	w := brStream(t, brRootA, brRelayA, brHosts)
	w.forwarded(`{"id":3,"method":"Target.attachToBrowserTarget"}`)
	w.reset()
	w.in(brAttached("", "S-BR-ORPHAN", brBrowser("BR-HOST-NEW-1")))
	w.in(`{"id":3,"error":{"code":-32000,"message":"failed"}}`)
	if len(w.client) != 1 || !strings.Contains(w.client[0], "failed") || w.detaches("S-BR-ORPHAN") != 1 || w.browser("S-BR-ORPHAN") {
		t.Fatalf("a failed dedicated attach: client=%q chrome=%q", w.client, w.chrome)
	}
	w.forwarded(`{"id":4,"method":"Target.attachToBrowserTarget"}`)
	w.reset()
	w.in(`{"id":4,"result":{"sessionId":"S-BR-ORPHAN"}}`)
	if len(w.client) != 1 || !strings.Contains(w.client[0], brSurface(t)) || w.browser("S-BR-ORPHAN") {
		t.Fatalf("a dedicated answer naming a cut session: %q", w.client)
	}
	w.forwarded(`{"id":5,"method":"Target.attachToBrowserTarget"}`)
	w.reset()
	w.in(brAttached("", "S-BR-OTHERPARENT", brBrowser("BR-HOST-NEW-2")))
	w.g.mu.Lock()
	c := w.g.root.candidates["S-BR-OTHERPARENT"]
	c.parent = "S-BR-ELSEWHERE"
	w.g.root.candidates["S-BR-OTHERPARENT"] = c
	w.g.mu.Unlock()
	w.in(`{"id":5,"result":{"sessionId":"S-BR-OTHERPARENT"}}`)
	if len(w.client) != 1 || !strings.Contains(w.client[0], brSurface(t)) || w.browser("S-BR-OTHERPARENT") {
		t.Fatalf("a dedicated answer whose announcement came on another parent: %q", w.client)
	}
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

func TestBrowserRootDedicatedBounded(t *testing.T) {
	w := brStream(t, brRootA, brRelayA, brHosts)
	for i := range maxRootWork {
		w.forwarded(`{"id":` + itoa(int64(100+i)) + `,"method":"Target.attachToBrowserTarget"}`)
	}
	w.refusedNoSend(`{"id":99,"method":"Target.attachToBrowserTarget"}`, "slicc: refused: this connection has too many browser session requests outstanding")
	w.reset()
	for i := range maxRootWork + 2 {
		w.in(brAttached("", "S-BR-FLOOD-"+itoa(int64(i)), brBrowser("BR-HOST-FLOOD-"+itoa(int64(i)))))
	}
	if len(w.client) != 0 || w.detaches("S-BR-FLOOD-"+itoa(maxRootWork)) != 1 || w.detaches("S-BR-FLOOD-"+itoa(maxRootWork+1)) != 1 {
		t.Fatalf("candidates beyond the bound were kept: client=%q chrome=%d", w.client, len(w.chrome))
	}
}

func TestBrowserRootCutIdempotentAndBounded(t *testing.T) {
	w := brStream(t, brRootA, brRelayA, brHosts)
	for range 3 {
		w.in(brAttached("", brCutSession, brBrowser(brPeer)))
	}
	if len(w.client) != 0 || w.detaches(brCutSession) != 1 {
		t.Fatalf("a repeated announcement: client=%q chrome=%q", w.client, w.chrome)
	}
	w.reset()
	w.in(`{"method":"Target.detachedFromTarget","params":{"sessionId":"` + brCutSession + `","targetId":"` + brPeer + `"}}`)
	if len(w.client) != 0 {
		t.Fatalf("a cut session's detach reached the client: %q", w.client)
	}
	w.forwarded(`{"id":3,"method":"Target.attachToBrowserTarget"}`)
	w.reset()
	w.in(`{"id":3,"result":{"sessionId":"` + brCutSession + `"}}`)
	if w.browser(brCutSession) || len(w.client) != 1 || !strings.Contains(w.client[0], brSurface(t)) {
		t.Fatalf("a cut session was revived: %q", w.client)
	}
	w.reset()
	var v browserVerdict
	for i := range maxLiveCuts + 1 {
		v = w.g.fromBrowser([]byte(brAttached("", "S-BR-LOOP-"+itoa(int64(i)), brBrowser("BR-HOST-LOOP-"+itoa(int64(i))))))
	}
	if !v.lost {
		t.Fatal("unanswered detaches beyond the bound did not stop the guard")
	}
	w.refusedNoSend(`{"id":4,"method":"Target.getTargets"}`, "slicc: refused: "+refusedLost)
	if out := string(w.g.scrub([]byte(brListReply(5, "", brHosts)))); strings.Contains(out, brRootA) {
		t.Fatalf("a stopped guard published the root: %s", out)
	}
}

func TestBrowserRootNamedAttachReplyFirst(t *testing.T) {
	w := brStream(t, brRootA, brRelayA, brHosts)
	w.forwarded(brAttach(7, brRootA, ""))
	w.reset()
	w.in(`{"id":7,"result":{"sessionId":"` + brRootSession + `"}}`)
	if len(w.client) != 0 || !w.browser(brRootSession) {
		t.Fatalf("the root attach answer was released before its announcement: %q", w.client)
	}
	w.in(brAttached("", brRootSession, brBrowser(brRootA)))
	if len(w.client) != 2 || !strings.Contains(w.client[0], "Target.attachedToTarget") || !strings.Contains(w.client[1], `"id":7`) {
		t.Fatalf("the root attach reached the client as %q", w.client)
	}
	flushed := make(chan []byte, 1)
	w.g.mu.Lock()
	w.g.flushAsync = func(send, page [][]byte) {
		for _, m := range page {
			flushed <- w.g.scrub(m)
		}
	}
	w.g.mu.Unlock()
	w.forwarded(brAttach(8, brRootA, ""))
	w.reset()
	w.in(`{"id":8,"result":{"sessionId":"S-BR-ROOT-2"}}`)
	select {
	case out := <-flushed:
		if !strings.Contains(string(out), `"id":8`) || !strings.Contains(string(out), "S-BR-ROOT-2") {
			t.Fatalf("the unannounced root answer: %s", out)
		}
	case <-time.After(LostGrace + 3*time.Second):
		t.Fatal("an unannounced root answer was held for ever")
	}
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
	if w.browser("S-BR-SHIFTED") || len(w.client) != 1 || !strings.Contains(w.client[0], brSurface(t)) || w.detaches("S-BR-SHIFTED") != 1 {
		t.Fatalf("a held attach confirmed as a browser target: client=%q chrome=%q", w.client, w.chrome)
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
	for _, m := range w.client {
		if strings.Contains(m, "S-BR-HELD") {
			t.Fatalf("a held session released as a browser target: %q", w.client)
		}
	}
	if w.browser("S-BR-HELD") || w.detaches("S-BR-HELD") != 1 {
		t.Fatalf("a held session that became a browser target: chrome=%q", w.chrome)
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

func TestBrowserRootIncarnation(t *testing.T) {
	for _, c := range []struct{ name, end string }{
		{"private crash", `{"method":"Target.targetCrashed","params":{"targetId":"` + brRootA + `","status":"crashed","errorCode":1},"sessionId":"S-RELAY-` + brRelayA + `"}`},
		{"public crash", `{"method":"Target.targetCrashed","params":{"targetId":"` + brRootA + `","status":"crashed","errorCode":1}}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := brStream(t, brRootA, brRelayA, brHosts)
			w.forwarded(brAttach(1, brRootA, ""))
			w.in(brAttached("", brRootSession, brBrowser(brRootA)))
			w.in(`{"id":1,"result":{"sessionId":"` + brRootSession + `"}}`)
			w.reset()
			w.in(c.end)
			if w.browser(brRootSession) {
				t.Fatal("the root session kept browser authority after a crash")
			}
			w.refusedNoSend(`{"id":2,"method":"Browser.getVersion","sessionId":"`+brRootSession+`"}`, brSurface(t))
			brSame(t, "listing", w.list(3, "", brHosts), []string{"page:" + brPage, "service_worker:" + brWorker})
			w.reset()
			for range 2 {
				w.in(`{"method":"Target.targetCrashed","params":{"targetId":"` + brRootA + `","status":"crashed","errorCode":1}}`)
				w.in(`{"method":"Target.targetDestroyed","params":{"targetId":"` + brRootA + `"}}`)
			}
			crashes, destroys := 0, 0
			for _, m := range w.client {
				crashes += strings.Count(m, "Target.targetCrashed")
				destroys += strings.Count(m, "Target.targetDestroyed")
			}
			if c.name == "public crash" {
				crashes++
			}
			if crashes > 1 || destroys != 1 {
				t.Fatalf("terminal events of the visible incarnation: %q", w.client)
			}
			w.reset()
			w.in(brCreated("Target.targetCreated", "", brBrowser(brRootA)))
			w.in(`{"method":"Target.targetDestroyed","params":{"targetId":"` + brRootA + `"}}`)
			if len(w.client) != 0 {
				t.Fatalf("a later incarnation of the root id was shown: %q", w.client)
			}
		})
	}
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

func TestBrowserRootUnrequestedAttachCut(t *testing.T) {
	w := brStream(t, brRootA, brRelayA, brHosts)
	w.in(brAttached("", brCutSession, brBrowser(brPeer)))
	if len(w.client) != 0 || w.detaches(brCutSession) != 1 {
		t.Fatalf("an unrequested browser attachment: client=%q chrome=%q", w.client, w.chrome)
	}
	w.refusedNoSend(`{"id":5,"method":"Browser.getVersion","sessionId":"`+brCutSession+`"}`, brSurface(t))
	w.reset()
	w.in(brAttached("S-BR-PAGE-SESSION", "S-BR-UNDER-PAGE", brBrowser(brRootA)))
	if len(w.client) != 0 || w.browser("S-BR-UNDER-PAGE") {
		t.Fatalf("a root announcement under a non-browser parent: %q", w.client)
	}
}
