package cdp

import "encoding/json"

const maxFulfilledDocuments = 1024

type fulfilledFrame struct {
	target, frame string
}

type fulfilledDocument struct {
	loader    string
	committed bool
}

type documentPause struct {
	target, frame, network string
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
	if g.documentPauses == nil {
		g.documentPauses = map[requestKey]documentPause{}
	}
	if len(g.documentPauses) >= maxFulfilledDocuments {
		clear(g.documentPauses)
	}
	g.documentPauses[requestKey{session, id}] = documentPause{s.target, frame, network}
}

func (g *guard) noteFulfilledDocumentLocked(c *command) {
	if c.method != "Fetch.fulfillRequest" {
		return
	}
	k := requestKey{c.session, c.str("requestId")}
	d, ok := g.documentPauses[k]
	if !ok {
		return
	}
	delete(g.documentPauses, k)
	if g.fulfilledDocuments == nil {
		g.fulfilledDocuments = map[fulfilledFrame]fulfilledDocument{}
	}
	if len(g.fulfilledDocuments) >= maxFulfilledDocuments {
		clear(g.fulfilledDocuments)
	}
	g.fulfilledDocuments[fulfilledFrame{d.target, d.frame}] = fulfilledDocument{loader: d.network}
}

func (g *guard) noteFulfilledCommitLocked(target string, m *message) {
	if len(g.fulfilledDocuments) == 0 {
		return
	}
	switch m.Method {
	case "Page.frameNavigated":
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
		if json.Unmarshal(m.Params, &p) == nil {
			delete(g.fulfilledDocuments, fulfilledFrame{target, p.FrameID})
		}
	}
}

func (g *guard) fulfilledDocumentLocked(target, frame, resourceType string) bool {
	if !fulfilledRequestsFailed() || frame == "" || resourceType == "Document" {
		return false
	}
	return g.fulfilledDocuments[fulfilledFrame{target, frame}].committed
}

func (g *guard) forgetFulfilledTargetLocked(target string) {
	for k := range g.fulfilledDocuments {
		if k.target == target {
			delete(g.fulfilledDocuments, k)
		}
	}
}
