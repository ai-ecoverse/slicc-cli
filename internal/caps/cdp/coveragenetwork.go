package cdp

import (
	"encoding/json"
	"net/http"
)

const maxCoverageText = 8192

type coverageOwner struct {
	frame            *consoleFrame
	opened, restored uint64
}

type coverageName struct {
	owner coverageOwner
	url   string
}

type coverageFetch struct {
	name              coverageName
	final             string
	invalid, complete bool
}

type coverageNetwork struct {
	root     coverageOwner
	requests map[string]*coverageFetch
	names    map[coverageName]*coverageFetch
	full     bool
}

func frameOwner(f *consoleFrame) coverageOwner {
	if f == nil {
		return coverageOwner{}
	}
	return coverageOwner{f, f.open.guard, f.restore.guard}
}

type coverageRequest struct {
	Type, FrameID, LoaderID, RequestID string
	Request                            struct{ URL string }
	Response                           struct {
		URL               string
		Status            int
		FromServiceWorker bool
	}
	RedirectResponse *struct{ URL string }
}

func (p coverageRequest) publicStatus() bool {
	status := p.Response.Status
	return !p.Response.FromServiceWorker && (status >= 200 && status < 300 || status == http.StatusNotModified)
}

func (p coverageRequest) finalResponse(r *coverageFetch, name coverageName) bool {
	return p.publicStatus() && r.name.owner == name.owner && r.final == consoleURL(p.Response.URL)
}

func (g *guard) coverageNetworkLocked(nt *navTarget, m *message) {
	if m.Method != "Network.requestWillBeSent" && m.Method != "Network.responseReceived" {
		return
	}
	var p coverageRequest
	t := g.targets[nt.target]
	if t == nil || nt.failed || nt.session != m.SessionID || g.navTargets[t.id] != nt {
		return
	}
	if json.Unmarshal(m.Params, &p) != nil {
		clear(t.inlineDocs)
		return
	}
	g.observeInlineRequestLocked(t, nt, m.Method, p)
	if p.Type != "Script" || p.RequestID == "" {
		return
	}
	g.observeCoverageFetchLocked(t, nt, m.Method, p)
}

func (g *guard) observeCoverageFetchLocked(t *target, nt *navTarget, method string, p coverageRequest) {
	f := t.console.frames[p.FrameID]
	if f == nil || p.LoaderID == "" || f.frame.LoaderID != p.LoaderID {
		return
	}
	book := &t.coverage
	root := frameOwner(t.console.frames[t.id])
	if book.requests == nil || root != book.root {
		*book = coverageNetwork{root: root, requests: map[string]*coverageFetch{}, names: map[coverageName]*coverageFetch{}}
	}
	if book.full {
		return
	}
	name := coverageName{frameOwner(f), consoleURL(p.Request.URL)}
	r := book.requests[p.RequestID]
	if method == "Network.responseReceived" {
		if r != nil {
			r.complete = p.finalResponse(r, name) && g.ordinaryOwnOrigin(p.Response.URL)
		}
		return
	}
	book.request(name, p, g.ordinaryOwnOrigin(name.url) && !g.worldRequestKnownLocked(nt.target, p.RequestID))
}

func (book *coverageNetwork) request(name coverageName, p coverageRequest, ordinary bool) {
	r := book.requests[p.RequestID]
	if len(book.requests) >= maxWorlds || len(book.names) >= maxWorlds || len(p.RequestID) > maxCoverageText || len(name.url) > maxCoverageText {
		book.full = true
		return
	}
	if r == nil {
		r = &coverageFetch{name: name, invalid: p.RedirectResponse != nil}
		book.requests[p.RequestID] = r
	} else if p.RedirectResponse == nil || r.complete || r.final != consoleURL(p.RedirectResponse.URL) || r.name.owner != name.owner {
		r.invalid = true
	}
	r.final, r.complete = name.url, false
	r.invalid = r.invalid || !ordinary
	if prev, seen := book.names[name]; seen && prev != r {
		book.names[name] = nil
	} else {
		book.names[name] = r
	}
}
