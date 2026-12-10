package cdp

import (
	"encoding/json"
	"net/http"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const maxCoverageText = 8192

type coverageOwner struct {
	frame  *consoleFrame
	opened uint64
}

type coverageName struct {
	owner     coverageOwner
	kind, url string
}

type coverageFetch struct {
	name              coverageName
	final             string
	invalid, complete bool
}

type coverageNetwork struct {
	root     coverageOwner
	requests map[string]*coverageFetch
	names    map[coverageName]*coverageFetch
	full     bool
}

func frameOwner(f *consoleFrame) coverageOwner {
	if f == nil {
		return coverageOwner{}
	}
	return coverageOwner{f, f.open.guard}
}

type coverageRequest struct {
	Type, FrameID, LoaderID, RequestID string
	Request                            struct{ URL string }
	Response                           struct {
		URL               string
		Status            int
		FromServiceWorker bool
	}
	RedirectResponse *struct{ URL string }
}

func (p coverageRequest) publicStatus() bool {
	status := p.Response.Status
	return !p.Response.FromServiceWorker && (status >= 200 && status < 300 || status == http.StatusNotModified)
}

func (p coverageRequest) finalResponse(r *coverageFetch, name coverageName) bool {
	return p.publicStatus() && r.name.owner == name.owner && r.name.kind == name.kind && r.final == consoleURL(p.Response.URL)
}

func (g *guard) coverageNetworkLocked(nt *navTarget, m *message) {
	if m.Method != "Network.requestWillBeSent" && m.Method != "Network.responseReceived" {
		return
	}
	var p coverageRequest
	t := g.targets[nt.target]
	if t == nil || nt.failed || nt.session != m.SessionID || g.navTargets[t.id] != nt {
		return
	}
	if json.Unmarshal(m.Params, &p) != nil {
		clear(t.inlineDocs)
		return
	}
	g.observeInlineRequestLocked(t, nt, m.Method, p)
	if (p.Type != "Script" && p.Type != "Stylesheet") || p.RequestID == "" {
		return
	}
	g.observeCoverageFetchLocked(t, nt, m.Method, p)
}

func (g *guard) observeCoverageFetchLocked(t *target, nt *navTarget, method string, p coverageRequest) {
	f := t.console.frames[p.FrameID]
	if f == nil || p.LoaderID == "" || f.frame.LoaderID != p.LoaderID {
		return
	}
	book := &t.coverage
	root := frameOwner(t.console.frames[t.id])
	if book.requests == nil || root != book.root {
		*book = coverageNetwork{root: root, requests: map[string]*coverageFetch{}, names: map[coverageName]*coverageFetch{}}
	}
	if book.full {
		return
	}
	name := coverageName{frameOwner(f), p.Type, consoleURL(p.Request.URL)}
	r := book.requests[p.RequestID]
	if method == "Network.responseReceived" {
		if r != nil {
			r.complete = p.finalResponse(r, name) && g.ordinaryOwnOrigin(p.Response.URL)
		}
		return
	}
	book.request(name, p, g.ordinaryOwnOrigin(name.url) && !g.worldRequestKnownLocked(nt.target, p.RequestID))
}

func (book *coverageNetwork) request(name coverageName, p coverageRequest, ordinary bool) {
	r := book.requests[p.RequestID]
	if len(book.requests) >= maxWorlds || len(book.names) >= maxWorlds || len(p.RequestID) > maxCoverageText || len(name.url) > maxCoverageText {
		book.full = true
		return
	}
	if r == nil {
		r = &coverageFetch{name: name, invalid: p.RedirectResponse != nil}
		book.requests[p.RequestID] = r
	} else if p.RedirectResponse == nil || r.complete || r.final != consoleURL(p.RedirectResponse.URL) || r.name.owner != name.owner || r.name.kind != name.kind {
		r.invalid = true
	}
	r.final, r.complete = name.url, false
	r.invalid = r.invalid || !ordinary
	if prev, seen := book.names[name]; seen && prev != r {
		book.names[name] = nil
	} else {
		book.names[name] = r
	}
}

type coverageAsset struct {
	owner       coverageOwner
	context     int64
	unique, url string
	name        coverageName
	fetch       *coverageFetch
	inline      *inlineDocument
	published   bool
}

func (g *guard) coverageFrameLocked(session, frame string) *consoleFrame {
	t := g.consoleTargetLocked(session)
	if t == nil || t.console.full {
		return nil
	}
	f := g.consoleFrameLocked(t, frame, false)
	if f == nil || f.frame.LoaderID == "" || !g.coverageDocumentURL(f) || !g.ordinaryOwnOrigin(f.frame.SecurityOrigin) || f.frame.UnreachableURL != "" {
		return nil
	}
	return f
}

func (g *guard) coverageDocumentURL(f *consoleFrame) bool {
	if g.ordinaryOwnOrigin(f.frame.URL) {
		return true
	}
	return protect.Inheriting(f.frame.URL) && f.parent != nil && f.frame.SecurityOrigin == f.parent.frame.SecurityOrigin && g.ordinaryOwnOrigin(f.frame.SecurityOrigin)
}

func (g *guard) fetchedAssetLocked(a *coverageAsset, kind, url string) bool {
	book := &g.targets[a.owner.frame.guard.target].coverage
	a.name = coverageName{a.owner, kind, consoleURL(url)}
	a.fetch = book.names[a.name]
	return !book.full && a.fetch != nil && a.fetch.complete && !a.fetch.invalid
}

func (g *guard) rememberAssetLocked(session, key string, a coverageAsset) bool {
	s := g.sessions[session]
	if s == nil {
		return false
	}
	root := frameOwner(g.targets[s.target].console.frames[s.target])
	if s.assets == nil || root != s.assetRoot {
		s.assetRoot = root
		s.assets = map[string]coverageAsset{}
	}
	if len(s.assets) >= maxWorlds || len(key) > maxCoverageText || len(a.url) > maxCoverageText {
		return false
	}
	s.assets[key] = a
	return true
}

func (g *guard) publicAssetLocked(session, key string) (coverageAsset, bool) {
	s := g.sessions[session]
	if s == nil {
		return coverageAsset{}, false
	}
	a, ok := s.assets[key]
	if !ok || g.targets[s.target] == nil || s.assetRoot != frameOwner(g.targets[s.target].console.frames[s.target]) || a.owner != frameOwner(g.coverageFrameLocked(session, a.owner.frame.frame.ID)) {
		return coverageAsset{}, false
	}
	if a.inline != nil && !g.currentInlineLocked(s.target, a.owner, a.inline) {
		return coverageAsset{}, false
	}
	if a.fetch != nil {
		book := &g.targets[s.target].coverage
		if book.full || book.names[a.name] != a.fetch || !a.fetch.complete || a.fetch.invalid || g.taintedLocked(session, a.name.url) {
			return coverageAsset{}, false
		}
	}
	if a.context != 0 {
		shown := g.shown[s.target]
		if shown == nil || shown.full || g.contextHiddenLocked(s.target, a.context) {
			return coverageAsset{}, false
		}
		c := shown.contexts[a.context]
		if c == nil || !c.defaultWorld || c.frame != a.owner.frame.frame.ID || c.unique != a.unique {
			return coverageAsset{}, false
		}
	}
	return a, true
}

func (g *guard) forgetAssetLocked(session, key string) {
	g.cancelSheetProbeLocked(requestKey{session, key})
	if s := g.sessions[session]; s != nil {
		delete(s.assets, key)
	}
}

func (g *guard) styleSheetEvent(m *message, data []byte) browserVerdict {
	v := g.projectStyleSheetLocked(m, data)
	if v.forward == nil && len(v.send) == 0 {
		g.holdRecoverySignalLocked(m, data)
	}
	return v
}

type coverageSheetHeader struct {
	StyleSheetID, FrameID, Origin string
	SourceURL                     *string
	OwnerNode                     int64
	IsConstructed, HasSourceURL   bool
	IsInline                      *bool
}

func (h coverageSheetHeader) needsOwner() bool {
	return h.IsInline != nil && !*h.IsInline && !h.HasSourceURL && h.SourceURL != nil && *h.SourceURL == "" && !h.IsConstructed && h.OwnerNode > 0 && h.Origin == "regular"
}

func (g *guard) projectStyleSheetLocked(m *message, data []byte) browserVerdict {
	var p struct{ Header coverageSheetHeader }
	if json.Unmarshal(m.Params, &p) != nil {
		return browserVerdict{}
	}
	h := p.Header
	key := "sheet:" + h.StyleSheetID
	g.forgetAssetLocked(m.SessionID, key)
	f := g.coverageFrameLocked(m.SessionID, h.FrameID)
	if f == nil || h.StyleSheetID == "" || h.Origin != "regular" || h.IsInline == nil || h.SourceURL == nil || g.assetURLLocked(m.SessionID, *h.SourceURL) {
		return browserVerdict{}
	}
	a := coverageAsset{owner: frameOwner(f), url: *h.SourceURL}
	if h.needsOwner() {
		return g.describeStyleOwnerLocked(requestKey{m.SessionID, key}, a, h.OwnerNode, data)
	}
	if !*h.IsInline && (h.HasSourceURL || !g.fetchedAssetLocked(&a, "Stylesheet", *h.SourceURL)) {
		return browserVerdict{}
	}
	if !g.rememberAssetLocked(m.SessionID, key, a) {
		return browserVerdict{}
	}
	return browserVerdict{forward: data}
}

func (g *guard) sheetIdentityEvent(m *message, data []byte) browserVerdict {
	var p struct{ StyleSheetID string }
	if json.Unmarshal(m.Params, &p) != nil {
		return browserVerdict{}
	}
	key := "sheet:" + p.StyleSheetID
	_, public := g.publicAssetLocked(m.SessionID, key)
	if m.Method == "CSS.styleSheetRemoved" {
		g.forgetAssetLocked(m.SessionID, key)
	}
	if !public {
		return browserVerdict{}
	}
	return browserVerdict{forward: data}
}

func (g *guard) noteCoverageContextLocked(target string, c execContext) {
	t := g.targets[target]
	if t == nil || !c.AuxData.IsDefault || c.UniqueID == "" || !g.ordinaryOwnOrigin(c.Origin) {
		return
	}
	ctx := g.shown[target].contexts[c.ID]
	f := t.console.frames[c.AuxData.FrameID]
	if ctx != nil && ctx.unique == c.UniqueID && ctx.coverageOwner.frame == nil && f != nil && !f.navigating && c.Origin == f.frame.SecurityOrigin {
		ctx.coverageOwner = frameOwner(f)
	}
}

func (g *guard) coverageEventCurrentLocked(session, method string, p map[string]any) bool {
	if method != "CSS.styleSheetAdded" {
		return true
	}
	h, _ := p["header"].(map[string]any)
	id, _ := h["styleSheetId"].(string)
	_, ok := g.publicAssetLocked(session, "sheet:"+id)
	return ok
}

type sheetRead struct {
	key   string
	asset coverageAsset
}

func (g *guard) noteSheetReadLocked(c *command) {
	s := g.sessions[c.session]
	if s == nil {
		return
	}
	key := "sheet:" + c.str("styleSheetId")
	a, ok := g.publicAssetLocked(c.session, key)
	if !ok {
		return
	}
	if s.sheetReads == nil {
		s.sheetReads = map[int64]sheetRead{}
	}
	s.sheetReads[c.id] = sheetRead{key, a}
}

type parsedScript struct {
	ScriptID          string `json:"scriptId"`
	Context           int64  `json:"executionContextId"`
	URL, EmbedderName *string
	DebugSymbols      []struct{ ExternalURL string }
}

func (g *guard) placeScriptLocked(session string, p parsedScript) bool {
	key := "script:" + p.ScriptID
	g.forgetAssetLocked(session, key)
	t := g.consoleTargetLocked(session)
	if t == nil || p.URL == nil || p.EmbedderName == nil || p.Context <= 0 || p.ScriptID == "" || g.assetURLLocked(session, *p.URL) || g.contextHiddenLocked(t.id, p.Context) {
		return false
	}
	shown := g.shown[t.id]
	if shown == nil || shown.full {
		return false
	}
	c := shown.contexts[p.Context]
	if c == nil || !c.defaultWorld || c.unique == "" {
		return false
	}
	f := g.coverageFrameLocked(session, c.frame)
	if f == nil || c.coverageOwner != frameOwner(f) {
		return false
	}
	for _, symbol := range p.DebugSymbols {
		if symbol.ExternalURL != "" && !g.ordinaryOwnOrigin(symbol.ExternalURL) {
			return false
		}
	}
	a := coverageAsset{owner: frameOwner(f), context: p.Context, unique: c.unique, url: *p.URL}
	if *p.EmbedderName != "" && !g.placeNamedScriptLocked(session, t, &a, *p.EmbedderName) {
		return false
	}
	return g.rememberAssetLocked(session, key, a)
}

func (g *guard) coverageRowsLocked(session string, scripts bool, list []any) []any {
	cache := map[string]coverageAsset{}
	kept := make([]any, 0, len(list))
	for _, row := range list {
		r, _ := row.(map[string]any)
		key := "styleSheetId"
		if scripts {
			key = "scriptId"
		}
		id, _ := r[key].(string)
		a, seen := cache[id]
		if !seen {
			a, _ = g.publicAssetLocked(session, assetKinds[key]+id)
			if len(cache) < maxWorlds {
				cache[id] = a
			}
		}
		if a.owner.frame == nil || scripts && (!a.published || a.url == "" || r["url"] != a.url || g.o.URL(a.url)) {
			continue
		}
		kept = append(kept, row)
	}
	return kept
}

var coverageKeys = map[callKind]string{kindScriptCoverage: "result", kindCSSDelta: "coverage", kindRuleUsage: "ruleUsage"}

func (g *guard) coverageReplyLocked(m *message, key string) browserVerdict {
	p, ok := decodeObject(m.Result)
	if !ok {
		return browserVerdict{forward: refusal(*m.ID, m.SessionID, refusedBody)}
	}
	list, _ := p[key].([]any)
	p[key] = g.coverageRowsLocked(m.SessionID, key == "result", list)
	m.Result = encode(p)
	return browserVerdict{forward: encode(m)}
}

func (g *guard) coverageDeltaEvent(m *message, _ []byte) browserVerdict {
	p, ok := decodeObject(m.Params)
	if !ok {
		return browserVerdict{}
	}
	list, _ := p["result"].([]any)
	p["result"] = g.coverageRowsLocked(m.SessionID, true, list)
	m.Params = encode(p)
	return browserVerdict{forward: encode(m)}
}
