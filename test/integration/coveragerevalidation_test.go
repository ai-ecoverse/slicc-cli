package integration

import (
	"testing"

	"github.com/ai-ecoverse/slicc-cli/test/integration/testdata/stage1"
)

func TestCoverageRevalidatedResponse(t *testing.T) {
	const initial = "https://ordinary.test/start"
	const final = "https://ordinary.test/asset"
	for _, sample := range []struct {
		name                                string
		status                              int
		via                                 string
		worker                              bool
		responseURL, loader, frame, request string
		public                              bool
	}{
		{"current", 304, "", false, final, "generation", "T", "resource", true},
		{"ordinary-hop", 304, initial, false, final, "generation", "T", "resource", true},
		{"unplaced-hop", 304, "https://vault.sliccy.ai/asset", false, final, "generation", "T", "resource", false},
		{"other-url", 304, "", false, initial, "generation", "T", "resource", false},
		{"other-loader", 304, "", false, final, "previous", "T", "resource", false},
		{"other-frame", 304, "", false, final, "generation", "other", "resource", false},
		{"other-request", 304, "", false, final, "generation", "T", "other", false},
		{"worker", 200, "", true, final, "generation", "T", "resource", false},
		{"worker-revalidated", 304, "", true, final, "generation", "T", "resource", false},
		{"not-final", 302, "", false, final, "generation", "T", "resource", false},
	} {
		t.Run(sample.name, func(t *testing.T) {
			client, browser := stage1Link(t)
			network := func(url string, redirect string) {
				p := map[string]any{"frameId": "T", "loaderId": "generation", "type": "Stylesheet", "requestId": "resource", "request": map[string]any{"url": url}}
				if redirect != "" {
					p["redirectResponse"] = map[string]any{"url": redirect, "status": 302}
				}
				browser.Event(t, "N", "Network.requestWillBeSent", p)
			}
			if sample.via != "" {
				network(sample.via, "")
			}
			network(final, sample.via)
			browser.Event(t, "N", "Network.responseReceived", map[string]any{"frameId": sample.frame, "loaderId": sample.loader, "type": "Stylesheet", "requestId": sample.request, "response": map[string]any{"url": sample.responseURL, "status": sample.status, "fromServiceWorker": sample.worker}})
			browser.Event(t, "S", "CSS.styleSheetAdded", map[string]any{"header": map[string]any{"styleSheetId": "s", "sourceURL": final, "origin": "regular", "isInline": false, "frameId": "T"}})
			browser.Reply("CSS.takeCoverageDelta", map[string]any{"coverage": []any{map[string]any{"styleSheetId": "s", "used": true}}})
			usage := stage1.Result(t, client.Call(t, "CSS.takeCoverageDelta", "S", nil))["coverage"].([]any)
			if (len(usage) == 1) != sample.public {
				t.Fatalf("unexpected coverage: %v", usage)
			}
		})
	}
}
