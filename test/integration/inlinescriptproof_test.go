package integration

import (
	"testing"

	"github.com/ai-ecoverse/slicc-cli/test/integration/testdata/stage1"
)

func TestCoverageDocumentScriptEvidence(t *testing.T) {
	const doc = "https://ordinary.test/doc"
	const loader = "next-generation"
	for _, sample := range []struct {
		mode   string
		public bool
	}{{"observed", true}, {"no-navigation", false}, {"unmatched-response", false}, {"document-worker", false}, {"request-only", false}, {"script-worker", false}, {"script-redirect", false}, {"script-validated", true}, {"early-script", false}, {"orphan-script", false}, {"other-frame", false}, {"restored", false}} {
		t.Run(sample.mode, func(t *testing.T) {
			client, b := stage1Link(t)
			event := func(method, kind, id, frame, url string, worker bool, redirect string) {
				p := map[string]any{"type": kind, "requestId": id, "frameId": frame, "loaderId": loader}
				if method == "Network.requestWillBeSent" {
					p["request"] = map[string]any{"url": url}
					if redirect != "" {
						p["redirectResponse"] = map[string]any{"url": redirect, "status": 302}
					}
				} else {
					p["response"] = map[string]any{"url": url, "status": 200, "fromServiceWorker": worker}
				}
				b.Event(t, "N", method, p)
			}
			const req = "Network.requestWillBeSent"
			const resp = "Network.responseReceived"
			frame := "T"
			if sample.mode == "other-frame" {
				frame = "child"
			}
			if sample.mode != "no-navigation" {
				if sample.mode != "unmatched-response" {
					event(req, "Document", loader, frame, doc, false, "")
				}
				event(resp, "Document", loader, frame, doc, sample.mode == "document-worker", "")
			}
			if sample.mode == "early-script" {
				event(req, "Script", "r", "T", doc, false, "")
			}
			b.Emit(t, "commit")
			if sample.mode == "restored" {
				b.Event(t, "N", "Page.frameNavigated", map[string]any{"type": "BackForwardCacheRestore", "frame": map[string]any{"id": "T", "loaderId": loader, "securityOrigin": "https://ordinary.test", "url": doc}})
			}
			b.Event(t, "N", "Runtime.executionContextCreated", map[string]any{"context": map[string]any{"id": 7, "uniqueId": "next-world", "origin": "https://ordinary.test", "auxData": map[string]any{"isDefault": true, "frameId": "T"}}})
			stage1Arm(t, client)
			switch sample.mode {
			case "request-only", "script-worker", "script-validated", "script-redirect":
				event(req, "Script", "r", "T", doc, false, "")
				if sample.mode == "script-redirect" {
					const end = "https://vault.sliccy.ai/asset"
					event(req, "Script", "r", "T", end, false, doc)
					event(resp, "Script", "r", "T", end, false, "")
				} else if sample.mode != "request-only" {
					event(resp, "Script", "r", "T", doc, sample.mode == "script-worker", "")
				}
			case "orphan-script":
				event(resp, "Script", "unknown", "T", "https://ordinary.test/another.js", false, "")
			}
			b.Event(t, "S", "Debugger.scriptParsed", map[string]any{"scriptId": "script", "executionContextId": 7, "url": doc, "embedderName": doc})
			b.Emit(t, "normal")
			if !sample.public {
				privateStage1Resume(t, b)
				privateStage1Events(t, client)
				return
			}
			client.Paused(t)
			stage1.Result(t, client.Call(t, "Debugger.resume", "S", nil))
			privateStage1Resume(t, b)
			b.Reply("Profiler.takePreciseCoverage", map[string]any{"result": []any{map[string]any{"scriptId": "script", "url": doc, "functions": []any{}}}})
			count := func() int {
				return len(stage1.Result(t, client.Call(t, "Profiler.takePreciseCoverage", "S", nil))["result"].([]any))
			}
			if count() != 1 {
				t.Fatal("confirmed script missing")
			}
			event(req, "Script", "new", "T", doc, false, "")
			if count() != 0 {
				t.Fatal("prior placement survived a competing script request")
			}
		})
	}
}
