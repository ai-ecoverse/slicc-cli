package resume

import (
	"encoding/json"
	"slices"
	"sync"

	"github.com/ai-ecoverse/slicc-cli/internal/browser"
	"github.com/ai-ecoverse/slicc-cli/internal/flow"
	"github.com/ai-ecoverse/slicc-cli/internal/tui"
)

func Decode(raw string) *State {
	var r State
	if json.Unmarshal([]byte(raw), &r) != nil || r.V != 1 || (!r.Pair && len(r.Browsers) == 0) {
		return nil
	}
	return &r
}

type State struct {
	V        int           `json:"v"`
	Pair     bool          `json:"pair,omitempty"`
	Browsers []Browser     `json:"browsers,omitempty"`
	Settings *tui.Settings `json:"settings,omitempty"`
}

type Browser struct {
	CDP      string `json:"cdp"`
	Name     string `json:"name,omitempty"`
	Launched bool   `json:"launched,omitempty"`
	Instance string `json:"instance,omitempty"`
	Query    bool   `json:"query,omitempty"`
}

func (r *State) CDPs() []string {
	if r == nil {
		return nil
	}
	out := make([]string, 0, len(r.Browsers))
	for _, b := range r.Browsers {
		if !b.Query {
			out = append(out, b.CDP)
		}
	}
	return out
}

func (r *State) Adopt() map[string]bool {
	if r == nil {
		return nil
	}
	out := map[string]bool{}
	for _, b := range r.Browsers {
		if k := flow.AdoptKey(b.CDP, b.Instance); b.Launched && k != "" {
			out[k] = true
		}
	}
	return out
}

func (r *State) Choice(entries []browser.Entry) (tui.Choice, bool) {
	if r == nil {
		return tui.Choice{}, false
	}
	if r.Pair {
		for _, e := range entries {
			if flow.IsPair(e) {
				return tui.Choice{Entries: []browser.Entry{e}}, true
			}
		}
		return tui.Choice{}, false
	}
	var sel []browser.Entry
	for i, b := range r.Browsers {
		key := browser.EndpointKey(b.CDP)
		at := slices.IndexFunc(entries, func(e browser.Entry) bool {
			return e.Endpoint != nil && key != "" && browser.EndpointKey(e.Endpoint.CDP) == key
		})
		if at < 0 {
			if i == 0 {
				return tui.Choice{}, false
			}
			continue
		}
		e := entries[at]
		if b.Name != "" {
			e.Name = b.Name
		}
		sel = append(sel, e)
	}
	if flow.Check(sel) != nil {
		return tui.Choice{}, false
	}
	return tui.Choice{Entries: sel}, true
}

type seen struct {
	id       string
	name     string
	cdp      string
	ws       string
	seven    bool
	launched bool
	queried  bool
	gone     bool
}

type Session struct {
	mu       sync.Mutex
	Pair     bool
	browsers []seen
	kept     []string
}

func (s *Session) See(e flow.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch e.Event {
	case flow.Launched, flow.Attached:
		b := seen{id: e.Browser, name: e.Name, cdp: e.CDP, ws: e.WebSocketURL, seven: e.Role == flow.RoleSeven, launched: e.Launched || e.Event == flow.Launched, queried: e.Queried}
		if i := slices.IndexFunc(s.browsers, func(o seen) bool { return o.id == e.Browser }); i >= 0 {
			b.launched = b.launched || s.browsers[i].launched
			s.browsers[i] = b
		} else {
			s.browsers = append(s.browsers, b)
		}
	case flow.BrowserGone, flow.BrowserBack:
		for i := range s.browsers {
			if s.browsers[i].id == e.Browser {
				s.browsers[i].gone = e.Event == flow.BrowserGone && e.Reason != flow.NoBrowserSession
			}
		}
	case flow.Closed:
		s.kept = slices.Clone(e.Kept)
	}
}

func (s *Session) State(settings tui.Settings) State {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := State{V: 1, Pair: s.Pair, Settings: &settings}
	if s.Pair {
		return r
	}
	for _, seven := range []bool{true, false} {
		for _, b := range s.browsers {
			if b.seven == seven && !b.gone && b.cdp != "" {
				r.Browsers = append(r.Browsers, Browser{CDP: b.cdp, Name: b.name, Launched: b.launched, Instance: flow.InstancePath(b.ws), Query: b.queried})
			}
		}
	}
	return r
}

func (s *Session) KeptIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.kept)
}
