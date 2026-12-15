package cdp

import (
	"encoding/json"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/link"
)

type sealedChild struct {
	data    []byte
	sid     string
	waiting bool
	res     *link.Reservation
}

func (g *guard) noteTabOrder(r *sealedTab, phase string) {
	g.logf("cdp: sealed-tab phase=%s target=%s tab=%s sid=%s at=%d", phase, r.page.id, r.tab.id, r.sid, time.Now().UnixMilli())
}

func (r *sealedTab) bind() {
	r.bound = true
	r.epoch = r.page.sealEpoch
	r.loader = r.nav.loaderID
}
func (r *sealedTab) wake() {
	if r.gate != nil {
		close(r.gate)
		r.gate = nil
	}
}
func (g *guard) waitTabLocked(r *sealedTab) <-chan struct{} {
	if r.gate == nil {
		g.noteTabOrder(r, "hold")
		r.gate = make(chan struct{})
		gate := r.gate
		r.timer = g.afterFunc(holdTimeout(), func() { g.expireTabGate(r, gate) })
	}
	return r.gate
}

func (t *target) noteSealEpoch(method string, f confirmFrame, private bool) {
	if t.typ != "page" {
		return
	}
	replaced := method == "Page.documentOpened" || f.LoaderID == "" || f.LoaderID != t.document || f.URL != "chrome-error://chromewebdata/" || t.sealedURL == ""
	if replaced {
		t.sealEpoch++
		t.sealWitness = ""
	}
	if private {
		t.noteTabWitness(f)
	}
}

func (t *target) noteTabWitness(f confirmFrame) {
	if f.ID == t.id && f.ParentID == "" && f.URL == "chrome-error://chromewebdata/" && f.UnreachableURL != "" && f.UnreachableURL == t.sealedURL {
		t.sealWitness = f.LoaderID
	} else {
		t.sealWitness = ""
	}
}

func (g *guard) matchingTabContextLocked(t, tab *target) bool {
	return t != nil && tab != nil && !t.gone && !tab.gone && t.typ == "page" && tab.typ == "tab" && tab.protected && !t.protected && t.ctx != "" && t.ctx == tab.ctx && !g.hostTargetLocked(t.id) && !g.hostTargetLocked(tab.id)
}

func (g *guard) pendingTabPageLocked(t, tab *target) bool {
	if !g.matchingTabContextLocked(t, tab) || t.executingProtected || t.contextMark != nil {
		return false
	}
	nt := g.navTargets[t.id]
	return nt != nil && nt.done && !nt.failed && nt.session != "" && g.navSessions[nt.session] == nt && nt.blockConfirmed && nt.blockedHistoryURL != "" && nt.blockedHistoryURL == tab.url && (nt.navigationURL == tab.url || nt.confirm != nil && !nt.confirm.done && t.url == tab.url || t.sealedURL == tab.url)
}
func (g *guard) tabProbeConsistentLocked(r *sealedTab) bool {
	if !g.browserRootSessionLocked(r.parent) || g.gone[r.parent] || g.sessionRefusedLocked(r.parent) {
		return false
	}
	if r.invalid || g.lost || g.sealedTabs[r.sid] != r || g.targets[r.tab.id] != r.tab || g.targets[r.page.id] != r.page || g.navTargets[r.page.id] != r.nav || r.tab.url != r.url || r.tab.ctx != r.context || r.nav.navGen != r.generation || g.gone[r.sid] {
		return false
	}
	if !r.bound {
		if r.nav.confirm != nil && r.nav.confirm.done && r.nav.confirm.failed {
			return false
		}
		return g.sealedTabPageLocked(r.page, r.tab) || g.pendingTabPageLocked(r.page, r.tab)
	}
	return r.loader != "" && r.nav.loaderID == r.loader && r.page.sealEpoch == r.epoch && (g.sealedTabPageLocked(r.page, r.tab) || r.nav.confirm != nil && !r.nav.confirm.done && g.pendingTabPageLocked(r.page, r.tab))
}
func (g *guard) tabConfirmPendingLocked(r *sealedTab) bool {
	return r.bound && g.tabProbeConsistentLocked(r) && r.nav.confirm != nil && !r.nav.confirm.done
}
func (g *guard) holdSealedChildLocked(r *sealedTab, sid string, waiting bool, data []byte) bool {
	if !g.tabConfirmPendingLocked(r) || len(data) > 64<<10 {
		return false
	}
	var res *link.Reservation
	if g.tryReserveBytes != nil {
		res = g.tryReserveBytes(len(data))
		if res == nil {
			return false
		}
	}
	g.noteTabOrder(r, "hold-child")
	g.noteHiddenLocked(sid, r.page.id)
	r.retained = &sealedChild{sid: sid, waiting: waiting, data: append(make([]byte, 0, len(data)), data...), res: res}
	g.waitTabLocked(r)
	return true
}
func (g *guard) releaseSealedChildLocked(r *sealedTab, v *browserVerdict) {
	h := r.retained
	if h == nil {
		return
	}
	r.retained = nil
	g.pendingRelease = append(g.pendingRelease, h.res)
	var m message
	delete(g.hidden, h.sid)
	g.invalidatePlacement()
	delete(g.hiddenOwner, h.sid)
	g.invalidatePlacement()
	if !r.requested || g.gone[h.sid] || g.sessionRefusedLocked(h.sid) || json.Unmarshal(h.data, &m) != nil {
		return
	}
	g.noteTabOrder(r, "release-child")
	r.public = h.sid
	child := g.attachedEvent(&m, h.data)
	v.send = append(v.send, child.send...)
	v.page = append(v.page, child.page...)
	if child.forward != nil {
		v.page = append(v.page, child.forward)
	}
	v.hold = append(v.hold, child.hold...)
}
