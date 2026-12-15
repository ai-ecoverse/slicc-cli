package cdp

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"

	"github.com/ai-ecoverse/slicc-cli/internal/link"
	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

type frameEventState uint8

const (
	frameUnsettled frameEventState = iota
	frameVisible
	frameHidden
)

type frameAttachKey struct {
	session, frame string
	order          uint64
}

type heldFrameAttach struct {
	data        []byte
	reservation *link.Reservation
	order       uint64
}

func (g *guard) noteEventFrameLocked(owner *target, id, url, origin string) {
	if id == "" || owner == nil || owner.id == id && owner.typ != "iframe" {
		return
	}
	delete(g.ordinaryRemovals, id)
	if g.ownFrameOriginProtected(url) || g.ownFrameOriginProtected(origin) || g.stickyFrameLocked(id) {
		delete(g.eventFrames, id)
		g.frameEdit()
		return
	}
	if protect.Inheriting(url) && origin == "" {
		delete(g.eventFrames, id)
		g.frameEdit()
		return
	}
	if len(g.eventFrames) < maxFrameTreeNodes || g.eventFrames[id] != nil {
		if g.eventFrames == nil {
			g.eventFrames = map[string]*target{}
			g.frameEdit()
		}
		g.eventFrames[id] = owner
		g.frameEdit()
	}
}

func (g *guard) forgetFrameEventOwnerLocked(owner *target) {
	for k := range g.frameAttaches {
		if g.sessionTargetLocked(k.session) == owner {
			g.discardFrameAttachLocked(k)
		}
	}
	for id, t := range g.eventFrames {
		if t == owner {
			delete(g.eventFrames, id)
			g.frameEdit()
		}
	}
}

func (g *guard) frameEventStateLocked(id string) frameEventState {
	if g.stickyFrameLocked(id) {
		return frameHidden
	}
	if t := g.targets[id]; iframeOriginRestricted(t) {
		if t.originProbe != nil {
			return frameUnsettled
		}
		return frameHidden
	}
	if owner := g.eventFrames[id]; owner != nil && !owner.gone {
		return frameVisible
	}
	return frameUnsettled
}

func (g *guard) noteFrameRemovalLocked(id string) {
	switch g.frameEventStateLocked(id) {
	case frameHidden:
		delete(g.ordinaryRemovals, id)
	case frameVisible:
		if g.ordinaryRemovals == nil || len(g.ordinaryRemovals) >= maxFrameTreeNodes {
			g.ordinaryRemovals = map[string]bool{}
		}
		g.ordinaryRemovals[id] = true
	}
}

func (g *guard) frameEventSubjectLocked(m *message) string {
	if !strings.HasPrefix(m.Method, "Page.") {
		return ""
	}
	var p struct {
		FrameID        string `json:"frameId"`
		NavigationType string `json:"navigationType"`
		Frame          struct {
			ID       string `json:"id"`
			ParentID string `json:"parentId"`
		} `json:"frame"`
	}
	if len(m.Params) != 0 && json.Unmarshal(m.Params, &p) != nil {
		return ""
	}
	if p.Frame.ID != "" {
		p.FrameID = p.Frame.ID
	}
	if t := g.targets[p.Frame.ID]; t != nil && p.Frame.ParentID == "" && !t.gone && t.typ == "page" && !t.protected {
		return ""
	}
	if owner := g.frameObservationOwnerLocked(m.SessionID); owner != "" {
		switch m.Method {
		case "Page.frameStartedNavigating":
			if sameDocument[p.NavigationType] {
				break
			}
			delete(g.eventFrames, p.FrameID)
			g.frameEdit()
			fallthrough
		case "Page.frameDetached", "Page.frameAttached":
			if t := g.targets[owner]; t != nil {
				delete(t.bindingChildren, p.FrameID)
			}
		}
	}
	if t := g.sessionTargetLocked(m.SessionID); t != nil {
		if p.FrameID == t.id && t.typ != "iframe" {
			return ""
		}
		if p.FrameID == "" && t.typ == "iframe" {
			return t.id
		}
	}
	if m.Method != "Page.frameDetached" {
		delete(g.ordinaryRemovals, p.FrameID)
	}
	return p.FrameID
}

func (g *guard) holdFrameAttachLocked(k frameAttachKey, data []byte) {
	if g.sessions[k.session] == nil || len(g.frameAttaches) >= maxHeldAnswers {
		return
	}
	r, ok := g.holdReservation(data)
	if !ok {
		return
	}
	h := &heldFrameAttach{data: data, reservation: r, order: k.order}
	if g.frameAttaches == nil {
		g.frameAttaches = map[frameAttachKey]*heldFrameAttach{}
	}
	g.frameAttaches[k] = h
	g.invalidatePlacement()
}

func (g *guard) discardFrameAttachLocked(k frameAttachKey) {
	h := g.frameAttaches[k]
	h.reservation.Release()
	delete(g.frameAttaches, k)
	g.invalidatePlacement()
}

func (g *guard) publishFrameEventLocked(m *message, id string, before frameEventState, v *browserVerdict) {
	if id != "" && v.forward != nil {
		state := g.frameEventStateLocked(id)
		if m.Method == "Page.frameDetached" {
			state = g.removalStateLocked(m, id, before)
		}
		if state != frameVisible {
			if state == frameUnsettled && !frameRemoved(m) {
				g.holdFrameAttachLocked(frameAttachKey{m.SessionID, id, g.docIdentitySeq}, v.forward)
			}
			v.forward = nil
		}
	}
	if id == "" && v.forward != nil && g.holdRootCompletionLocked(m, v) {
		v.forward = nil
	}
	g.flushRootBoundaryLocked(m, v)
	g.releaseFrameAttachesLocked(id, frameRemoved(m), v)
	g.settleRootCompletionsLocked(m, id, v)
	g.settleRecoverySignalsLocked(m, v)
	g.settleSealedTabsLocked(v)
}

func (g *guard) removalStateLocked(m *message, id string, before frameEventState) frameEventState {
	if m.Method != "Page.frameDetached" || before != frameUnsettled || !g.ordinaryRemovals[id] {
		return before
	}
	var p struct {
		Reason string `json:"reason"`
	}
	if json.Unmarshal(m.Params, &p) == nil && p.Reason == "remove" {
		return frameVisible
	}
	return before
}

func frameRemoved(m *message) bool {
	if m.Method != "Page.frameDetached" {
		return false
	}
	var p struct {
		Reason string `json:"reason"`
	}
	return json.Unmarshal(m.Params, &p) != nil || p.Reason != "swap"
}

func (g *guard) releaseFrameAttachesLocked(id string, removed bool, v *browserVerdict) {
	var ready []*heldFrameAttach
	for k, h := range g.frameAttaches {
		state := g.frameEventStateLocked(k.frame)
		if g.gone[k.session] || g.sessionRefusedLocked(k.session) || k.frame == id && removed || state == frameHidden {
			g.discardFrameAttachLocked(k)
		} else if state == frameVisible {
			ready = append(ready, h)
			g.pendingRelease = append(g.pendingRelease, h.reservation)
			delete(g.frameAttaches, k)
			g.invalidatePlacement()
		}
	}
	if len(ready) == 0 {
		return
	}
	slices.SortFunc(ready, func(a, b *heldFrameAttach) int { return cmp.Compare(a.order, b.order) })
	page := make([][]byte, 0, len(ready)+1+len(v.page))
	for _, h := range ready {
		page = append(page, h.data)
	}
	if v.forward != nil {
		page = append(page, v.forward)
		v.forward = nil
	}
	v.page = append(page, v.page...)
}
