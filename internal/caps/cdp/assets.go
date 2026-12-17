package cdp

import (
	"encoding/json"
	"strings"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const (
	maxAssets     = 65536
	maxChain      = 32
	maxSheetDepth = 64
)

var assetKinds = map[string]string{"styleSheetId": "sheet:", "scriptId": "script:"}

type assetSet struct {
	keys map[string]bool
	full bool
}

func (s *assetSet) has(k string) bool {
	return s != nil && (s.full || s.keys[k])
}

func (s *assetSet) surely(k string) bool {
	return s != nil && !s.full && s.keys[k]
}

func addAsset(m map[string]*assetSet, owner, k string) {
	s := m[owner]
	if s == nil {
		s = &assetSet{keys: map[string]bool{}}
		m[owner] = s
	}
	if !s.keys[k] && len(s.keys) >= maxAssets {
		s.full = true
		return
	}
	s.keys[k] = true
}

func (g *guard) chainLocked(k requestKey, p map[string]any) {
	req, _ := p["request"].(map[string]any)
	u, _ := req["url"].(string)
	chain := g.navChains[k]
	if _, redirect := p["redirectResponse"]; !redirect {
		chain = nil
	}
	chain = append(chain, u)
	if len(chain) > maxChain {
		chain = chain[len(chain)-maxChain:]
	}
	g.navChains[k] = chain
	into := g.clean
	protected, sheetWithheld := false, false
	for _, c := range chain {
		if g.o.Loaded(c) {
			into = g.tainted
			protected = true
			sheetWithheld = sheetWithheld || !g.o.SheetOrigin(c)
		}
	}
	for _, t := range chain {
		if canon, ok := protect.Canonical(t); ok {
			addAsset(into, k.session, canon)
			if protected {
				addAsset(g.knownRedirects, "", canon)
			}
			if sheetWithheld {
				addAsset(g.sheetTainted, k.session, canon)
			}
		}
	}
}

func (g *guard) taintedLocked(session, u string) bool {
	canon, ok := protect.Canonical(u)
	return !ok || g.tainted[g.worldTargetLocked(session)].has(canon)
}

func (g *guard) knownRedirectLocked(u string) bool {
	canon, ok := protect.Canonical(u)
	if !ok {
		return true
	}
	return g.knownRedirects[""].has(canon)
}

func (g *guard) assetURLLocked(session, u string) bool {
	return u != "" && (g.o.Loaded(u) || g.taintedLocked(session, u))
}

func (g *guard) styleSheetEvent(m *message, data []byte) browserVerdict {
	var p struct {
		Header struct {
			StyleSheetID string `json:"styleSheetId"`
			SourceURL    string `json:"sourceURL"`
			FrameID      string `json:"frameId"`
			HasSourceURL any    `json:"hasSourceURL"`
		} `json:"header"`
	}
	_ = json.Unmarshal(m.Params, &p)
	var raw struct {
		Header map[string]any `json:"header"`
	}
	_ = json.Unmarshal(m.Params, &raw)
	key := assetKinds["styleSheetId"] + p.Header.StyleSheetID
	own := p.Header.SourceURL
	if p.Header.HasSourceURL == true {
		own = ""
	}
	asset, redirected := g.assetURLLocked(m.SessionID, own), g.redirectedURLLocked(m.SessionID, own)
	shown := (asset || redirected) && g.sheetShownLocked(m.SessionID, p.Header.FrameID, own)
	g.noteCutSheetLocked(m.SessionID, p.Header.StyleSheetID, shown || asset || g.sheetURLProtected(raw.Header))
	if shown {
		asset, redirected = false, false
	}
	if asset {
		addAsset(g.assets, m.SessionID, key)
	}
	if redirected {
		addAsset(g.redirected, m.SessionID, key)
	}
	if g.redirected[m.SessionID].has(key) {
		return browserVerdict{}
	}
	return browserVerdict{forward: data}
}

func (g *guard) noteCutSheetLocked(session, id string, cut bool) {
	sheets := g.cutSheets[session]
	if !cut {
		delete(sheets, id)
		return
	}
	if sheets == nil {
		sheets = map[string]bool{}
		g.cutSheets[session] = sheets
	}
	if sheets[id] || len(sheets) < maxAssets {
		sheets[id] = true
	}
}

func sheetURLKey(k string) bool {
	return strings.HasSuffix(strings.ToLower(k), "url")
}

func (g *guard) sheetURLProtected(h map[string]any) bool {
	for k, v := range h {
		if u, ok := v.(string); ok && u != "" && sheetURLKey(k) && (g.o.URL(u) || g.o.Loaded(u)) {
			return true
		}
	}
	return false
}

func (g *guard) cutSheetFields(t map[string]any, all bool) bool {
	changed := false
	for k, v := range t {
		u, ok := v.(string)
		if !ok || u == "" || !sheetURLKey(k) || !all && !g.o.URL(u) && !g.o.Loaded(u) {
			continue
		}
		cut := redactURL(u)
		if k == "sourceMapURL" {
			cut = ""
		}
		if cut != u {
			t[k], changed = cut, true
		}
	}
	return changed
}

type sheetNode struct {
	v     any
	sheet string
	depth int
}

func (g *guard) cutSheetURLs(m map[string]any) bool {
	session, _ := m["sessionId"].(string)
	g.mu.Lock()
	defer g.mu.Unlock()
	sheets := g.cutSheets[session]
	changed := false
	stack := []sheetNode{{v: m["params"]}, {v: m["result"]}}
	for len(stack) > 0 {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if n.depth > maxSheetDepth {
			continue
		}
		switch t := n.v.(type) {
		case map[string]any:
			id := n.sheet
			if own, ok := t["styleSheetId"].(string); ok {
				id = own
			}
			if id != "" {
				changed = g.cutSheetFields(t, sheets[id]) || changed
			}
			for _, v := range t {
				stack = append(stack, sheetNode{v, id, n.depth + 1})
			}
		case []any:
			for _, v := range t {
				stack = append(stack, sheetNode{v, n.sheet, n.depth + 1})
			}
		}
	}
	return changed
}

func (g *guard) sheetShownLocked(session, frame, u string) bool {
	canon, ok := protect.Canonical(u)
	target := g.worldTargetLocked(session)
	if !ok || g.sheetTainted[target].has(canon) || g.tainted[target] != nil && g.tainted[target].full || !g.sheetOwnerLocked(session, frame) {
		return false
	}
	return g.o.SheetOrigin(u) || !g.o.URL(u) && !g.o.Loaded(u)
}

func (g *guard) sheetOwnerLocked(session, frame string) bool {
	t := g.sessionTargetLocked(session)
	if t == nil || t.gone || t.typ != "page" && t.typ != "iframe" || t.protected || t.executingProtected || t.contextMark != nil {
		return false
	}
	if g.sessionRefusedLocked(session) || g.targetLoadedLocked(t) || g.o.Loaded(t.url) || g.sealedSessionLocked(session) != nil || g.lockedContentEventsLocked(session) || g.paintLockedLocked(t.id) || g.frameUnderProtectedLocked(t.id) {
		return false
	}
	if frame == t.id {
		return true
	}
	raw, known := g.childFrames[frame]
	return g.frames[t.id][frame] && known && !g.o.Loaded(raw) && !g.failedFrameURLs[frame] && !g.frameUnderProtectedLocked(frame)
}

func (g *guard) sheetIdentityEvent(m *message, data []byte) browserVerdict {
	var p struct {
		StyleSheetID string `json:"styleSheetId"`
	}
	_ = json.Unmarshal(m.Params, &p)
	if g.redirected[m.SessionID].has(assetKinds["styleSheetId"] + p.StyleSheetID) {
		return browserVerdict{}
	}
	return browserVerdict{forward: data}
}

func (g *guard) unseenWorkerScriptLocked(session, u string) bool {
	t := g.sessionTargetLocked(session)
	if t == nil || !workerTypes[t.typ] || u == "" {
		return false
	}
	canon, ok := protect.Canonical(u)
	if main, _ := protect.Canonical(t.url); ok && canon == main {
		return false
	}
	return !ok || g.tainted[t.id].has(canon) || !g.clean[t.id].surely(canon)
}

func (g *guard) noteScriptLocked(m *message) bool {
	var p struct {
		ScriptID     string `json:"scriptId"`
		URL          string `json:"url"`
		EmbedderName string `json:"embedderName"`
	}
	_ = json.Unmarshal(m.Params, &p)
	key := assetKinds["scriptId"] + p.ScriptID
	redirected := g.redirectedURLLocked(m.SessionID, p.URL) || g.redirectedURLLocked(m.SessionID, p.EmbedderName)
	if redirected {
		addAsset(g.redirected, m.SessionID, key)
	}
	if redirected || g.assetURLLocked(m.SessionID, p.URL) || g.unseenWorkerScriptLocked(m.SessionID, p.URL) {
		addAsset(g.assets, m.SessionID, key)
	}
	return g.redirected[m.SessionID].has(key)
}

func (g *guard) redirectedURLLocked(session, u string) bool {
	if u == "" {
		return false
	}
	canon, ok := protect.Canonical(u)
	return ok && (g.o.URL(u) || g.tainted[g.worldTargetLocked(session)].has(canon))
}

func (g *guard) resourceRule(c *command) string {
	u := c.str("url")
	if protect.Unparseable(u) {
		return refusedParse
	}
	if g.taintedLocked(c.session, u) {
		return refusedBody
	}
	return ""
}

var keptRuleKeys = map[string]bool{"styleSheetId": true, "origin": true}

func (g *guard) scrubAssets(m map[string]any) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	session, _ := m["sessionId"].(string)
	set := g.assets[session]
	if set == nil && g.redirected[session] == nil && g.tainted[g.worldTargetLocked(session)] == nil {
		return false
	}
	changed := false
	stack := []any{m["params"], m["result"]}
	for len(stack) > 0 {
		v := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		switch t := v.(type) {
		case map[string]any:
			if id, ok := t["styleSheetId"].(string); ok && set.has(assetKinds["styleSheetId"]+id) {
				changed = stripRule(t) || changed
				continue
			}
			cut, more := g.usageMapLocked(session, t)
			changed = cut || changed
			stack = append(stack, more...)
		case []any:
			stack = append(stack, t...)
		}
	}
	return changed
}

func stripRule(t map[string]any) bool {
	changed := false
	for k := range t {
		if !keptRuleKeys[k] {
			delete(t, k)
			changed = true
		}
	}
	return changed
}

func (g *guard) usageMapLocked(session string, t map[string]any) (bool, []any) {
	changed := false
	more := make([]any, 0, len(t))
	for k, val := range t {
		if list, ok := val.([]any); ok && usageList(k, list) {
			if kept := g.usageRowsLocked(session, list); len(kept) != len(list) {
				t[k], val, changed = kept, kept, true
			}
		}
		more = append(more, val)
	}
	return changed, more
}

func usageList(k string, list []any) bool {
	if coverageList(list) {
		return true
	}
	if k != "coverage" && k != "ruleUsage" {
		return false
	}
	for _, item := range list {
		if r, _ := item.(map[string]any); r != nil && r["styleSheetId"] != nil {
			return true
		}
	}
	return false
}

func (g *guard) usageRowsLocked(session string, list []any) []any {
	set := g.redirected[session]
	kept := make([]any, 0, len(list))
	for _, item := range list {
		r, _ := item.(map[string]any)
		script, isScript := r["scriptId"].(string)
		sheet, isSheet := r["styleSheetId"].(string)
		u, _ := r["url"].(string)
		switch {
		case isScript && (set.has(assetKinds["scriptId"]+script) || g.redirectedURLLocked(session, u)):
		case isSheet && set.has(assetKinds["styleSheetId"]+sheet):
		default:
			kept = append(kept, item)
		}
	}
	return kept
}
