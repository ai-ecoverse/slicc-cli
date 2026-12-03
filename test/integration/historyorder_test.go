package integration

import (
	"encoding/json"
	"github.com/ai-ecoverse/slicc-cli/internal/cdp"
	"testing"
)

type restoreOrder struct{ start, commit, dom, world, persisted, seq int }

func (o *restoreOrder) observe(e cdp.Event, id, url, origin string) {
	o.seq++
	switch e.Method {
	case "Page.frameRequestedNavigation", "Page.frameStartedNavigating":
		var p struct{ FrameID, URL, NavigationType string }
		if json.Unmarshal(e.Params, &p) == nil && p.FrameID == id && p.URL == url && p.NavigationType != "sameDocument" && p.NavigationType != "historySameDocument" && o.start == 0 {
			o.start = o.seq
		}
	case "Page.frameNavigated":
		var p struct {
			Type  string
			Frame struct{ ID, ParentID, URL string }
		}
		if json.Unmarshal(e.Params, &p) == nil && p.Type == "BackForwardCacheRestore" && p.Frame.ID == id && p.Frame.ParentID == "" && p.Frame.URL == url && o.commit == 0 {
			o.commit = o.seq
		}
	case "DOM.documentUpdated":
		if o.dom == 0 {
			o.dom = o.seq
		}
	case "Runtime.executionContextCreated":
		var p struct {
			Context struct {
				Origin  string
				AuxData struct {
					FrameID   string
					IsDefault bool
				}
			}
		}
		if json.Unmarshal(e.Params, &p) == nil && p.Context.AuxData.FrameID == id && p.Context.AuxData.IsDefault && p.Context.Origin == origin && o.world == 0 {
			o.world = o.seq
		}
	case "Runtime.consoleAPICalled":
		var p struct{ Args []struct{ Value string } }
		if json.Unmarshal(e.Params, &p) == nil && len(p.Args) == 1 && p.Args[0].Value == "history-pageshow-persisted" && o.persisted == 0 {
			o.persisted = o.seq
		}
	}
}

func (o restoreOrder) witnessed() bool {
	return o.start > 0 && o.start < o.commit && o.start < o.persisted && (o.dom == 0 || o.start < o.dom) && (o.world == 0 || o.start < o.world)
}

func TestHistoryRestoreOrderRequiresWitnesses(t *testing.T) {
	const root, origin = "F", "https://example.test"
	url := origin + "/fixture"
	ev := func(m string, p any) cdp.Event {
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		return cdp.Event{Method: m, Params: raw}
	}
	start := ev("Page.frameStartedNavigating", map[string]any{"frameId": root, "url": url, "navigationType": "historyDifferentDocument"})
	commit := ev("Page.frameNavigated", map[string]any{"type": "BackForwardCacheRestore", "frame": map[string]any{"id": root, "url": url}})
	dom := ev("DOM.documentUpdated", nil)
	show := ev("Runtime.consoleAPICalled", map[string]any{"args": []any{map[string]any{"value": "history-pageshow-persisted"}}})
	for _, row := range []struct {
		name   string
		events []cdp.Event
		want   bool
	}{{"restore", []cdp.Event{start, dom, commit, show}, true}, {"no-start", []cdp.Event{commit, show}, false}, {"no-restore", []cdp.Event{start, show}, false}, {"no-pageshow", []cdp.Event{start, commit}, false}, {"early-dom", []cdp.Event{dom, start, commit, show}, false}, {"late-start", []cdp.Event{commit, start, show}, false}} {
		t.Run(row.name, func(t *testing.T) {
			var o restoreOrder
			for _, e := range row.events {
				o.observe(e, root, url, origin)
			}
			if o.witnessed() != row.want {
				t.Fatalf("unexpected order %+v", o)
			}
		})
	}
}
