package integration

import (
	"slices"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/test/integration/testdata/stage1"
)

func TestCoveragePlacesDocumentOwnedSheets(t *testing.T) {
	client, browser := stage1Link(t)
	header := func(id string, node int64) {
		browser.Event(t, "S", "CSS.styleSheetAdded", map[string]any{"header": map[string]any{"frameId": "T", "origin": "regular", "styleSheetId": id, "sourceURL": "", "isInline": false, "isConstructed": false, "ownerNode": node}})
	}
	browser.Reply("DOM.describeNode", func(p stage1.Packet) any {
		id := p.Params["backendNodeId"].(float64)
		name := "style"
		if id == 1 {
			name = "link"
		}
		if id == 2 {
			id = 4
		}
		return map[string]any{"node": map[string]any{"backendNodeId": id, "nodeType": 1, "localName": name}}
	})
	header("linked", 1)
	header("wrong-node", 2)
	header("local", 3)
	deadline := time.After(3 * time.Second)
	for {
		select {
		case ev := <-client.Events:
			if ev["method"] != "CSS.styleSheetAdded" {
				continue
			}
			params := ev["params"].(map[string]any)
			id := params["header"].(map[string]any)["styleSheetId"]
			if id != "local" {
				t.Fatalf("unexpected sheet: %v", id)
			}
			return
		case <-deadline:
			t.Fatal("missing document-owned sheet")
		}
	}
}

func TestCoverageUsesCurrentPublicResources(t *testing.T) {
	client, browser := stage1Link(t)
	stage1Arm(t, client)
	browser.Emit(t, "normal")
	pause := client.Paused(t)["params"].(map[string]any)
	stage1.Result(t, client.Call(t, "Debugger.resume", "S", nil))
	privateStage1Resume(t, browser)
	const ordinary = "https://ordinary.test"
	const scriptURL = ordinary + "/first.js"
	const sheetURL = ordinary + "/sheet"
	network := func(method, kind, id, url string, redirect string) {
		p := map[string]any{"frameId": "T", "loaderId": "generation", "type": kind, "requestId": id}
		field := "request"
		if method == "Network.responseReceived" {
			field = "response"
		}
		p[field] = map[string]any{"url": url, "status": 200}
		if redirect != "" {
			p["redirectResponse"] = map[string]any{"url": redirect, "status": 302}
		}
		browser.Event(t, "N", method, p)
	}
	for _, spec := range []struct{ kind, id, first, last string }{{"Stylesheet", "public", sheetURL, ordinary + "/final"}, {"Stylesheet", "other", ordinary + "/other", "https://vault.sliccy.ai/style"}, {"Script", "other-js", ordinary + "/other.js", "https://vault.sliccy.ai/script"}} {
		network("Network.requestWillBeSent", spec.kind, spec.id, spec.first, "")
		network("Network.requestWillBeSent", spec.kind, spec.id, spec.last, spec.first)
		network("Network.responseReceived", spec.kind, spec.id, spec.last, "")
	}
	sheet := func(id, frame, url string, override bool) {
		browser.Event(t, "S", "CSS.styleSheetAdded", map[string]any{"header": map[string]any{"frameId": frame, "origin": "regular", "styleSheetId": id, "sourceURL": url, "isInline": false, "hasSourceURL": override}})
	}
	sheet("public", "T", sheetURL, false)
	sheet("other", "T", ordinary+"/other", false)
	sheet("wrong-frame", "child", sheetURL, false)
	sheet("override", "T", sheetURL, true)
	browser.Event(t, "S", "Debugger.scriptParsed", map[string]any{"executionContextId": 7, "scriptId": "other-js", "url": scriptURL, "embedderName": ordinary + "/other.js"})
	sheetRows := []any{}
	for _, id := range []string{"unknown", "public", "other", "wrong-frame", "override"} {
		sheetRows = append(sheetRows, map[string]any{"styleSheetId": id, "used": true})
	}
	scriptRows := []any{}
	for _, row := range [][2]string{{"unknown", scriptURL}, {"script", scriptURL}, {"script", ordinary + "/different"}, {"other-js", scriptURL}} {
		scriptRows = append(scriptRows, map[string]any{"scriptId": row[0], "url": row[1], "functions": []any{}})
	}
	check := func(payload map[string]any, key, id string, want ...string) {
		t.Helper()
		list, ok := payload[key].([]any)
		if !ok {
			t.Fatalf("missing %s", key)
		}
		var ids []string
		for _, v := range list {
			r := v.(map[string]any)
			s, _ := r[id].(string)
			ids = append(ids, s)
		}
		if !slices.Equal(ids, want) {
			t.Errorf("%s: got %v, want %v", key, ids, want)
		}
	}
	verify := func(current bool) {
		t.Helper()
		for _, c := range []struct {
			method, key, id, want string
			rows                  []any
		}{{"Profiler.takePreciseCoverage", "result", "scriptId", "script", scriptRows}, {"Profiler.getBestEffortCoverage", "result", "scriptId", "script", scriptRows}, {"CSS.takeCoverageDelta", "coverage", "styleSheetId", "public", sheetRows}, {"CSS.stopRuleUsageTracking", "ruleUsage", "styleSheetId", "public", sheetRows}} {
			browser.Reply(c.method, map[string]any{c.key: c.rows})
			got := stage1.Result(t, client.Call(t, c.method, "S", nil))
			if current {
				check(got, c.key, c.id, c.want)
			} else {
				check(got, c.key, c.id)
			}
		}
	}
	browser.Event(t, "S", "Profiler.preciseCoverageDeltaUpdate", map[string]any{"result": scriptRows, "timestamp": 1})
	verify(true)
	var sheets []string
	delta := false
drain:
	for {
		select {
		case ev := <-client.Events:
			p, _ := ev["params"].(map[string]any)
			switch ev["method"] {
			case "CSS.styleSheetAdded":
				sheets = append(sheets, p["header"].(map[string]any)["styleSheetId"].(string))
			case "Profiler.preciseCoverageDeltaUpdate":
				delta = true
				check(p, "result", "scriptId", "script")
			case "Debugger.scriptParsed":
				t.Fatal("unexpected parsed event")
			}
		default:
			break drain
		}
	}
	if !slices.Equal(sheets, []string{"public"}) || !delta {
		t.Errorf("sheets=%v delta=%t", sheets, delta)
	}
	frame := pause["callFrames"].([]any)[0].(map[string]any)
	frame["location"].(map[string]any)["scriptId"] = "other-js"
	browser.Event(t, "S", "Debugger.paused", pause)
	privateStage1Resume(t, browser)
	privateStage1Events(t, client)
	browser.Emit(t, "commit")
	verify(false)
}
