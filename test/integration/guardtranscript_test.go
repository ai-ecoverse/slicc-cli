package integration

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/coder/websocket"
)

const (
	transcriptProduct = "Chrome/154.0.8037.98"
	transcriptAgent   = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/154.0.8037.98 Safari/537.36"
	transcriptLobby   = "lobby"
	transcriptDrain   = "Runtime.runIfWaitingForDebugger"
)

type transcriptBackend struct {
	srv     *httptest.Server
	ctx     context.Context
	mu      sync.Mutex
	replays map[string]*transcriptReplay
	pending *transcriptReplay
	next    int
	lagTree bool
}

type transcriptTarget struct {
	id, typ, url, title, opener string
	root                        map[string]any
	children                    []map[string]any
	staged                      json.RawMessage
}

type transcriptConn struct {
	ws       *websocket.Conn
	write    sync.Mutex
	replay   *transcriptReplay
	sessions map[string]string
	enabled  map[string]bool
	private  bool
}

type transcriptControl struct {
	ws    *websocket.Conn
	write sync.Mutex
}

type transcriptReplay struct {
	b         *transcriptBackend
	id        string
	name      string
	side      string
	mu        sync.Mutex
	ctl       *transcriptControl
	conns     []*transcriptConn
	main      *transcriptConn
	targets   map[string]*transcriptTarget
	order     []string
	page      string
	browser   string
	public    string
	private   string
	unknown   string
	popup     string
	minted    int
	guard     int
	drains    []int
	closed    bool
	commands  []string
	unhandled map[string]int
	contexts  map[string]map[int64]string
	bindings  map[string]map[string]bool
	lagged    bool
	deferred  []string
}

type transcriptMessage struct {
	ID        *int64          `json:"id,omitempty"`
	Method    string          `json:"method,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
}

func newTranscriptBackend(t *testing.T, lagTree bool) *transcriptBackend {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	b := &transcriptBackend{ctx: ctx, replays: map[string]*transcriptReplay{}, lagTree: lagTree}
	mux := http.NewServeMux()
	mux.HandleFunc("/json/version", func(w http.ResponseWriter, r *http.Request) {
		key := transcriptLobby
		b.mu.Lock()
		if b.pending != nil {
			key = b.pending.id
		}
		b.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]string{
			"Browser":              transcriptProduct,
			"Protocol-Version":     "1.3",
			"User-Agent":           transcriptAgent,
			"webSocketDebuggerUrl": "ws://" + r.Host + "/devtools/browser/" + key,
		})
	})
	mux.HandleFunc("/json/list", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]any{})
	})
	mux.HandleFunc("/devtools/browser/", b.serve)
	mux.HandleFunc("/control", b.serveControl)
	b.srv = httptest.NewServer(mux)
	t.Cleanup(func() {
		cancel()
		b.srv.Close()
	})
	return b
}

func (b *transcriptBackend) controlURL() string {
	return "ws" + strings.TrimPrefix(b.srv.URL, "http") + "/control"
}

func transcriptID(n int) string {
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	return strings.ToUpper(hex.EncodeToString(buf))
}

func (b *transcriptBackend) serve(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimPrefix(r.URL.Path, "/devtools/browser/")
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer func() { _ = ws.CloseNow() }()
	ws.SetReadLimit(-1)
	b.mu.Lock()
	rp := b.replays[key]
	b.mu.Unlock()
	c := &transcriptConn{ws: ws, replay: rp, sessions: map[string]string{}, enabled: map[string]bool{}, private: r.URL.Query().Get("private") == "1"}
	if rp != nil {
		rp.mu.Lock()
		rp.conns = append(rp.conns, c)
		rp.mu.Unlock()
	}
	for {
		_, data, err := ws.Read(b.ctx)
		if err != nil {
			return
		}
		var m transcriptMessage
		if json.Unmarshal(data, &m) != nil || m.ID == nil || m.Method == "" {
			continue
		}
		if rp == nil {
			c.lobby(b.ctx, m)
			continue
		}
		rp.command(c, m, data)
	}
}

func (c *transcriptConn) lobby(ctx context.Context, m transcriptMessage) {
	field := `"result":{}`
	switch m.Method {
	case "Browser.getVersion":
		field = transcriptResult(map[string]any{"protocolVersion": "1.3", "product": transcriptProduct, "revision": "@transcript", "userAgent": transcriptAgent, "jsVersion": "15.4"})
	case "Target.getTargets":
		field = transcriptResult(map[string]any{"targetInfos": []any{}})
	case "Target.attachToBrowserTarget":
		field = transcriptResult(map[string]any{"sessionId": "TRANSCRIPT-LOBBY-" + transcriptID(4)})
	}
	c.write.Lock()
	defer c.write.Unlock()
	_ = c.ws.Write(ctx, websocket.MessageText, []byte(transcriptReply(m, field)))
}

func transcriptReply(m transcriptMessage, field string) string {
	if m.SessionID != "" {
		return fmt.Sprintf(`{"id":%d,"sessionId":%q,%s}`, *m.ID, m.SessionID, field)
	}
	return fmt.Sprintf(`{"id":%d,%s}`, *m.ID, field)
}

func transcriptResult(v any) string {
	data, _ := json.Marshal(v)
	return `"result":` + string(data)
}

func transcriptEvent(session, method string, params any) string {
	m := map[string]any{"method": method, "params": params}
	if session != "" {
		m["sessionId"] = session
	}
	data, _ := json.Marshal(m)
	return string(data)
}

func (rp *transcriptReplay) recordLocked(raw string) {
	if rp.ctl == nil {
		return
	}
	rp.ctl.send(rp.b.ctx, map[string]any{"type": "wire", "message": json.RawMessage(raw)})
}

func (rp *transcriptReplay) writeLocked(c *transcriptConn, raws ...string) {
	for _, raw := range raws {
		rp.recordLocked(raw)
		c.write.Lock()
		err := c.ws.Write(rp.b.ctx, websocket.MessageText, []byte(raw))
		c.write.Unlock()
		if err != nil {
			return
		}
	}
}

func (rp *transcriptReplay) command(c *transcriptConn, m transcriptMessage, data []byte) {
	rp.mu.Lock()
	defer rp.mu.Unlock()
	if rp.main == nil && !c.private && m.Method != "Browser.getVersion" {
		rp.main = c
		rp.b.mu.Lock()
		if rp.b.pending == rp {
			rp.b.pending = nil
		}
		rp.b.mu.Unlock()
	}
	rp.recordLocked(string(data))
	if *m.ID >= scopeGuardIDs {
		rp.guard++
	}
	if len(rp.commands) < 400 {
		who := "client"
		if *m.ID >= scopeGuardIDs {
			who = "guard"
		}
		session := m.SessionID
		if session == "" {
			session = "root"
		}
		rp.commands = append(rp.commands, who+" "+m.Method+" on "+rp.sessionNameLocked(session))
	}
	events, field := rp.answerLocked(c, m)
	if rp.lagTreeLocked(m) {
		rp.lagged = true
		reply := transcriptReply(m, field)
		rp.writeLocked(c, events...)
		c.write.Lock()
		_ = c.ws.Write(rp.b.ctx, websocket.MessageText, []byte(reply))
		c.write.Unlock()
		rp.deferred = append(rp.deferred, reply)
		return
	}
	rp.writeLocked(c, append(events, transcriptReply(m, field))...)
}

func (rp *transcriptReplay) lagTreeLocked(m transcriptMessage) bool {
	return rp.b.lagTree && !rp.lagged && rp.side != "control" && m.Method == "Page.getResourceTree" && *m.ID < scopeGuardIDs && m.SessionID != "" && m.SessionID == rp.public
}

func (rp *transcriptReplay) flushDeferred() {
	rp.mu.Lock()
	defer rp.mu.Unlock()
	for _, raw := range rp.deferred {
		rp.recordLocked(raw)
	}
	rp.deferred = nil
}

func (rp *transcriptReplay) sessionNameLocked(id string) string {
	switch id {
	case rp.public:
		return "public"
	case rp.private:
		return "private"
	case rp.popup:
		return "popup"
	case "root":
		return "root"
	}
	for _, c := range rp.conns {
		if t, ok := c.sessions[id]; ok {
			if t == rp.browser {
				return "browser-session"
			}
			return "session:" + t
		}
	}
	return "unknown"
}

func (rp *transcriptReplay) infoLocked(id string) (map[string]any, bool) {
	t := rp.targets[id]
	if t == nil {
		return nil, false
	}
	attached := false
	for _, conn := range rp.conns {
		for _, target := range conn.sessions {
			if target == id {
				attached = true
			}
		}
	}
	info := map[string]any{"targetId": t.id, "type": t.typ, "title": t.title, "url": t.url, "attached": attached, "canAccessOpener": false}
	if t.opener != "" {
		info["openerId"] = t.opener
	}
	if t.typ == "page" {
		info["browserContextId"] = "TRANSCRIPTCONTEXT"
	}
	return info, true
}

func (rp *transcriptReplay) mintLocked(c *transcriptConn, target string) string {
	rp.minted++
	sid := fmt.Sprintf("%s-S%d", rp.id, rp.minted)
	c.sessions[sid] = target
	return sid
}

func (rp *transcriptReplay) treeLocked(t *transcriptTarget, resources bool) any {
	if len(t.staged) > 0 {
		var staged map[string]any
		if json.Unmarshal(t.staged, &staged) == nil {
			if tree, ok := staged["frameTree"].(map[string]any); ok {
				if !resources {
					tree = transcriptStripResources(tree)
				}
				return map[string]any{"frameTree": tree}
			}
		}
	}
	node := map[string]any{"frame": t.root}
	if resources {
		node["resources"] = []any{}
	}
	var kids []any
	for _, f := range t.children {
		child := map[string]any{"frame": f}
		if resources {
			child["resources"] = []any{}
		}
		kids = append(kids, child)
	}
	if len(kids) > 0 {
		node["childFrames"] = kids
	}
	return map[string]any{"frameTree": node}
}

func transcriptStripResources(tree map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range tree {
		switch k {
		case "resources":
		case "childFrames":
			kids, _ := v.([]any)
			var next []any
			for _, kid := range kids {
				if m, ok := kid.(map[string]any); ok {
					next = append(next, transcriptStripResources(m))
				}
			}
			out[k] = next
		default:
			out[k] = v
		}
	}
	return out
}

func (rp *transcriptReplay) answerLocked(c *transcriptConn, m transcriptMessage) ([]string, string) {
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
			return nil, `"error":{"code":-32001,"message":"Session with given id not found."}`
		}
	}
	t := rp.targets[target]
	domain, _, _ := strings.Cut(m.Method, ".")
	if (t == nil || t.typ != "page") && (domain == "Page" || domain == "DOM") {
		return nil, fmt.Sprintf(`"error":{"code":-32601,"message":"'%s' wasn't found"}`, m.Method)
	}
	switch m.Method {
	case "Browser.getVersion":
		return nil, transcriptResult(map[string]any{"protocolVersion": "1.3", "product": transcriptProduct, "revision": "@transcript", "userAgent": transcriptAgent, "jsVersion": "15.4"})
	case "Target.getTargetInfo":
		id := p.TargetID
		if id == "" {
			id = target
		}
		if id == "" {
			id = rp.browser
		}
		info, ok := rp.infoLocked(id)
		if !ok {
			return nil, `"error":{"code":-32602,"message":"No target with given id found"}`
		}
		return nil, transcriptResult(map[string]any{"targetInfo": info})
	case "Target.setDiscoverTargets":
		var events []string
		if p.Discover {
			for _, id := range rp.order {
				info, _ := rp.infoLocked(id)
				events = append(events, transcriptEvent(m.SessionID, "Target.targetCreated", map[string]any{"targetInfo": info}))
			}
		}
		return events, `"result":{}`
	case "Target.attachToBrowserTarget":
		sid := rp.mintLocked(c, rp.browser)
		info, _ := rp.infoLocked(rp.browser)
		return []string{transcriptEvent(m.SessionID, "Target.attachedToTarget", map[string]any{"sessionId": sid, "targetInfo": info, "waitingForDebugger": false})}, transcriptResult(map[string]any{"sessionId": sid})
	case "Target.attachToTarget":
		if _, ok := rp.targets[p.TargetID]; !ok {
			return nil, `"error":{"code":-32602,"message":"No target with given id found"}`
		}
		sid := rp.mintLocked(c, p.TargetID)
		if p.TargetID == rp.page {
			switch {
			case c.private || *m.ID >= scopeGuardIDs && m.SessionID != "":
				if rp.private == "" {
					rp.private = sid
				}
			case *m.ID < scopeGuardIDs && rp.public == "":
				rp.public = sid
			}
		}
		info, _ := rp.infoLocked(p.TargetID)
		return []string{transcriptEvent(m.SessionID, "Target.attachedToTarget", map[string]any{"sessionId": sid, "targetInfo": info, "waitingForDebugger": false})}, transcriptResult(map[string]any{"sessionId": sid})
	case "Target.detachFromTarget":
		id, ok := c.sessions[p.SessionID]
		if !ok {
			return nil, `"error":{"code":-32602,"message":"No session with given id"}`
		}
		delete(c.sessions, p.SessionID)
		return []string{transcriptEvent(m.SessionID, "Target.detachedFromTarget", map[string]any{"sessionId": p.SessionID, "targetId": id})}, `"result":{}`
	case "Target.getBrowserContexts":
		return nil, transcriptResult(map[string]any{"browserContextIds": []string{}})
	case "Page.getFrameTree":
		return nil, transcriptResult(rp.treeLocked(t, false))
	case "Page.getResourceTree":
		return nil, transcriptResult(rp.treeLocked(t, true))
	case "Page.getNavigationHistory":
		return nil, transcriptResult(map[string]any{"currentIndex": 0, "entries": []any{map[string]any{"id": 1, "url": t.url, "userTypedURL": t.url, "title": t.title, "transitionType": "typed"}}})
	case "Page.enable":
		c.enabled[m.SessionID+" Page"] = true
	case "Runtime.enable":
		c.enabled[m.SessionID+" Runtime"] = true
		if t != nil && t.typ == "page" && t.root != nil {
			origin, _ := t.root["securityOrigin"].(string)
			loader, _ := t.root["loaderId"].(string)
			ctx := map[string]any{"id": 1, "uniqueId": t.id + "-default-" + loader, "origin": origin, "name": "", "auxData": map[string]any{"isDefault": true, "type": "default", "frameId": t.root["id"]}}
			return []string{transcriptEvent(m.SessionID, "Runtime.executionContextCreated", map[string]any{"context": ctx})}, `"result":{}`
		}
	case "Runtime.addBinding":
		var b struct {
			ExecutionContextID int64  `json:"executionContextId"`
			Name               string `json:"name"`
		}
		if json.Unmarshal(m.Params, &b) == nil && b.ExecutionContextID != 0 {
			if unique := rp.contexts[target][b.ExecutionContextID]; unique != "" {
				if rp.bindings[unique] == nil {
					rp.bindings[unique] = map[string]bool{}
				}
				rp.bindings[unique][b.Name] = true
			}
		}
	case "Runtime.evaluate":
		var e struct {
			UniqueContextID string `json:"uniqueContextId"`
			Expression      string `json:"expression"`
		}
		if json.Unmarshal(m.Params, &e) == nil && e.UniqueContextID != "" {
			if v, ok := rp.checkLocked(e.UniqueContextID, e.Expression); ok {
				return nil, transcriptResult(map[string]any{"result": map[string]any{"type": "boolean", "value": v}})
			}
		}
	case transcriptDrain:
		if *m.ID < scopeGuardIDs && m.SessionID != "" && m.SessionID == rp.public {
			rp.drains = append(rp.drains, rp.guard)
		}
	case "Target.getTargets":
		if *m.ID < scopeGuardIDs && m.SessionID == "" && rp.public != "" {
			rp.drains = append(rp.drains, rp.guard)
		}
		var infos []any
		for _, id := range rp.order {
			info, _ := rp.infoLocked(id)
			infos = append(infos, info)
		}
		return nil, transcriptResult(map[string]any{"targetInfos": infos})
	default:
		if rp.unhandled == nil {
			rp.unhandled = map[string]int{}
		}
		rp.unhandled[m.Method]++
	}
	return nil, `"result":{}`
}

func (rp *transcriptReplay) observeLocked(m map[string]any, session string) {
	method, _ := m["method"].(string)
	params, _ := m["params"].(map[string]any)
	switch method {
	case "Target.targetCreated", "Target.attachedToTarget":
		info, _ := params["targetInfo"].(map[string]any)
		id, _ := info["targetId"].(string)
		if id == "" {
			return
		}
		if rp.targets[id] == nil {
			typ, _ := info["type"].(string)
			u, _ := info["url"].(string)
			title, _ := info["title"].(string)
			opener, _ := info["openerId"].(string)
			root := map[string]any{"id": id, "loaderId": id + "-loader", "url": u, "securityOrigin": transcriptOrigin(u), "mimeType": "text/html"}
			rp.targets[id] = &transcriptTarget{id: id, typ: typ, url: u, title: title, opener: opener, root: root}
			rp.order = append(rp.order, id)
		}
		if sid, _ := params["sessionId"].(string); method == "Target.attachedToTarget" && sid != "" && rp.main != nil {
			rp.main.sessions[sid] = id
		}
	case "Runtime.executionContextCreated":
		ctx, _ := params["context"].(map[string]any)
		id, _ := ctx["id"].(float64)
		unique, _ := ctx["uniqueId"].(string)
		target := rp.targetOfLocked(session)
		if id != 0 && unique != "" && target != "" {
			if rp.contexts[target] == nil {
				rp.contexts[target] = map[int64]string{}
			}
			rp.contexts[target][int64(id)] = unique
		}
	case "Page.frameNavigated":
		frame, _ := params["frame"].(map[string]any)
		t := rp.targets[rp.targetOfLocked(session)]
		if t == nil || frame == nil {
			return
		}
		if parent, _ := frame["parentId"].(string); parent == "" {
			t.root = frame
			t.children = nil
			if u, _ := frame["url"].(string); u != "" {
				t.url = u
			}
			return
		}
		for i, f := range t.children {
			if f["id"] == frame["id"] {
				t.children[i] = frame
				return
			}
		}
		t.children = append(t.children, frame)
	}
}

func (rp *transcriptReplay) checkLocked(unique, expr string) (bool, bool) {
	value := false
	for _, part := range strings.Split(expr, " || ") {
		var name string
		var want bool
		switch {
		case strings.HasPrefix(part, "!(") && strings.HasSuffix(part, " in this)"):
			name = strings.TrimSuffix(strings.TrimPrefix(part, "!("), " in this)")
		case strings.HasPrefix(part, "typeof this[") && strings.HasSuffix(part, "] === 'function'"):
			name, want = strings.TrimSuffix(strings.TrimPrefix(part, "typeof this["), "] === 'function'"), true
		default:
			return false, false
		}
		var key string
		if json.Unmarshal([]byte(name), &key) != nil {
			return false, false
		}
		if rp.bindings[unique][key] == want {
			value = true
		}
	}
	return value, true
}

func transcriptOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "://"
	}
	return u.Scheme + "://" + u.Host
}

func (rp *transcriptReplay) targetOfLocked(session string) string {
	for _, c := range rp.conns {
		if t, ok := c.sessions[session]; ok {
			return t
		}
	}
	return ""
}

func (rp *transcriptReplay) connForLocked(session string) *transcriptConn {
	if session != "" {
		for _, c := range rp.conns {
			if _, ok := c.sessions[session]; ok {
				return c
			}
		}
	}
	return rp.main
}

func (rp *transcriptReplay) emit(raw json.RawMessage) error {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return err
	}
	session, _ := m["sessionId"].(string)
	rp.mu.Lock()
	defer rp.mu.Unlock()
	c := rp.connForLocked(session)
	if c == nil {
		return fmt.Errorf("no backend connection for the replay")
	}
	rp.observeLocked(m, session)
	out, _ := json.Marshal(m)
	rp.writeLocked(c, string(out))
	rp.mirrorLocked(m, session)
	return nil
}

func (rp *transcriptReplay) mirrorLocked(m map[string]any, session string) {
	method, _ := m["method"].(string)
	domain, _, _ := strings.Cut(method, ".")
	if session == "" || session != rp.public || domain != "Page" && !strings.HasPrefix(method, "Runtime.executionContext") {
		return
	}
	target := rp.targetOfLocked(session)
	for _, c := range rp.conns {
		for sid, t := range c.sessions {
			if sid == session || t != target || !c.enabled[sid+" "+domain] {
				continue
			}
			copied := map[string]any{}
			for k, v := range m {
				copied[k] = v
			}
			copied["sessionId"] = sid
			out, _ := json.Marshal(copied)
			rp.writeLocked(c, string(out))
		}
	}
}

func (rp *transcriptReplay) commit() error {
	rp.mu.Lock()
	defer rp.mu.Unlock()
	t := rp.targets[rp.page]
	if t == nil || len(t.staged) == 0 || rp.public == "" {
		return fmt.Errorf("nothing staged")
	}
	var staged struct {
		FrameTree struct {
			Frame map[string]any `json:"frame"`
		} `json:"frameTree"`
	}
	if json.Unmarshal(t.staged, &staged) != nil || staged.FrameTree.Frame == nil {
		return fmt.Errorf("staged tree has no root")
	}
	c := rp.connForLocked(rp.public)
	raw := transcriptEvent(rp.public, "Page.frameNavigated", map[string]any{"frame": staged.FrameTree.Frame, "type": "Navigation"})
	rp.writeLocked(c, raw)
	return nil
}

func (ctl *transcriptControl) send(ctx context.Context, v any) {
	data, _ := json.Marshal(v)
	ctl.write.Lock()
	defer ctl.write.Unlock()
	_ = ctl.ws.Write(ctx, websocket.MessageText, data)
}

func (b *transcriptBackend) open(ctl *transcriptControl, name, side string, seed json.RawMessage) (*transcriptReplay, error) {
	var s struct {
		FrameTree struct {
			Frame map[string]any `json:"frame"`
		} `json:"frameTree"`
	}
	if err := json.Unmarshal(seed, &s); err != nil || s.FrameTree.Frame == nil {
		return nil, fmt.Errorf("the seed has no root frame")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.next++
	id := fmt.Sprintf("TRANSCRIPT%d", b.next)
	page, _ := s.FrameTree.Frame["id"].(string)
	if page == "" {
		return nil, fmt.Errorf("the seed root has no id")
	}
	if _, taken := b.replays[id]; taken {
		return nil, fmt.Errorf("replay %s is open", id)
	}
	browser := transcriptID(16)
	root := map[string]any{}
	for k, v := range s.FrameTree.Frame {
		root[k] = v
	}
	u, _ := root["url"].(string)
	if _, ok := root["securityOrigin"]; !ok {
		root["securityOrigin"] = transcriptOrigin(u)
	}
	rp := &transcriptReplay{b: b, id: id, name: name, side: side, ctl: ctl, targets: map[string]*transcriptTarget{}, page: page, browser: browser, contexts: map[string]map[int64]string{}, bindings: map[string]map[string]bool{}}
	rp.targets[browser] = &transcriptTarget{id: browser, typ: "browser"}
	rp.targets[page] = &transcriptTarget{id: page, typ: "page", url: u, title: "transcript", root: root}
	rp.order = []string{browser, page}
	rp.unknown = id + "-UNKNOWN-" + transcriptID(4)
	rp.popup = id + "-POPUP-" + transcriptID(4)
	b.replays[id] = rp
	if side != "control" {
		b.pending = rp
	}
	return rp, nil
}

func (b *transcriptBackend) serveControl(w http.ResponseWriter, r *http.Request) {
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer func() { _ = ws.CloseNow() }()
	ws.SetReadLimit(-1)
	ctl := &transcriptControl{ws: ws}
	var rp *transcriptReplay
	defer func() {
		if rp != nil {
			b.close(rp)
		}
	}()
	for {
		_, data, err := ws.Read(b.ctx)
		if err != nil {
			return
		}
		var m struct {
			Type    string          `json:"type"`
			Ref     int             `json:"ref"`
			Name    string          `json:"name"`
			Side    string          `json:"side"`
			Seed    json.RawMessage `json:"seed"`
			Message json.RawMessage `json:"message"`
			Result  json.RawMessage `json:"result"`
		}
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		if rp != nil {
			rp.flushDeferred()
		}
		reply := map[string]any{"type": "reply", "ref": m.Ref, "ok": true}
		fail := func(err error) {
			reply["ok"] = false
			reply["error"] = err.Error()
		}
		switch {
		case m.Type == "open" && rp == nil:
			next, err := b.open(ctl, m.Name, m.Side, m.Seed)
			if err != nil {
				fail(err)
				break
			}
			rp = next
			reply["replay"] = rp.id
			reply["targetId"] = rp.page
			reply["unknownSessionId"] = rp.unknown
			reply["popupSessionId"] = rp.popup
			reply["ws"] = "ws" + strings.TrimPrefix(b.srv.URL, "http") + "/devtools/browser/" + rp.id
		case rp == nil:
			fail(fmt.Errorf("no replay is open"))
		case m.Type == "sessions":
			rp.mu.Lock()
			reply["sessionId"] = rp.public
			reply["privateSessionId"] = rp.private
			reply["bound"] = rp.main != nil
			rp.mu.Unlock()
		case m.Type == "emit":
			if err := rp.emit(m.Message); err != nil {
				fail(err)
			}
		case m.Type == "sync":
		case m.Type == "drains":
			rp.mu.Lock()
			reply["drains"] = append([]int{}, rp.drains...)
			rp.mu.Unlock()
		case m.Type == "stage":
			rp.mu.Lock()
			if t := rp.targets[rp.page]; t != nil {
				t.staged = append(json.RawMessage{}, m.Result...)
			}
			rp.mu.Unlock()
		case m.Type == "commit":
			if err := rp.commit(); err != nil {
				fail(err)
			}
		case m.Type == "report":
			rp.mu.Lock()
			reply["commands"] = append([]string{}, rp.commands...)
			reply["unhandled"] = rp.unhandled
			rp.mu.Unlock()
		case m.Type == "close":
			b.close(rp)
		default:
			fail(fmt.Errorf("unknown request %q", m.Type))
		}
		ctl.send(b.ctx, reply)
	}
}

func (b *transcriptBackend) close(rp *transcriptReplay) {
	b.mu.Lock()
	if b.pending == rp {
		b.pending = nil
	}
	delete(b.replays, rp.id)
	b.mu.Unlock()
	rp.mu.Lock()
	if rp.closed {
		rp.mu.Unlock()
		return
	}
	rp.closed = true
	conns := append([]*transcriptConn{}, rp.conns...)
	rp.ctl = nil
	rp.mu.Unlock()
	for _, c := range conns {
		_ = c.ws.Close(websocket.StatusNormalClosure, "")
	}
}
