package cdp

import (
	"encoding/json"
	"strconv"

	"github.com/ai-ecoverse/slicc-browsers/engine"
	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

type scriptReceipt struct {
	owner         coverageOwner
	context       *worldCtx
	id            int64
	url, embedder string
	fetch         *coverageFetch
	inline        *inlineDocument
}

func (g *guard) noteScriptContextLocked(target, sid string, c execContext) {
	nt := g.navSessions[sid]
	t := g.targets[target]
	if t == nil || nt == nil || nt != g.navTargets[target] || c.ID <= 0 || !c.AuxData.IsDefault || c.UniqueID == "" || !g.ordinaryOwnOrigin(c.Origin) {
		return
	}
	ctx := g.shown[target].contexts[c.ID]
	f := t.console.frames[c.AuxData.FrameID]
	if ctx != nil && ctx.unique == c.UniqueID && ctx.scriptOwner.frame == nil && f != nil && !f.navigating && c.Origin == f.frame.SecurityOrigin {
		ctx.scriptOwner = frameOwner(f)
	}
}

func (g *guard) currentScriptLocked(s *debuggerState, id string, a *scriptReceipt) bool {
	if s == nil || a == nil || s.full || g.debuggerAdmissionLocked(&command{session: s.owner}) != "" {
		return false
	}
	t := g.consoleTargetLocked(s.owner)
	if t == nil || t.console.full || s.generation != t.documentRevision || g.shown[t.id] == nil || g.shown[t.id].full || g.contextHiddenLocked(t.id, a.id) {
		return false
	}
	c := g.shown[t.id].contexts[a.id]
	if c != a.context || !c.defaultWorld || c.scriptOwner != a.owner || frameOwner(g.consoleFrameLocked(t, c.frame, false)) != a.owner {
		return false
	}
	if g.assets[s.owner].has("script:"+id) || g.assetURLLocked(s.owner, a.url) || g.assetURLLocked(s.owner, a.embedder) {
		return false
	}
	if a.inline != nil {
		return g.currentInlineLocked(t.id, a.owner, a.inline)
	}
	if a.fetch != nil {
		return !t.coverage.full && t.coverage.names[coverageName{a.owner, consoleURL(a.embedder)}] == a.fetch && a.fetch.complete && !a.fetch.invalid && !g.assetURLLocked(s.owner, a.fetch.final)
	}
	return true
}

func (g *guard) scriptPageLocked(t *target) (engine.MeasuredPage, bool) {
	page := engine.MeasuredPage{Revision: strconv.FormatUint(t.documentRevision, 10)}
	root := t.console.frames[t.id]
	if root == nil || root.frame.ParentID != "" || len(t.console.frames) > maxFrameTreeNodes {
		return page, false
	}
	for id := range t.console.frames {
		f := g.consoleFrameLocked(t, id, false)
		if f == nil {
			return page, false
		}
		page.Frames = append(page.Frames, engine.MeasuredFrame{ReadPageFrame: scriptFrame(f).WithOriginRead("")})
		if id == t.id {
			i := len(page.Frames) - 1
			page.Frames[0], page.Frames[i] = page.Frames[i], page.Frames[0]
		}
	}
	return page, true
}

func scriptFrame(f *consoleFrame) engine.PageFrame {
	d := f.frame
	return engine.PageFrame{ID: d.ID, ParentID: d.ParentID, LoaderID: d.LoaderID, URL: d.URL, SecurityOrigin: d.SecurityOrigin, UnreachableURL: d.UnreachableURL}
}

func (g *guard) verifyScriptLocked(s *debuggerState, id string, context int64, url, embedder *string, params json.RawMessage) *scriptReceipt {
	t := g.consoleTargetLocked(s.owner)
	if t == nil || url == nil || embedder == nil || len(*url) > maxCoverageText || len(*embedder) > maxCoverageText || len(id) > maxCoverageText || g.shown[t.id] == nil {
		return nil
	}
	c := g.shown[t.id].contexts[context]
	if c == nil || c.unique == "" || c.scriptOwner.frame == nil {
		return nil
	}
	a := &scriptReceipt{owner: c.scriptOwner, context: c, id: context, url: *url, embedder: *embedder}
	if !g.currentScriptLocked(s, id, a) {
		return nil
	}
	var p struct{ DebugSymbols json.RawMessage }
	if json.Unmarshal(params, &p) != nil {
		return nil
	}
	facts := protect.ScriptFacts{Session: s.owner, ID: id, Frame: scriptFrame(a.owner.frame), Context: context, URL: *url, Embedder: *embedder, Symbols: p.DebugSymbols}
	if !g.scriptResourceLocked(t, a, &facts) {
		return nil
	}
	page, ok := g.scriptPageLocked(t)
	if !ok || !g.o.PublicScript(page, facts) {
		return nil
	}
	return a
}

func (g *guard) scriptResourceLocked(t *target, a *scriptReceipt, facts *protect.ScriptFacts) bool {
	if a.embedder != "" {
		name := coverageName{a.owner, consoleURL(a.embedder)}
		if fetch, seen := t.coverage.names[name]; seen {
			if t.coverage.full || fetch == nil || !fetch.complete || fetch.invalid {
				return false
			}
			a.fetch = fetch
			facts.Final = fetch.final
		} else if d := t.inlineDocs[a.context.frame]; d != nil && a.embedder == d.url && g.currentInlineLocked(t.id, a.owner, d) {
			a.inline = d
			facts.Inline = true
		} else if t.coverage.full || protect.Scheme(a.embedder) != "data" && protect.Scheme(a.embedder) != "blob" {
			return false
		}
	}
	return true
}

func publicScriptEvent(m *message) browserVerdict {
	p, ok := decodeObject(m.Params)
	if !ok {
		return browserVerdict{}
	}
	delete(p, "stackTrace")
	return browserVerdict{forward: encode(message{Method: m.Method, SessionID: m.SessionID, Params: encode(p)})}
}

func scriptSourceReply(m *message) []byte {
	r, ok := decodeObject(m.Result)
	source, valid := r["scriptSource"].(string)
	if !ok || !valid {
		return refusal(*m.ID, m.SessionID, refusedDebugger)
	}
	result := map[string]string{"scriptSource": source}
	if raw, present := r["bytecode"]; present {
		bytes, ok := raw.(string)
		if !ok {
			return refusal(*m.ID, m.SessionID, refusedDebugger)
		}
		result["bytecode"] = bytes
	}
	return encode(message{ID: m.ID, SessionID: m.SessionID, Result: encode(result)})
}
