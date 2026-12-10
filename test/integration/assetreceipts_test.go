package integration

import (
	"testing"

	"github.com/ai-ecoverse/slicc-cli/test/integration/testdata/stage1"
)

func TestCoverageAssetResponseSources(t *testing.T) {
	const ordinary = "https://ordinary.test/"
	for _, sample := range []struct {
		name, script, sheet, worker string
		cache, request, public      bool
	}{
		{"worker-network", ordinary + "first.js", ordinary + "sheet.css", "network", false, true, false},
		{"worker-cache", ordinary + "first.js", ordinary + "sheet.css", "cache-storage", true, true, false},
		{"worker-generated", ordinary + "first.js", ordinary + "sheet.css", "fallback-code", false, true, false},
		{"data", "data:text/javascript,void(0)", "data:text/css,p%7B%7D", "", false, true, false},
		{"blob", "blob:" + ordinary + "83d69bab-be58-4992-80f9-91a805a5ac99", "blob:" + ordinary + "07183497-5cef-49cb-a500-31325cf8646b", "", false, true, false},
		{"cache-without-request", ordinary + "first.js", ordinary + "sheet.css", "", true, false, false},
		{"observed-cache", ordinary + "first.js", ordinary + "sheet.css", "", true, true, true},
	} {
		t.Run(sample.name, func(t *testing.T) {
			client, b := stage1Link(t)
			stage1Arm(t, client)
			for kind, url := range map[string]string{"Script": sample.script, "Stylesheet": sample.sheet} {
				p := map[string]any{"requestId": kind, "type": kind, "frameId": "T", "loaderId": "generation"}
				if sample.request {
					p["request"] = map[string]any{"url": url}
					b.Event(t, "N", "Network.requestWillBeSent", p)
					delete(p, "request")
				}
				response := map[string]any{"url": url, "status": 200, "fromDiskCache": sample.cache, "fromServiceWorker": sample.worker != ""}
				if sample.worker != "" {
					response["serviceWorkerResponseSource"] = sample.worker
				}
				p["response"] = response
				b.Event(t, "N", "Network.responseReceived", p)
			}
			b.Event(t, "S", "CSS.styleSheetAdded", map[string]any{"header": map[string]any{"styleSheetId": "sheet", "sourceURL": sample.sheet, "origin": "regular", "isInline": false, "frameId": "T"}})
			b.Event(t, "S", "Debugger.scriptParsed", map[string]any{"scriptId": "script", "executionContextId": 7, "url": sample.script, "embedderName": sample.script})
			b.Emit(t, "normal")
			if sample.public {
				client.Paused(t)
				stage1.Result(t, client.Call(t, "Debugger.resume", "S", nil))
			}
			privateStage1Resume(t, b)
			if !sample.public {
				privateStage1Events(t, client)
			}
			b.Reply("CSS.getStyleSheetText", map[string]any{"text": "p{}"})
			read := client.Call(t, "CSS.getStyleSheetText", "S", map[string]any{"styleSheetId": "sheet"})
			if sample.public {
				if stage1.Result(t, read)["text"] != "p{}" {
					t.Fatal("missing stylesheet text")
				}
			} else if e, _ := read["error"].(map[string]any); e == nil || e["code"] != float64(-32000) {
				t.Fatal("expected stylesheet read refusal")
			}
			b.Reply("Profiler.takePreciseCoverage", map[string]any{"result": []any{map[string]any{"url": sample.script, "scriptId": "script"}}})
			rows := stage1.Result(t, client.Call(t, "Profiler.takePreciseCoverage", "S", nil))["result"].([]any)
			if (len(rows) == 1) != sample.public {
				t.Fatal("unexpected script coverage count")
			}
		})
	}
}
