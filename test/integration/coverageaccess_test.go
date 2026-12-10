package integration

import (
	"testing"

	"github.com/ai-ecoverse/slicc-cli/test/integration/testdata/stage1"
)

func TestCoverageScriptAccess(t *testing.T) {
	const url = "https://ordinary.test/a.js"
	for _, row := range []string{"fetched", "unobserved", "redirect", "worker", "wrong-loader", "unknown-context", "missing-name", "symbol", "invalid-symbols", "realm", "retired", "pending-read"} {
		t.Run(row, func(t *testing.T) {
			client, b := stage1Link(t)
			b.Event(t, "N", "Runtime.executionContextCreated", map[string]any{"context": map[string]any{"id": 7, "uniqueId": "context", "origin": "https://ordinary.test", "auxData": map[string]any{"isDefault": true, "frameId": "T"}}})
			stage1.Result(t, client.Call(t, "Debugger.enable", "S", nil))
			if row != "unobserved" {
				p := map[string]any{"frameId": "T", "loaderId": "generation", "type": "Script", "requestId": "resource", "request": map[string]any{"url": url}}
				b.Event(t, "N", "Network.requestWillBeSent", p)
				final := url
				if row == "redirect" {
					final = "https://vault.sliccy.ai/file"
					p["redirectResponse"] = map[string]any{"url": url, "status": 302}
					p["request"] = map[string]any{"url": final}
					b.Event(t, "N", "Network.requestWillBeSent", p)
				}
				delete(p, "redirectResponse")
				delete(p, "request")
				if row == "wrong-loader" {
					p["loaderId"] = "other"
				}
				p["response"] = map[string]any{"url": final, "status": 200, "fromServiceWorker": row == "worker"}
				b.Event(t, "N", "Network.responseReceived", p)
			}
			p := map[string]any{"scriptId": "sample", "url": url, "embedderName": url, "executionContextId": 7}
			switch row {
			case "realm":
				p["embedderName"] = ""
			case "unknown-context":
				p["executionContextId"] = 17
			case "missing-name":
				delete(p, "embedderName")
			case "symbol":
				p["debugSymbols"] = []any{map[string]any{"externalURL": "https://vault.sliccy.ai/symbols"}}
			case "invalid-symbols":
				p["debugSymbols"] = nil
			}
			b.Event(t, "S", "Debugger.scriptParsed", p)
			events := assetEvents(t, client)["Debugger.scriptParsed"]
			visible := row == "fetched" || row == "realm" || row == "retired" || row == "pending-read"
			if (len(events) == 1) != visible || len(events) > 1 {
				t.Fatal("unexpected script record count", len(events))
			}
			if row == "retired" {
				b.Emit(t, "commit")
			}
			if row == "pending-read" {
				b.CommitOnReply("Debugger.getScriptSource", false)
			}
			b.Reply("Debugger.getScriptSource", map[string]any{"scriptSource": "sample()", "bytecode": "AA==", "other": "unused"})
			reply := client.Call(t, "Debugger.getScriptSource", "S", map[string]any{"scriptId": "sample"})
			if row == "pending-read" {
				stage1.Refused(t, reply)
				if stage1Sent(b, "Debugger.getScriptSource") != 1 {
					t.Fatal("expected an in-flight read")
				}
			} else if visible && row != "retired" {
				r := stage1.Result(t, reply)
				if len(r) != 2 || r["scriptSource"] != "sample()" || r["bytecode"] != "AA==" {
					t.Fatal("wrong source projection")
				}
			} else {
				stage1.Refused(t, reply)
				if stage1Sent(b, "Debugger.getScriptSource") != 0 {
					t.Fatal("unplaced source read was forwarded")
				}
			}
		})
	}
}

func TestCoveragePauseSettings(t *testing.T) {
	client, b := stage1Link(t)
	stage1.Result(t, client.Call(t, "Debugger.enable", "S", nil))
	for _, row := range []struct {
		method, key string
		want        bool
	}{{"Debugger.setSkipAllPauses", "skip", true}, {"Debugger.setBreakpointsActive", "active", false}} {
		b.Reply(row.method, map[string]any{"unused": 1})
		for _, params := range []map[string]any{nil, {row.key: !row.want}, {row.key: "true"}, {row.key: row.want, "extra": true}} {
			stage1.Refused(t, client.Call(t, row.method, "S", params))
		}
		if len(stage1.Result(t, client.Call(t, row.method, "S", map[string]any{row.key: row.want}))) != 0 || stage1Sent(b, row.method) != 1 {
			t.Fatal("unexpected pause setting admission", row.method)
		}
	}
}
