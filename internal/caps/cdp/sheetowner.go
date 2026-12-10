package cdp

import (
	"encoding/json"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/link"
)

type sheetProbe struct {
	call        callKey
	timer       *time.Timer
	reservation *link.Reservation
}

func (g *guard) cancelSheetProbeLocked(key requestKey) {
	p := g.sheetProbes[key]
	if p == nil {
		return
	}
	delete(g.sheetProbes, key)
	delete(g.relayCalls, p.call)
	p.timer.Stop()
	p.reservation.Release()
}

func (g *guard) describeStyleOwnerLocked(key requestKey, a coverageAsset, node int64, data []byte) browserVerdict {
	if len(g.sheetProbes) >= maxHeldAnswers || len(data) > maxCoverageText || len(key.request) > maxCoverageText {
		return browserVerdict{}
	}
	reservation, ok := g.holdReservation(data)
	if !ok {
		return browserVerdict{}
	}
	s := g.sessions[key.session]
	f := a.owner.frame
	probe := &sheetProbe{reservation: reservation}
	if g.sheetProbes == nil {
		g.sheetProbes = map[requestKey]*sheetProbe{}
	}
	g.sheetProbes[key] = probe
	msg := g.callbackLocked(f.guard.session, "DOM.describeNode", map[string]any{"backendNodeId": node, "depth": 0}, func(reply message) [][]byte {
		probe.timer.Stop()
		delete(g.sheetProbes, key)
		g.pendingRelease = append(g.pendingRelease, reservation)
		var result struct {
			Node struct {
				BackendNodeID int64
				NodeType      int
				LocalName     string
			}
		}
		if reply.Error == nil && json.Unmarshal(reply.Result, &result) == nil && result.Node.BackendNodeID == node && result.Node.NodeType == 1 && result.Node.LocalName == "style" && g.sessions[key.session] == s && frameOwner(g.coverageFrameLocked(key.session, f.frame.ID)) == a.owner && g.rememberAssetLocked(key.session, key.request, a) {
			g.pendingPage = append(g.pendingPage, data)
		}
		return nil
	})
	probe.call = callKey{f.guard.session, g.nextID}
	probe.timer = time.AfterFunc(holdTimeout(), func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.sheetProbes[key] == probe {
			g.cancelSheetProbeLocked(key)
		}
	})
	return browserVerdict{send: [][]byte{msg}}
}
