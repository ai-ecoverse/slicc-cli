package cdp

import "encoding/json"

const maxFulfilledDocuments = 1024

type fulfilledFrame struct {
	target, frame string
}

type fulfilledDocument struct {
	loader    string
	call      callKey
	confirmed bool
	committed bool
}

type documentPause struct {
	target, frame, network string
}

type pauseAnswer struct {
	pause    requestKey
	frame    fulfilledFrame
	fulfil   bool
	saturate bool
}

func (g *guard) saturateFulfilledLocked(target string) {
	if g.fulfilledSaturated == nil {
		g.fulfilledSaturated = map[string]bool{}
	}
	g.fulfilledSaturated[target] = true
}

func (g *guard) noteDocumentPauseLocked(session, id string, p map[string]any) {
	if p["resourceType"] != "Document" || id == "" {
		return
	}
	s := g.sessions[session]
	frame, _ := p["frameId"].(string)
	network, _ := p["networkId"].(string)
	if s == nil || frame == "" || network == "" {
		return
	}
	k := requestKey{session, id}
	if _, ok := g.documentPauses[k]; !ok && len(g.documentPauses) >= maxFulfilledDocuments {
		g.logf("cdp: document pause records are full; failing protected requests from this target's documents target=%s session=%s", s.target, session)
		g.saturateFulfilledLocked(s.target)
		return
	}
	if g.documentPauses == nil {
		g.documentPauses = map[requestKey]documentPause{}
	}
	g.documentPauses[k] = documentPause{s.target, frame, network}
}

func (g *guard) noteFulfilledDocumentLocked(k callKey, c *command) {
	switch c.method {
	case "Fetch.fulfillRequest", "Fetch.continueRequest", "Fetch.continueResponse", "Fetch.failRequest":
	default:
		return
	}
	pause := requestKey{c.session, c.str("requestId")}
	d, ok := g.documentPauses[pause]
	if !ok {
		return
	}
	frame := fulfilledFrame{d.target, d.frame}
	if g.pauseAnswers == nil {
		g.pauseAnswers = map[callKey]pauseAnswer{}
	}
	a := pauseAnswer{pause: pause, frame: frame, fulfil: c.method == "Fetch.fulfillRequest"}
	if a.fulfil {
		if _, ok := g.fulfilledDocuments[frame]; !ok && len(g.fulfilledDocuments) >= maxFulfilledDocuments {
			a.saturate = true
		} else {
			if g.fulfilledDocuments == nil {
				g.fulfilledDocuments = map[fulfilledFrame]fulfilledDocument{}
			}
			g.fulfilledDocuments[frame] = fulfilledDocument{loader: d.network, call: k}
		}
	}
	g.pauseAnswers[k] = a
}

func (g *guard) fulfilledReplyLocked(k callKey, failed bool) {
	a, ok := g.pauseAnswers[k]
	if !ok {
		return
	}
	delete(g.pauseAnswers, k)
	if !failed {
		delete(g.documentPauses, a.pause)
	}
	if !a.fulfil {
		return
	}
	if a.saturate {
		if !failed {
			g.saturateFulfilledLocked(a.frame.target)
		}
		return
	}
	d, ok := g.fulfilledDocuments[a.frame]
	if !ok || d.call != k {
		return
	}
	if failed {
		delete(g.fulfilledDocuments, a.frame)
		return
	}
	d.confirmed = true
	g.fulfilledDocuments[a.frame] = d
}

func (g *guard) noteFulfilledCommitLocked(target string, m *message) {
	switch m.Method {
	case "Page.frameNavigated":
		if len(g.fulfilledDocuments) == 0 {
			return
		}
		var p struct {
			Frame struct {
				ID       string `json:"id"`
				LoaderID string `json:"loaderId"`
			} `json:"frame"`
		}
		if json.Unmarshal(m.Params, &p) != nil {
			return
		}
		k := fulfilledFrame{target, p.Frame.ID}
		d, ok := g.fulfilledDocuments[k]
		if !ok {
			return
		}
		if d.loader != p.Frame.LoaderID {
			delete(g.fulfilledDocuments, k)
			return
		}
		d.committed = true
		g.fulfilledDocuments[k] = d
	case "Page.frameDetached":
		var p struct {
			FrameID string `json:"frameId"`
		}
		if json.Unmarshal(m.Params, &p) != nil {
			return
		}
		frame := fulfilledFrame{target, p.FrameID}
		delete(g.fulfilledDocuments, frame)
		for k, d := range g.documentPauses {
			if (fulfilledFrame{d.target, d.frame}) == frame {
				delete(g.documentPauses, k)
			}
		}
	}
}

func (g *guard) fulfilledDocumentLocked(target, frame, resourceType string) bool {
	if !fulfilledRequestsFailed() || frame == "" || resourceType == "Document" {
		return false
	}
	if g.fulfilledSaturated[target] {
		return true
	}
	d := g.fulfilledDocuments[fulfilledFrame{target, frame}]
	return d.confirmed && d.committed
}

func (g *guard) forgetFulfilledTargetLocked(target string) {
	delete(g.fulfilledSaturated, target)
	for k := range g.fulfilledDocuments {
		if k.target == target {
			delete(g.fulfilledDocuments, k)
		}
	}
	for k, d := range g.documentPauses {
		if d.target == target {
			delete(g.documentPauses, k)
		}
	}
}
