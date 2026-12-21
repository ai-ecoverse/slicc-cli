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
	return d.committed(nt) && !nt.unsure && len(nt.loading) == 0
}

func (d documentStamp) committed(nt *navTarget) bool {
	return nt != nil && d.target == nt && d.loader != "" && d.loader == nt.loaderID && d.url == nt.documentURL && d.commits == nt.commits && d.navGen == nt.navGen && nt.navigationURL == ""
}

type ownOriginReport struct {
	ID       string  `json:"id"`
	LoaderID string  `json:"loaderId"`
	URL      string  `json:"url"`
	Origin   *string `json:"securityOrigin"`
}

func (g *guard) observeOwnOrigin(t *target, nt *navTarget, r ownOriginReport) {
	t.opaqueDocument, t.ordinaryDocument, t.attachedRoot = documentStamp{}, documentStamp{}, attachedRoot{}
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
		return g.currentWorkerWitnessLocked(t) && !t.workerOwnProtected
	}
	nt := g.navTargets[t.id]
	return t.ordinaryDocument.current(nt) && (!t.protected || !t.ownMarked) && !g.o.Loaded(nt.errorURL)
}

func (g *guard) recordCommittedOriginLocked(nt *navTarget, m *message) {
	t := g.targets[nt.target]
	if t == nil || t.gone {
		return
	}
	var p struct {
		Frame ownOriginReport `json:"frame"`
	}
	if json.Unmarshal(m.Params, &p) != nil || p.Frame.ID != t.id {
		return
	}
	g.observeOwnOrigin(t, nt, p.Frame)
	if t.ordinaryDocument.current(nt) && nt.observationAt < nt.commits {
		nt.awaitingFrame = false
	}
	if t.ordinaryDocument.current(nt) && nt.confirm != nil && nt.confirm.done && nt.confirm.observeLate && nt.confirm.observationAt < nt.commits {
		nt.confirm.observeLate = false
	}
}

func (g *guard) recordConfirmedOriginLocked(t *target, nt *navTarget, f confirmFrame, raw json.RawMessage) {
	origin := &f.SecurityOrigin
	if f.SecurityOrigin == "" {
		var report ownOriginReport
		if json.Unmarshal(raw, &report) != nil {
			t.opaqueDocument, t.ordinaryDocument, t.attachedRoot = documentStamp{}, documentStamp{}, attachedRoot{}
			return
		}
		origin = report.Origin
	}
	g.observeOwnOrigin(t, nt, ownOriginReport{f.ID, f.LoaderID, f.URL, origin})
}

type attachedRoot struct {
	documentStamp
	origin string
}

func (g *guard) attachedRootLocked(t *target) bool {
	if t == nil || t.gone || t.protected || t.contextMark != nil || g.targetLoadedLocked(t) {
		return false
	}
	nt := g.navTargets[t.id]
	d := t.attachedRoot
	return nt != nil && d.target == nt && d.loader != "" && d.navGen == nt.navGen && nt.loaderID == "" && nt.documentURL == "" && nt.errorURL == "" && nt.navigationURL == "" && !nt.unsure && len(nt.loading) == 0 && !nt.historyLocked
}

func (g *guard) attachedDocumentLocked(nt *navTarget) [][]byte {
	if t := g.targets[nt.target]; t == nil || !g.ordinaryOwnOrigin(t.url) || g.o.Loaded(t.url) {
		return nil
	}
	stamp := documentStamp{target: nt, navGen: nt.navGen}
	return [][]byte{g.callbackLocked(nt.session, "Page.getFrameTree", nil, func(m message) [][]byte {
		var r struct{ FrameTree struct{ Frame confirmFrame } }
		t := g.targets[nt.target]
		if json.Unmarshal(m.Result, &r) != nil || t == nil || g.navTargets[nt.target] != nt {
			return nil
		}
		f := r.FrameTree.Frame
		if f.ID != nt.target || f.ParentID != "" || f.LoaderID == "" || f.UnreachableURL != "" || chromeErrorDocument(f.URL) || g.o.Loaded(f.URL) || !g.ordinaryOwnOrigin(f.SecurityOrigin) {
			return nil
		}
		stamp.loader, stamp.url = f.LoaderID, f.URL
		t.attachedRoot = attachedRoot{stamp, f.SecurityOrigin}
		g.placeShownRootLocked(t)
		return nil
	})}
}

func (g *guard) placeShownRootLocked(t *target) {
	shown := g.shown[t.id]
	if shown == nil {
		return
	}
	for id, sc := range shown.contexts {
		if sc.frame != t.id {
			continue
		}
		for sid := range sc.seen {
			if _, placed := sc.bindings[sid]; placed || g.sessions[sid] == nil {
				continue
			}
			c := execContext{ID: id, Origin: sc.origin, Name: sc.name, UniqueID: sc.unique}
			c.AuxData.IsDefault, c.AuxData.FrameID = sc.defaultWorld, sc.frame
			g.noteBindingContextLocked(sc, t.id, sid, c)
		}
	}
}
