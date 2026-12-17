package cdp

import (
	"encoding/json"
	"strings"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

var frameCarrierKept = map[string]bool{
	"id": true, "parentId": true, "loaderId": true, "url": true, "securityOrigin": true,
	"unreachableUrl": true, "mimeType": true, "secureContextType": true, "crossOriginIsolatedContextType": true,
}

type carrierScope struct {
	session string
	target  string
}

func (g *guard) scrubFrameCarriers(m map[string]any) bool {
	if !frameCarrierBlankEnabled() {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	session, _ := m["sessionId"].(string)
	sc := carrierScope{session: session, target: g.worldTargetLocked(session)}
	changed := false
	if res, ok := m["result"].(map[string]any); ok {
		if g.carrierResultLocked(res, &sc) {
			changed = true
		}
	}
	if p, ok := m["params"].(map[string]any); ok {
		method, _ := m["method"].(string)
		if g.carrierParamsLocked(method, p, &sc) {
			changed = true
		}
	}
	return changed
}

func (g *guard) carrierResultLocked(res map[string]any, sc *carrierScope) bool {
	changed := false
	if tree, ok := res["frameTree"].(map[string]any); ok {
		if g.carrierTreeLocked(tree, true, sc) {
			changed = true
		}
	}
	if entries, ok := res["entries"].([]any); ok {
		for _, e := range entries {
			if entry, ok := e.(map[string]any); ok && g.carrierHistoryEntryLocked(entry, sc) {
				changed = true
			}
		}
	}
	if info, ok := res["targetInfo"].(map[string]any); ok && g.carrierTargetInfoLocked(info) {
		changed = true
	}
	if list, ok := res["targetInfos"].([]any); ok {
		for _, item := range list {
			if info, ok := item.(map[string]any); ok && g.carrierTargetInfoLocked(info) {
				changed = true
			}
		}
	}
	return changed
}

func (g *guard) carrierParamsLocked(method string, p map[string]any, sc *carrierScope) bool {
	changed := false
	if info, ok := p["targetInfo"].(map[string]any); ok && g.carrierTargetInfoLocked(info) {
		changed = true
	}
	switch method {
	case "Page.frameNavigated", "Page.documentOpened":
		changed = g.carrierEventFrameLocked(p, sc) || changed
	case "Page.frameAttached":
		if frameCarrierChildEventsEnabled() && g.carrierStackLoaded(p["stack"], 0) {
			delete(p, "stack")
			changed = true
		}
	case "Page.windowOpen":
		changed = g.carrierWindowOpen(p) || changed
	case "Page.downloadWillBegin", "Browser.downloadWillBegin":
		if u, _ := p["url"].(string); g.o.Loaded(u) {
			if s, ok := p["suggestedFilename"].(string); ok && s != "" {
				p["suggestedFilename"], changed = "", true
			}
		}
	}
	return changed
}

func (g *guard) carrierEventFrameLocked(p map[string]any, sc *carrierScope) bool {
	f, ok := p["frame"].(map[string]any)
	if !ok {
		return false
	}
	parent, _ := f["parentId"].(string)
	if parent != "" && !frameCarrierChildEventsEnabled() {
		return false
	}
	return g.carrierEventFrameProtectedLocked(f, sc) && blankFrameCarriers(f)
}

func (g *guard) carrierWindowOpen(p map[string]any) bool {
	u, _ := p["url"].(string)
	if !g.o.Loaded(u) {
		return false
	}
	changed := false
	if s, ok := p["windowName"].(string); ok && s != "" {
		p["windowName"], changed = "", true
	}
	if list, ok := p["windowFeatures"].([]any); ok && len(list) > 0 {
		p["windowFeatures"], changed = []any{}, true
	}
	return changed
}

func (g *guard) carrierStackLoaded(v any, depth int) bool {
	stack, ok := v.(map[string]any)
	if !ok || depth > maxFrameAncestors {
		return false
	}
	if frames, ok := stack["callFrames"].([]any); ok {
		for _, item := range frames {
			cf, _ := item.(map[string]any)
			if u, _ := cf["url"].(string); g.carrierLoaded(u) {
				return true
			}
		}
	}
	return g.carrierStackLoaded(stack["parent"], depth+1)
}

func (g *guard) carrierLoaded(raw string) bool {
	if raw == "" || !g.o.Loaded(raw) {
		return false
	}
	return !frameCarrierExtensionExcluded() || !g.o.ExtensionFrame(raw)
}

func (g *guard) carrierOwnProtected(f map[string]any) bool {
	failed, _ := f["unreachableUrl"].(string)
	return g.carrierExecutesProtectedLocked(f) || g.carrierLoaded(failed)
}

func carrierOpaqueOrigin(origin string) bool {
	return !frameCarrierOriginEnabled() || origin == "" || origin == "://" || origin == "null"
}

func carrierInherits(f map[string]any) bool {
	u, _ := f["url"].(string)
	origin, _ := f["securityOrigin"].(string)
	return protect.Inheriting(u) && carrierOpaqueOrigin(origin)
}

func (g *guard) carrierErrorFrameLocked(f map[string]any, sc *carrierScope) bool {
	u, _ := f["url"].(string)
	if !chromeErrorDocument(u) {
		return false
	}
	id, _ := f["id"].(string)
	return id != "" && id == sc.target && g.errorPageSessionLocked(sc.session)
}

func (g *guard) carrierTreeLocked(node map[string]any, root bool, sc *carrierScope) bool {
	changed := false
	if f, _ := node["frame"].(map[string]any); f != nil {
		protected := g.carrierOwnProtected(f) || g.carrierErrorFrameLocked(f, sc) || root && carrierInherits(f) && g.targetProtectedLocked(sc.target)
		if protected && !root {
			kids := g.ownOriginChildrenLocked(node, sc)
			_, resources := node["resources"]
			g.replaceProtectedFrameLocked(node, f)
			g.releaseProtectedFrameLocked(node, f, kids, resources)
			return true
		}
		if protected && blankFrameCarriers(f) {
			changed = true
		}
	}
	kids, _ := node["childFrames"].([]any)
	for _, k := range kids {
		if child, ok := k.(map[string]any); ok && g.carrierTreeLocked(child, false, sc) {
			changed = true
		}
	}
	return changed
}

func (g *guard) carrierExecutesProtectedLocked(f map[string]any) bool {
	id, _ := f["id"].(string)
	u, _ := f["url"].(string)
	origin, _ := f["securityOrigin"].(string)
	if t := g.targets[id]; iframeOriginRestricted(t) || g.stickyFrameLocked(id) || t != nil && !t.gone && g.protectedIframeIDLocked(id) {
		return true
	}
	return g.carrierLoaded(u) || frameCarrierOriginEnabled() && g.carrierLoaded(origin)
}

func (g *guard) replaceProtectedFrameLocked(node, f map[string]any) {
	clear(node)
	frame := map[string]any{}
	url, _ := f["url"].(string)
	failed, _ := f["unreachableUrl"].(string)
	security, _ := f["securityOrigin"].(string)
	if url == "chrome-error://chromewebdata/" && failed != "" && g.o.SealedErrorDocument(url, failed, security) {
		frame["url"] = url
		if bare := redactURL(failed); strings.HasPrefix(bare, "https://") || strings.HasPrefix(bare, "http://") {
			frame["unreachableUrl"] = bare
		}
	} else if origin := g.placeholderOriginLocked(f); origin != "" {
		frame["securityOrigin"] = origin
	}
	node["frame"] = frame
}

func (g *guard) ownOriginChildrenLocked(node map[string]any, sc *carrierScope) []any {
	kids, _ := node["childFrames"].([]any)
	var kept []any
	for _, k := range kids {
		child, _ := k.(map[string]any)
		f, _ := child["frame"].(map[string]any)
		u, _ := f["url"].(string)
		origin, _ := f["securityOrigin"].(string)
		if f == nil || protect.Inheriting(u) || chromeErrorDocument(u) || carrierOpaqueOrigin(origin) || protect.Redact(origin) != origin {
			continue
		}
		g.carrierTreeLocked(child, false, sc)
		kept = append(kept, child)
	}
	return kept
}

func (g *guard) releaseProtectedFrameLocked(node, f map[string]any, kids []any, resources bool) {
	origin, _ := node["frame"].(map[string]any)["securityOrigin"].(string)
	id, _ := f["id"].(string)
	parent, _ := f["parentId"].(string)
	loader, _ := f["loaderId"].(string)
	url, _ := f["url"].(string)
	if len(kids) == 0 || origin == "" || id == "" || parent == "" || loader == "" || chromeErrorDocument(url) {
		return
	}
	node["frame"] = map[string]any{"id": id, "parentId": parent, "loaderId": loader, "url": origin, "securityOrigin": origin}
	node["childFrames"] = kids
	if resources {
		node["resources"] = []any{}
	}
}

func (g *guard) placeholderOriginLocked(f map[string]any) string {
	id, _ := f["id"].(string)
	origin, _ := f["securityOrigin"].(string)
	u, _ := f["url"].(string)
	for _, raw := range []string{origin, u, g.ownFrames[id].origin} {
		if g.carrierLoaded(raw) {
			if bare := redactURL(raw); strings.HasPrefix(bare, "https://") || strings.HasPrefix(bare, "http://") {
				return bare
			}
		}
	}
	return ""
}

func (g *guard) carrierEventFrameProtectedLocked(f map[string]any, sc *carrierScope) bool {
	if g.carrierOwnProtected(f) || g.carrierErrorFrameLocked(f, sc) {
		return true
	}
	parent, _ := f["parentId"].(string)
	return parent == "" && carrierInherits(f) && g.targetProtectedLocked(sc.target)
}

func blankFrameCarriers(f map[string]any) bool {
	changed := false
	for k, v := range f {
		if frameCarrierKept[k] {
			continue
		}
		if s, ok := v.(string); ok && s != "" {
			f[k], changed = "", true
		}
	}
	return changed
}

func (g *guard) carrierHistoryEntryLocked(entry map[string]any, sc *carrierScope) bool {
	u, _ := entry["url"].(string)
	typed, _ := entry["userTypedURL"].(string)
	protected := g.o.Loaded(u) || g.o.Loaded(typed) || chromeErrorDocument(u) && g.errorPageSessionLocked(sc.session)
	if !protected {
		return false
	}
	return blankCarrierFields(entry, "")
}

func (g *guard) carrierTargetInfoLocked(info map[string]any) bool {
	if !frameCarrierTargetInfoEnabled() {
		return false
	}
	u, _ := info["url"].(string)
	id, _ := info["targetId"].(string)
	typ, _ := info["type"].(string)
	if typ == "iframe" && iframeOriginRestricted(g.targets[id]) {
		return blankCarrierFields(info, "")
	}
	protected := g.o.Loaded(u)
	if typ == "iframe" || !frameCarrierTargetTypeSplit() {
		protected = g.carrierLoaded(u)
	}
	if !protected && chromeErrorDocument(u) && id != "" {
		if nt := g.navTargets[id]; nt != nil && nt.errorURL != "" && g.o.Loaded(nt.errorURL) {
			protected = true
		}
	}
	if !protected {
		return false
	}
	keep := ""
	if u != "" {
		keep = redactURL(u)
	}
	return blankCarrierFields(info, keep)
}

func blankCarrierFields(obj map[string]any, keep string) bool {
	changed := false
	for k, v := range obj {
		s, ok := v.(string)
		if !ok || s == "" || s == keep || !failedLoadTitleField(strings.ToLower(k)) {
			continue
		}
		obj[k], changed = "", true
	}
	return changed
}

func (g *guard) mainFrameLoaded(url, origin string) bool {
	return g.o.Loaded(origin) || !chromeErrorDocument(url) && g.o.Loaded(url)
}

func (g *guard) treeRootSealedLocked(t *target, raw json.RawMessage) bool {
	var result struct {
		FrameTree *frameTreeNode `json:"frameTree"`
	}
	if t == nil || json.Unmarshal(raw, &result) != nil || result.FrameTree == nil || result.FrameTree.Frame.ID != t.id {
		return false
	}
	f := result.FrameTree.Frame
	return chromeErrorDocument(f.URL) && f.UnreachableURL != "" && g.o.SealedErrorDocument(f.URL, f.UnreachableURL, f.SecurityOrigin)
}

func (g *guard) treeRootVerdictLocked(t *target, raw json.RawMessage) (protected, failed bool) {
	var result struct {
		FrameTree *frameTreeNode `json:"frameTree"`
	}
	if t == nil || json.Unmarshal(raw, &result) != nil || result.FrameTree == nil || result.FrameTree.Frame.ID != t.id {
		return false, false
	}
	f := result.FrameTree.Frame
	g.rememberFrameOriginLocked(t.id, t.id, f.URL, f.SecurityOrigin)
	return g.mainFrameLoaded(f.URL, f.SecurityOrigin), f.UnreachableURL != "" || chromeErrorDocument(f.URL)
}
