package cdp

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/link"
	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

type frameEventState uint8

const (
	frameUnsettled frameEventState = iota
	frameVisible
	frameHidden
)

type frameAttachKey struct{ session, frame string }

type heldFrameAttach struct {
	data        []byte
	reservation *link.Reservation
	order       uint64
	expires     time.Time
	timer       *time.Timer
}

func (g *guard) noteEventFrameLocked(owner *target, id, url, origin string) {
	if id == "" || owner == nil || owner.id == id && owner.typ != "iframe" {
		return
	}
	delete(g.ordinaryRemovals, id)
	if g.ownFrameOriginProtected(url) || g.ownFrameOriginProtected(origin) || g.stickyFrameLocked(id) {
		delete(g.eventFrames, id)
		return
	}
	if protect.Inheriting(url) && origin == "" {
		delete(g.eventFrames, id)
		return
	}
	if len(g.eventFrames) < maxFrameTreeNodes || g.eventFrames[id] != nil {
		if g.eventFrames == nil {
			g.eventFrames = map[string]*target{}
		}
		g.eventFrames[id] = owner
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
		}
	}
}

func (g *guard) frameEventStateLocked(id string) frameEventState {
	if g.stickyFrameLocked(id) {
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
		FrameID string `json:"frameId"`
		Frame   struct {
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
	if m.Method == "Page.frameStartedNavigating" && g.frameObservationOwnerLocked(m.SessionID) != "" {
		delete(g.eventFrames, p.FrameID)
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
	if g.sessions[k.session] == nil || len(g.frameAttaches) >= maxHeldAnswers || g.frameAttaches[k] != nil {
		return
	}
	r, ok := g.holdReservation(data)
	if !ok {
		return
	}
	h := &heldFrameAttach{data: data, reservation: r, order: g.docIdentitySeq, expires: time.Now().Add(ExtraHold)}
	if g.frameAttaches == nil {
		g.frameAttaches = map[frameAttachKey]*heldFrameAttach{}
	}
	g.frameAttaches[k] = h
	h.timer = time.AfterFunc(ExtraHold, func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.frameAttaches[k] == h {
			delete(g.frameAttaches, k)
			h.reservation.Release()
		}
	})
}

func (g *guard) discardFrameAttachLocked(k frameAttachKey) {
	h := g.frameAttaches[k]
	h.timer.Stop()
	h.reservation.Release()
	delete(g.frameAttaches, k)
}

func (g *guard) publishFrameEventLocked(m *message, id string, before frameEventState, v *browserVerdict) {
	if id != "" && v.forward != nil {
		state := g.frameEventStateLocked(id)
		if m.Method == "Page.frameDetached" {
			state = before
			if state == frameUnsettled && g.ordinaryRemovals[id] {
				var p struct {
					Reason string `json:"reason"`
				}
				if json.Unmarshal(m.Params, &p) == nil && p.Reason == "remove" {
					state = frameVisible
				}
			}
		}
		if state != frameVisible {
			if state == frameUnsettled && m.Method == "Page.frameAttached" {
				g.holdFrameAttachLocked(frameAttachKey{m.SessionID, id}, v.forward)
			}
			v.forward = nil
		}
	}
	g.releaseFrameAttachesLocked(id, m.Method, v)
}

func (g *guard) releaseFrameAttachesLocked(id, method string, v *browserVerdict) {
	var ready []*heldFrameAttach
	for k, h := range g.frameAttaches {
		state := g.frameEventStateLocked(k.frame)
		if g.gone[k.session] || g.sessionRefusedLocked(k.session) || !time.Now().Before(h.expires) || k.frame == id && method == "Page.frameDetached" || state == frameHidden {
			g.discardFrameAttachLocked(k)
		} else if state == frameVisible {
			ready = append(ready, h)
			g.pendingRelease = append(g.pendingRelease, h.reservation)
			h.timer.Stop()
			delete(g.frameAttaches, k)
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
