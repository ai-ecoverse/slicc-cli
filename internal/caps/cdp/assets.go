package cdp

import "github.com/ai-ecoverse/slicc-cli/internal/protect"

const (
	maxAssets = 65536
	maxChain  = 32
)

var assetKinds = map[string]string{"styleSheetId": "sheet:", "scriptId": "script:"}

type assetSet struct {
	keys map[string]bool
	full bool
}

func (s *assetSet) has(k string) bool {
	return s != nil && (s.full || s.keys[k])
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
	protected := false
	for _, c := range chain {
		if g.o.Loaded(c) {
			protected = true
		}
	}
	if !protected {
		return
	}
	for _, t := range chain {
		if canon, ok := protect.Canonical(t); ok {
			addAsset(g.tainted, k.session, canon)
			addAsset(g.knownRedirects, "", canon)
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

func (g *guard) scrubAssets(m map[string]any) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	session, _ := m["sessionId"].(string)
	if m["method"] == "CSS.styleSheetRemoved" {
		return false
	}
	changed := false
	stack := []any{m["params"], m["result"]}
	for len(stack) > 0 {
		v := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		switch t := v.(type) {
		case map[string]any:
			if id, ok := t["styleSheetId"].(string); ok {
				if _, public := g.publicAssetLocked(session, "sheet:"+id); !public {
					for k := range t {
						if k != "origin" {
							delete(t, k)
							changed = true
						}
					}
					continue
				}
			}
			for _, val := range t {
				stack = append(stack, val)
			}
		case []any:
			stack = append(stack, t...)
		}
	}
	return changed
}
