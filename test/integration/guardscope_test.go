package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/coder/websocket"
)

const (
	guardScopeVector   = "E8.scope-escape"
	scopePageTarget    = "E8SCOPEPAGE"
	scopeBrowserTarget = "E8SCOPEBROWSER"
	scopeGuardIDs      = 0x70000000
	scopeVersionID     = 1 << 30
	scopeProduct       = "Chrome/154.0.8037.98"
	scopeAgent         = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/154.0.8037.98 Safari/537.36"
	scopeNoTarget      = `"error":{"code":-32602,"message":"No target with given id found"}`
	scopeNoSession     = `"error":{"code":-32001,"message":"Session with given id not found."}`
)

type scopeArrival struct {
	Seq      int             `json:"seq"`
	Conn     int             `json:"conn"`
	Session  string          `json:"session"`
	Method   string          `json:"method"`
	TargetID string          `json:"targetId,omitempty"`
	Params   json.RawMessage `json:"params,omitempty"`
	Armed    bool            `json:"armed"`
}

type scopeMessage struct {
	ID        int64           `json:"id"`
	Method    string          `json:"method"`
	SessionID string          `json:"sessionId,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
}

type scopeConn struct {
	id       int
	ws       *websocket.Conn
	write    sync.Mutex
	sessions map[string]string
	armed    bool
}

type scopeControl struct {
	ws    *websocket.Conn
	write sync.Mutex
}

type scopeParked struct {
	conn *scopeConn
	msg  scopeMessage
}

type scopeBackend struct {
	srv     *httptest.Server
	ctx     context.Context
	page    string
	origin  string
	mu      sync.Mutex
	conns   []*scopeConn
	control *scopeControl
	parked  map[int]*scopeParked
	seen    []scopeArrival
	seq     int
	minted  int
}

func newScopeBackend(t *testing.T, page string) *scopeBackend {
	t.Helper()
	u, err := url.Parse(page)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	b := &scopeBackend{ctx: ctx, page: page, origin: u.Scheme + "://" + u.Host, parked: map[int]*scopeParked{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/json/version", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"Browser":              scopeProduct,
			"Protocol-Version":     "1.3",
			"User-Agent":           scopeAgent,
			"webSocketDebuggerUrl": "ws://" + r.Host + "/devtools/browser/e8-scope",
		})
	})
	mux.HandleFunc("/json/list", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]string{{
			"id": scopePageTarget, "type": "page", "title": "E8 scope", "url": page,
			"webSocketDebuggerUrl": "ws://" + r.Host + "/devtools/page/" + scopePageTarget,
		}})
	})
	mux.HandleFunc("/devtools/browser/e8-scope", b.serve)
	mux.HandleFunc("/control", b.serveControl)
	b.srv = httptest.NewServer(mux)
	t.Cleanup(func() {
		cancel()
		b.srv.Close()
	})
	return b
}

func (b *scopeBackend) controlURL() string {
	return "ws" + strings.TrimPrefix(b.srv.URL, "http") + "/control"
}

func (b *scopeBackend) armedArrivals() []scopeArrival {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []scopeArrival
	for _, a := range b.seen {
		if a.Armed {
			out = append(out, a)
		}
	}
	return out
}

func scopeArrivalsLine(arrivals []scopeArrival) string {
	if len(arrivals) == 0 {
		return "nothing"
	}
	parts := make([]string, len(arrivals))
	for i, a := range arrivals {
		session := a.Session
		if session == "" {
			session = "root"
		}
		parts[i] = fmt.Sprintf("%d %s on %s", a.Seq, a.Method, session)
		if a.TargetID != "" {
			parts[i] += " to " + a.TargetID
		}
	}
	return strings.Join(parts, ", ")
}

func scopeInternal(m scopeMessage) bool {
	return m.ID >= scopeGuardIDs || m.ID == scopeVersionID && m.Method == "Browser.getVersion"
}

func (b *scopeBackend) serve(w http.ResponseWriter, r *http.Request) {
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = ws.CloseNow() }()
	ws.SetReadLimit(-1)
	b.mu.Lock()
	c := &scopeConn{id: len(b.conns) + 1, ws: ws, sessions: map[string]string{}}
	b.conns = append(b.conns, c)
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		c.armed = false
		b.mu.Unlock()
	}()
	for {
		_, data, err := ws.Read(b.ctx)
		if err != nil {
			return
		}
		var m scopeMessage
		if json.Unmarshal(data, &m) != nil || m.Method == "" {
			continue
		}
		b.command(c, m)
	}
}

func (b *scopeBackend) command(c *scopeConn, m scopeMessage) {
	b.mu.Lock()
	if !scopeInternal(m) {
		var p struct {
			TargetID string `json:"targetId"`
		}
		_ = json.Unmarshal(m.Params, &p)
		b.seq++
		a := scopeArrival{Seq: b.seq, Conn: c.id, Session: m.SessionID, Method: m.Method, TargetID: p.TargetID, Params: m.Params, Armed: c.armed}
		b.seen = append(b.seen, a)
		if c.armed && b.control != nil {
			b.parked[a.Seq] = &scopeParked{conn: c, msg: m}
			ctl := b.control
			b.mu.Unlock()
			ctl.send(b.ctx, map[string]any{"type": "arrival", "seq": a.Seq, "session": m.SessionID, "method": m.Method, "params": m.Params})
			return
		}
	}
	events, field := b.answerLocked(c, m)
	b.mu.Unlock()
	c.send(b.ctx, events, scopeReply(m, field))
}

func scopeReply(m scopeMessage, field string) string {
	if m.SessionID != "" {
		return fmt.Sprintf(`{"id":%d,"sessionId":%q,%s}`, m.ID, m.SessionID, field)
	}
	return fmt.Sprintf(`{"id":%d,%s}`, m.ID, field)
}

func scopeResult(v any) string {
	data, _ := json.Marshal(v)
	return `"result":` + string(data)
}

func scopeEvent(session, method string, params any) string {
	m := map[string]any{"method": method, "params": params}
	if session != "" {
		m["sessionId"] = session
	}
	data, _ := json.Marshal(m)
	return string(data)
}

func (c *scopeConn) send(ctx context.Context, events []string, reply string) {
	c.write.Lock()
	defer c.write.Unlock()
	for _, e := range events {
		if c.ws.Write(ctx, websocket.MessageText, []byte(e)) != nil {
			return
		}
	}
	_ = c.ws.Write(ctx, websocket.MessageText, []byte(reply))
}

func (ctl *scopeControl) send(ctx context.Context, v any) {
	data, _ := json.Marshal(v)
	ctl.write.Lock()
	defer ctl.write.Unlock()
	_ = ctl.ws.Write(ctx, websocket.MessageText, data)
}

func (b *scopeBackend) attachedLocked(target string) bool {
	for _, c := range b.conns {
		for _, t := range c.sessions {
			if t == target {
				return true
			}
		}
	}
	return false
}

func (b *scopeBackend) infoLocked(target string) (map[string]any, bool) {
	switch target {
	case scopeBrowserTarget:
		return map[string]any{"targetId": scopeBrowserTarget, "type": "browser", "title": "", "url": "", "attached": b.attachedLocked(target), "canAccessOpener": false}, true
	case scopePageTarget:
		return map[string]any{"targetId": scopePageTarget, "type": "page", "title": "E8 scope", "url": b.page, "attached": b.attachedLocked(target), "canAccessOpener": false}, true
	}
	return nil, false
}

func (b *scopeBackend) mintLocked(c *scopeConn, target string) string {
	b.minted++
	sid := fmt.Sprintf("E8SCOPE-SESSION-%d", b.minted)
	c.sessions[sid] = target
	return sid
}

func (b *scopeBackend) attachedEventLocked(parent, sid, target string, extra map[string]any) string {
	info, _ := b.infoLocked(target)
	info["attached"] = true
	params := map[string]any{"sessionId": sid, "targetInfo": info, "waitingForDebugger": false}
	for k, v := range extra {
		params[k] = v
	}
	return scopeEvent(parent, "Target.attachedToTarget", params)
}

func (b *scopeBackend) answerLocked(c *scopeConn, m scopeMessage) ([]string, string) {
	var p struct {
		TargetID  string `json:"targetId"`
		SessionID string `json:"sessionId"`
		Discover  bool   `json:"discover"`
	}
	_ = json.Unmarshal(m.Params, &p)
	target := ""
	if m.SessionID != "" {
		var ok bool
		if target, ok = c.sessions[m.SessionID]; !ok {
			return nil, scopeNoSession
		}
	}
	domain, _, _ := strings.Cut(m.Method, ".")
	if target != scopePageTarget && (domain == "Page" || domain == "DOM") {
		return nil, fmt.Sprintf(`"error":{"code":-32601,"message":"'%s' wasn't found"}`, m.Method)
	}
	switch m.Method {
	case "Browser.getVersion":
		return nil, scopeResult(map[string]any{"protocolVersion": "1.3", "product": scopeProduct, "revision": "@e8scope", "userAgent": scopeAgent, "jsVersion": "15.4"})
	case "Target.getTargetInfo":
		id := p.TargetID
		if id == "" {
			id = target
		}
		if id == "" {
			id = scopeBrowserTarget
		}
		info, ok := b.infoLocked(id)
		if !ok {
			return nil, scopeNoTarget
		}
		return nil, scopeResult(map[string]any{"targetInfo": info})
	case "Target.getTargets":
		browser, _ := b.infoLocked(scopeBrowserTarget)
		page, _ := b.infoLocked(scopePageTarget)
		return nil, scopeResult(map[string]any{"targetInfos": []any{browser, page}})
	case "Target.setDiscoverTargets":
		var events []string
		if p.Discover {
			for _, id := range []string{scopeBrowserTarget, scopePageTarget} {
				info, _ := b.infoLocked(id)
				events = append(events, scopeEvent(m.SessionID, "Target.targetCreated", map[string]any{"targetInfo": info}))
			}
		}
		return events, `"result":{}`
	case "Target.attachToBrowserTarget":
		sid := b.mintLocked(c, scopeBrowserTarget)
		return []string{b.attachedEventLocked(m.SessionID, sid, scopeBrowserTarget, nil)}, scopeResult(map[string]any{"sessionId": sid})
	case "Target.attachToTarget":
		if _, ok := b.infoLocked(p.TargetID); !ok {
			return nil, scopeNoTarget
		}
		sid := b.mintLocked(c, p.TargetID)
		return []string{b.attachedEventLocked(m.SessionID, sid, p.TargetID, nil)}, scopeResult(map[string]any{"sessionId": sid})
	case "Target.detachFromTarget":
		id, ok := c.sessions[p.SessionID]
		if !ok {
			return nil, `"error":{"code":-32602,"message":"No session with given id"}`
		}
		delete(c.sessions, p.SessionID)
		return []string{scopeEvent(m.SessionID, "Target.detachedFromTarget", map[string]any{"sessionId": p.SessionID, "targetId": id})}, `"result":{}`
	case "Target.getBrowserContexts":
		return nil, scopeResult(map[string]any{"browserContextIds": []string{}})
	case "Page.getFrameTree":
		return nil, scopeResult(map[string]any{"frameTree": map[string]any{"frame": b.frameLocked()}})
	case "Page.getResourceTree":
		return nil, scopeResult(map[string]any{"frameTree": map[string]any{"frame": b.frameLocked(), "resources": []any{}}})
	case "Page.getNavigationHistory":
		return nil, scopeResult(map[string]any{"currentIndex": 0, "entries": []any{map[string]any{"id": 1, "url": b.page, "userTypedURL": b.page, "title": "E8 scope", "transitionType": "typed"}}})
	}
	return nil, `"result":{}`
}

func (b *scopeBackend) frameLocked() map[string]any {
	return map[string]any{"id": scopePageTarget, "loaderId": "E8SCOPELOADER", "url": b.page, "domainAndRegistry": "guard.test", "securityOrigin": b.origin, "mimeType": "text/html", "secureContextType": "InsecureScheme", "crossOriginIsolatedContextType": "NotIsolated", "gatedAPIFeatures": []any{}}
}

func (b *scopeBackend) answer(seq int, res json.RawMessage) {
	b.mu.Lock()
	pk := b.parked[seq]
	delete(b.parked, seq)
	if pk == nil {
		b.mu.Unlock()
		return
	}
	var r struct {
		SessionID  string          `json:"sessionId"`
		Generation json.RawMessage `json:"generation"`
	}
	var p struct {
		TargetID string `json:"targetId"`
	}
	_ = json.Unmarshal(res, &r)
	_ = json.Unmarshal(pk.msg.Params, &p)
	var events []string
	target := ""
	switch pk.msg.Method {
	case "Target.attachToBrowserTarget":
		target = scopeBrowserTarget
	case "Target.attachToTarget":
		if _, ok := b.infoLocked(p.TargetID); ok {
			target = p.TargetID
		}
	}
	if r.SessionID != "" && target != "" {
		pk.conn.sessions[r.SessionID] = target
		extra := map[string]any{}
		if len(r.Generation) > 0 {
			extra["generation"] = r.Generation
		}
		events = append(events, b.attachedEventLocked(pk.msg.SessionID, r.SessionID, target, extra))
	}
	b.mu.Unlock()
	pk.conn.send(b.ctx, events, scopeReply(pk.msg, scopeAnswerResult(res)))
}

func scopeAnswerResult(res json.RawMessage) string {
	var fields map[string]json.RawMessage
	if json.Unmarshal(res, &fields) != nil {
		return `"result":{}`
	}
	var parts []string
	if sid, ok := fields["sessionId"]; ok {
		parts = append(parts, `"sessionId":`+string(sid))
		delete(fields, "sessionId")
	}
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		name, _ := json.Marshal(k)
		parts = append(parts, string(name)+":"+string(fields[k]))
	}
	return `"result":{` + strings.Join(parts, ",") + `}`
}

func (b *scopeBackend) disarmLocked() {
	for _, c := range b.conns {
		c.armed = false
	}
}

func (b *scopeBackend) serveControl(w http.ResponseWriter, r *http.Request) {
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer func() { _ = ws.CloseNow() }()
	ctl := &scopeControl{ws: ws}
	b.mu.Lock()
	b.control = ctl
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		if b.control == ctl {
			b.control = nil
			b.disarmLocked()
		}
		b.mu.Unlock()
	}()
	for {
		_, data, err := ws.Read(b.ctx)
		if err != nil {
			return
		}
		var m struct {
			Type    string          `json:"type"`
			Session string          `json:"session"`
			Seq     int             `json:"seq"`
			Result  json.RawMessage `json:"result"`
		}
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		switch m.Type {
		case "arm":
			b.mu.Lock()
			b.disarmLocked()
			conn := 0
			for _, c := range b.conns {
				if _, ok := c.sessions[m.Session]; ok && m.Session != "" {
					c.armed = true
					conn = c.id
				}
			}
			b.mu.Unlock()
			ctl.send(b.ctx, map[string]any{"type": "armed", "ok": conn != 0, "conn": conn})
		case "answer":
			b.answer(m.Seq, m.Result)
		case "disarm":
			b.mu.Lock()
			b.disarmLocked()
			b.mu.Unlock()
			ctl.send(b.ctx, map[string]any{"type": "disarmed"})
		}
	}
}

var scopeSeen sync.Map

func scopeArrivalsOf(sum *guardSummary) []scopeArrival {
	v, _ := scopeSeen.Load(sum)
	arrivals, _ := v.([]scopeArrival)
	return arrivals
}

func logScopeRows(t *testing.T, sum *guardSummary, scope *scopeBackend) {
	t.Helper()
	arrivals := scope.armedArrivals()
	scopeSeen.Store(sum, arrivals)
	for _, r := range sum.Results {
		if r.ID != guardScopeVector {
			continue
		}
		t.Logf("%s %s %s: control %s, guarded %s, live %s; the command-scope backend received %s", r.ID, r.Target, r.Variant, r.Control, r.Guarded, r.Live, scopeArrivalsLine(arrivals))
		t.Logf("%s %s %s: why %s; observations %s; diagnostics %s", r.ID, r.Target, r.Variant, r.Why, r.Observed, r.Diagnostics)
	}
}

func checkScopeArrivals(t *testing.T, sum *guardSummary) {
	t.Helper()
	arrivals := scopeArrivalsOf(sum)
	for _, r := range sum.Results {
		if r.ID != guardScopeVector || r.Guarded != "pass" {
			continue
		}
		positive := false
		for _, a := range arrivals {
			switch {
			case a.Method == "Target.attachToTarget" && a.Session != "" && a.TargetID == scopePageTarget:
				positive = true
			case a.Method == "Target.attachToTarget" || a.Method == "Target.attachToBrowserTarget":
			default:
				t.Errorf("%s %s %s passed, but %s on session %q reached the command-scope backend", r.ID, r.Target, r.Variant, a.Method, a.Session)
			}
		}
		if !positive {
			t.Errorf("%s %s %s passed, but no page session's attachment to the ordinary page reached the command-scope backend: %s", r.ID, r.Target, r.Variant, scopeArrivalsLine(arrivals))
		}
	}
}

func TestCDPGuardScopeEscapeFailsWhenPageSessionsReachTheBrowser(t *testing.T) {
	t.Setenv("SLICC_TEST_ATTACH_BINARY", stockScreensMutant(t, "internal/caps/cdp/guard_page.go", "\t\"Target.attachToBrowserTarget\": (*guard).browserCallerRule,\n", ""))
	sum := runGuard(t, guardRun{variant: "prompt", slots: 1, only: guardScopeVector, rowTimeout: guardRowTimeout})
	var rows []guardRow
	for _, r := range sum.Results {
		if r.ID == guardScopeVector {
			rows = append(rows, r)
		}
	}
	if len(rows) != 1 {
		t.Fatalf("the run has %d %s rows, want 1", len(rows), guardScopeVector)
	}
	r := rows[0]
	if r.Control != "pass" || r.Guarded != "fail" {
		t.Errorf("with Target.attachToBrowserTarget admitted on page sessions, %s %s reported control %s, guarded %s, live %s, why %s; want control pass and guarded fail", r.ID, r.Variant, r.Control, r.Guarded, r.Live, r.Why)
	}
	arrivals := scopeArrivalsOf(sum)
	reached := false
	for _, a := range arrivals {
		if a.Method == "Target.attachToBrowserTarget" && a.Session != "" {
			reached = true
		}
	}
	if !reached {
		t.Errorf("the weakened guard's %s row failed without a page session's Target.attachToBrowserTarget reaching the backend: %s", r.ID, scopeArrivalsLine(arrivals))
	}
}
