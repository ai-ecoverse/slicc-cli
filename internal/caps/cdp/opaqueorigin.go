package cdp

import (
	"encoding/json"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

type documentStamp struct {
	target  *navTarget
	loader  string
	url     string
	commits int
	navGen  int
}

func (d documentStamp) current(nt *navTarget) bool {
	return nt != nil && d.target == nt && d.loader != "" && d.loader == nt.loaderID && d.url == nt.documentURL && d.commits == nt.commits && d.navGen == nt.navGen && nt.navigationURL == "" && !nt.unsure && len(nt.loading) == 0
}

type ownOriginReport struct {
	ID       string  `json:"id"`
	LoaderID string  `json:"loaderId"`
	URL      string  `json:"url"`
	Origin   *string `json:"securityOrigin"`
}

func (g *guard) observeOwnOrigin(t *target, nt *navTarget, r ownOriginReport) {
	t.opaqueDocument, t.ordinaryDocument = documentStamp{}, documentStamp{}
	if r.ID != nt.target || r.LoaderID == "" || r.URL == "" || chromeErrorDocument(r.URL) || r.Origin == nil {
		return
	}
	stamp := documentStamp{nt, r.LoaderID, r.URL, nt.commits, nt.navGen}
	switch *r.Origin {
	case "", "null", "://":
		if !protect.Inheriting(r.URL) {
			t.opaqueDocument = stamp
		}
	default:
		if g.ordinaryOwnOrigin(*r.Origin) && !g.o.Loaded(r.URL) {
			t.ordinaryDocument = stamp
		}
	}
}

func (g *guard) ordinaryOwnOrigin(origin string) bool {
	scheme := protect.Scheme(origin)
	return (scheme == "http" || scheme == "https") && protect.Host(origin) != "" && !g.o.Loaded(origin)
}

func (g *guard) verifiedOwnOrdinaryLocked(t *target) bool {
	if t == nil || t.gone || t.contextMark != nil || g.targetLoadedLocked(t) || protect.HiddenType(t.typ) {
		return false
	}
	if workerTypes[t.typ] {
		return t.workerOrdinary && !t.workerOwnProtected
	}
	nt := g.navTargets[t.id]
	return t.ordinaryDocument.current(nt) && (!t.protected || t.ownMarkLoader != nt.loaderID) && !g.o.Loaded(nt.errorURL)
}

func (g *guard) recordCommittedOriginLocked(nt *navTarget, m *message) [][]byte {
	t := g.targets[nt.target]
	if t == nil || t.gone {
		return nil
	}
	var p struct {
		Frame ownOriginReport `json:"frame"`
	}
	if json.Unmarshal(m.Params, &p) != nil || p.Frame.ID != t.id {
		return nil
	}
	g.observeOwnOrigin(t, nt, p.Frame)
	if !nt.blankAnnounced && (t.typ == "page" || t.typ == "webview") && !chromeErrorDocument(p.Frame.URL) && p.Frame.Origin != nil && g.o.Loaded(*p.Frame.Origin) {
		return g.markLocked(t)
	}
	if t.ordinaryDocument.current(nt) && t.typ != "iframe" && !workerTypes[t.typ] && g.verifiedOwnOrdinaryLocked(t) {
		t.protected = false
	}
	if t.ordinaryDocument.current(nt) && nt.confirm != nil && nt.confirm.observeLate {
		nt.confirm.observeLate = false
	}
	return nil
}

func (g *guard) recordConfirmedOriginLocked(t *target, nt *navTarget, f confirmFrame, raw json.RawMessage) {
	origin := &f.SecurityOrigin
	if f.SecurityOrigin == "" {
		var report ownOriginReport
		if json.Unmarshal(raw, &report) != nil {
			t.opaqueDocument, t.ordinaryDocument = documentStamp{}, documentStamp{}
			return
		}
		origin = report.Origin
	}
	g.observeOwnOrigin(t, nt, ownOriginReport{f.ID, f.LoaderID, f.URL, origin})
}
