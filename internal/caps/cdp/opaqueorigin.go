package cdp

import (
	"encoding/json"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

type opaqueDocument struct {
	target  *navTarget
	loader  string
	url     string
	commits int
	navGen  int
}

func (d opaqueDocument) current(nt *navTarget) bool {
	return d.target == nt && d.loader != "" && d.loader == nt.loaderID && d.url == nt.documentURL && d.commits == nt.commits && d.navGen == nt.navGen && nt.navigationURL == "" && !nt.unsure && len(nt.loading) == 0
}

type ownOriginReport struct {
	ID       string  `json:"id"`
	LoaderID string  `json:"loaderId"`
	URL      string  `json:"url"`
	Origin   *string `json:"securityOrigin"`
}

func (t *target) observeOwnOrigin(nt *navTarget, r ownOriginReport) {
	t.opaqueDocument = opaqueDocument{}
	if r.ID != nt.target || r.LoaderID == "" || protect.Inheriting(r.URL) || chromeErrorDocument(r.URL) || r.Origin == nil {
		return
	}
	switch *r.Origin {
	case "", "null", "://":
		t.opaqueDocument = opaqueDocument{nt, r.LoaderID, r.URL, nt.commits, nt.navGen}
	}
}

func (g *guard) recordCommittedOriginLocked(nt *navTarget, m *message) {
	if t := g.targets[nt.target]; t != nil && !t.gone {
		var p struct {
			Frame ownOriginReport `json:"frame"`
		}
		if json.Unmarshal(m.Params, &p) == nil {
			t.observeOwnOrigin(nt, p.Frame)
		}
	}
}

func (t *target) recordOpaqueDocument(nt *navTarget, f confirmFrame, raw json.RawMessage) {
	origin := &f.SecurityOrigin
	if f.SecurityOrigin == "" {
		var report ownOriginReport
		if json.Unmarshal(raw, &report) != nil {
			t.opaqueDocument = opaqueDocument{}
			return
		}
		origin = report.Origin
	}
	t.observeOwnOrigin(nt, ownOriginReport{f.ID, f.LoaderID, f.URL, origin})
}
