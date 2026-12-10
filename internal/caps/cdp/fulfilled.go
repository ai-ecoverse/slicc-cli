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
	seq       uint64
}

type documentPause struct {
	target, frame, network string
	seq                    uint64
}

type fulfillCall struct {
	pause requestKey
	frame fulfilledFrame
}

func evictOldest[K comparable, V any](m map[K]V, seq func(V) uint64) {
	if len(m) < maxFulfilledDocuments {
		return
	}
	var oldest K
	first := true
	var low uint64
	for k, v := range m {
		if first || seq(v) < low {
			oldest, low, first = k, seq(v), false
		}
	}
	delete(m, oldest)
}

func (g *guard) nextFulfilledSeqLocked() uint64 {
	g.fulfilledSeq++
	return g.fulfilledSeq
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
	evictOldest(g.documentPauses, func(d documentPause) uint64 { return d.seq })
	g.documentPauses[requestKey{session, id}] = documentPause{s.target, frame, network, g.nextFulfilledSeqLocked()}
}

func (g *guard) noteFulfilledDocumentLocked(k callKey, c *command) {
	if c.method != "Fetch.fulfillRequest" {
		return
	}
	pause := requestKey{c.session, c.str("requestId")}
	d, ok := g.documentPauses[pause]
	if !ok {
		return
	}
	frame := fulfilledFrame{d.target, d.frame}
	if g.fulfilledDocuments == nil {
		g.fulfilledDocuments = map[fulfilledFrame]fulfilledDocument{}
	}
	if g.fulfillCalls == nil {
		g.fulfillCalls = map[callKey]fulfillCall{}
	}
	if _, ok := g.fulfilledDocuments[frame]; !ok {
		evictOldest(g.fulfilledDocuments, func(d fulfilledDocument) uint64 { return d.seq })
	}
	g.fulfilledDocuments[frame] = fulfilledDocument{loader: d.network, call: k, seq: g.nextFulfilledSeqLocked()}
	g.fulfillCalls[k] = fulfillCall{pause, frame}
}

func (g *guard) fulfilledReplyLocked(k callKey, failed bool) {
	f, ok := g.fulfillCalls[k]
	if !ok {
		return
	}
	delete(g.fulfillCalls, k)
	d, ok := g.fulfilledDocuments[f.frame]
	if !ok || d.call != k {
		return
	}
	if failed {
		delete(g.fulfilledDocuments, f.frame)
		return
	}
	delete(g.documentPauses, f.pause)
	d.confirmed = true
	g.fulfilledDocuments[f.frame] = d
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
	d := g.fulfilledDocuments[fulfilledFrame{target, frame}]
	return d.confirmed && d.committed
}

func (g *guard) forgetFulfilledTargetLocked(target string) {
	for k := range g.fulfilledDocuments {
		if k.target == target {
			delete(g.fulfilledDocuments, k)
		}
	}
}
