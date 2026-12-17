package integration

import (
	"slices"
	"testing"

	"github.com/ai-ecoverse/slicc-cli/test/integration/testdata/stage1"
)

func assetEvents(t *testing.T, client *stage1.Client) map[string][]map[string]any {
	t.Helper()
	stage1.Result(t, client.Call(t, "Browser.getVersion", "", nil))
	out := map[string][]map[string]any{}
	for {
		select {
		case event := <-client.Events:
			method, _ := event["method"].(string)
			params, _ := event["params"].(map[string]any)
			out[method] = append(out[method], params)
		default:
			return out
		}
	}
}

func rowIDs(t *testing.T, payload map[string]any, key, id string) []string {
	t.Helper()
	list, ok := payload[key].([]any)
	if !ok {
		t.Fatalf("missing %s", key)
	}
	ids := []string{}
	for _, v := range list {
		s, _ := v.(map[string]any)[id].(string)
		ids = append(ids, s)
	}
	return ids
}

func TestCoverageAssetResponseSources(t *testing.T) {
	const ordinary = "https://ordinary.test/"
	const vault = "https://vault.sliccy.ai/"
	const extension = "chrome-extension://abcdefghijklmnopabcdefghijklmnop/"
	for _, sample := range []struct {
		name, script, embedder, sheet, worker string
		chain                                 []string
		cache, request, public, sheetPublic   bool
	}{
		{name: "network", script: ordinary + "first.js", sheet: ordinary + "sheet.css", request: true, public: true, sheetPublic: true},
		{name: "worker-network", script: ordinary + "first.js", sheet: ordinary + "sheet.css", worker: "network", request: true, public: true, sheetPublic: true},
		{name: "worker-cache", script: ordinary + "first.js", sheet: ordinary + "sheet.css", worker: "cache-storage", cache: true, request: true, public: true, sheetPublic: true},
		{name: "worker-generated", script: ordinary + "first.js", sheet: ordinary + "sheet.css", worker: "fallback-code", request: true, public: true, sheetPublic: true},
		{name: "data", script: "data:text/javascript,void(0)", sheet: "data:text/css,p%7B%7D", request: true, public: true, sheetPublic: true},
		{name: "blob", script: "blob:" + ordinary + "83d69bab-be58-4992-80f9-91a805a5ac99", sheet: "blob:" + ordinary + "07183497-5cef-49cb-a500-31325cf8646b", request: true, public: true, sheetPublic: true},
		{name: "cache-without-request", script: ordinary + "first.js", sheet: ordinary + "sheet.css", cache: true, public: true, sheetPublic: true},
		{name: "unfetched", script: ordinary + "first.js", sheet: ordinary + "sheet.css", public: true, sheetPublic: true},
		{name: "ordinary-redirect", script: ordinary + "first.js", sheet: ordinary + "sheet.css", chain: []string{ordinary + "final"}, request: true, public: true, sheetPublic: true},
		{name: "protected-redirect", script: ordinary + "first.js", sheet: ordinary + "sheet.css", chain: []string{vault + "final"}, request: true, sheetPublic: true},
		{name: "protected-hop", script: ordinary + "first.js", sheet: ordinary + "sheet.css", chain: []string{vault + "hop", ordinary + "final"}, request: true, sheetPublic: true},
		{name: "protected-embedder", script: ordinary + "display.js", embedder: ordinary + "first.js", sheet: ordinary + "sheet.css", chain: []string{vault + "final"}, request: true, sheetPublic: true},
		{name: "protected-origin", script: vault + "first.js", sheet: vault + "sheet.css", request: true, sheetPublic: true},
		{name: "protected-blob", script: "blob:" + vault + "83d69bab-be58-4992-80f9-91a805a5ac99", sheet: "blob:" + vault + "07183497-5cef-49cb-a500-31325cf8646b", request: true, sheetPublic: true},
		{name: "extension-redirect", script: ordinary + "first.js", sheet: ordinary + "sheet.css", chain: []string{extension + "final"}, request: true},
		{name: "extension-origin", script: extension + "first.js", sheet: extension + "sheet.css", request: true},
	} {
		t.Run(sample.name, func(t *testing.T) {
			client, b := stage1Link(t)
			stage1Arm(t, client)
			embedder := sample.embedder
			if embedder == "" {
				embedder = sample.script
			}
			for kind, url := range map[string]string{"Script": embedder, "Stylesheet": sample.sheet} {
				p := map[string]any{"requestId": kind, "type": kind, "frameId": "T", "loaderId": "generation"}
				final := url
				if sample.request {
					p["request"] = map[string]any{"url": url}
					b.Event(t, "N", "Network.requestWillBeSent", p)
					for _, hop := range sample.chain {
						p["request"] = map[string]any{"url": hop}
						p["redirectResponse"] = map[string]any{"url": final, "status": 302}
						b.Event(t, "N", "Network.requestWillBeSent", p)
						final = hop
					}
					delete(p, "request")
					delete(p, "redirectResponse")
				}
				response := map[string]any{"url": final, "status": 200, "fromDiskCache": sample.cache, "fromServiceWorker": sample.worker != ""}
				if sample.worker != "" {
					response["serviceWorkerResponseSource"] = sample.worker
				}
				p["response"] = response
				b.Event(t, "N", "Network.responseReceived", p)
			}
			b.Event(t, "S", "CSS.styleSheetAdded", map[string]any{"header": map[string]any{"styleSheetId": "sheet", "sourceURL": sample.sheet, "origin": "regular", "isInline": false, "frameId": "T"}})
			b.Event(t, "S", "CSS.styleSheetAdded", map[string]any{"header": map[string]any{"styleSheetId": "own", "sourceURL": "", "origin": "regular", "isInline": true, "frameId": "T"}})
			b.Event(t, "S", "Debugger.scriptParsed", map[string]any{"scriptId": "script", "executionContextId": 7, "url": sample.script, "embedderName": embedder})
			b.Event(t, "S", "CSS.styleSheetChanged", map[string]any{"styleSheetId": "sheet"})
			b.Event(t, "S", "Profiler.preciseCoverageDeltaUpdate", map[string]any{"timestamp": 1, "occasion": "delta", "result": []any{map[string]any{"scriptId": "script", "url": sample.script, "functions": []any{}}, map[string]any{"scriptId": "other", "url": ordinary + "other.js", "functions": []any{}}}})
			events := assetEvents(t, client)
			var sheets []string
			for _, p := range events["CSS.styleSheetAdded"] {
				sheets = append(sheets, p["header"].(map[string]any)["styleSheetId"].(string))
			}
			wantSheets := []string{"own"}
			if sample.sheetPublic {
				wantSheets = []string{"sheet", "own"}
			}
			if !slices.Equal(sheets, wantSheets) {
				t.Errorf("stylesheet headers %v, want %v", sheets, wantSheets)
			}
			if changed := len(events["CSS.styleSheetChanged"]) == 1; changed != sample.sheetPublic {
				t.Errorf("stylesheet change events %d", len(events["CSS.styleSheetChanged"]))
			}
			deltas := events["Profiler.preciseCoverageDeltaUpdate"]
			wantDelta := []string{"other"}
			if sample.public {
				wantDelta = []string{"script", "other"}
			}
			if len(deltas) != 1 || !slices.Equal(rowIDs(t, deltas[0], "result", "scriptId"), wantDelta) {
				t.Errorf("coverage delta %v, want %v", deltas, wantDelta)
			}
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
			if sample.sheetPublic {
				if stage1.Result(t, read)["text"] != "p{}" {
					t.Fatal("missing stylesheet text")
				}
			} else {
				stage1.Refused(t, read)
			}
			stage1.Result(t, client.Call(t, "CSS.getStyleSheetText", "S", map[string]any{"styleSheetId": "own"}))
			scriptRows := []any{map[string]any{"url": sample.script, "scriptId": "script", "functions": []any{}}, map[string]any{"url": ordinary + "other.js", "scriptId": "other", "functions": []any{}}}
			sheetRows := []any{map[string]any{"styleSheetId": "sheet", "startOffset": 0, "endOffset": 3, "used": true}, map[string]any{"styleSheetId": "own", "startOffset": 0, "endOffset": 3, "used": true}}
			for _, c := range []struct {
				method, key, id string
				rows            []any
				public, other   string
				shown           bool
			}{
				{"Profiler.takePreciseCoverage", "result", "scriptId", scriptRows, "script", "other", sample.public},
				{"Profiler.getBestEffortCoverage", "result", "scriptId", scriptRows, "script", "other", sample.public},
				{"Profiler.takeTypeProfile", "result", "scriptId", []any{map[string]any{"url": sample.script, "scriptId": "script", "entries": []any{}}, map[string]any{"url": ordinary + "other.js", "scriptId": "other", "entries": []any{}}}, "script", "other", sample.public},
				{"CSS.takeCoverageDelta", "coverage", "styleSheetId", sheetRows, "sheet", "own", sample.sheetPublic},
				{"CSS.stopRuleUsageTracking", "ruleUsage", "styleSheetId", sheetRows, "sheet", "own", sample.sheetPublic},
			} {
				b.Reply(c.method, map[string]any{c.key: c.rows})
				got := rowIDs(t, stage1.Result(t, client.Call(t, c.method, "S", nil)), c.key, c.id)
				want := []string{c.other}
				if c.shown {
					want = []string{c.public, c.other}
				}
				if !slices.Equal(got, want) {
					t.Errorf("%s rows %v, want %v", c.method, got, want)
				}
			}
		})
	}
}

func TestInspectorAndInjectedSheetsAreJudgedLikeRegularSheets(t *testing.T) {
	const vault = "https://vault.sliccy.ai/sheet.css"
	const extension = "chrome-extension://abcdefghijklmnopabcdefghijklmnop/sheet.css"
	client, b := stage1Link(t)
	headers := []map[string]any{
		{"styleSheetId": "inspector", "sourceURL": "", "origin": "inspector", "isInline": false, "frameId": "T"},
		{"styleSheetId": "injected", "sourceURL": "", "origin": "injected", "isInline": false, "frameId": "T"},
		{"styleSheetId": "injected-linked", "sourceURL": "https://ordinary.test/sheet.css", "origin": "injected", "isInline": false, "frameId": "T"},
		{"styleSheetId": "regular-vault", "sourceURL": vault, "origin": "regular", "isInline": false, "frameId": "T"},
		{"styleSheetId": "inspector-vault", "sourceURL": vault, "origin": "inspector", "isInline": false, "frameId": "T"},
		{"styleSheetId": "injected-vault", "sourceURL": vault, "origin": "injected", "isInline": false, "frameId": "T"},
		{"styleSheetId": "regular-extension", "sourceURL": extension, "origin": "regular", "isInline": false, "frameId": "T"},
		{"styleSheetId": "inspector-extension", "sourceURL": extension, "origin": "inspector", "isInline": false, "frameId": "T"},
		{"styleSheetId": "injected-extension", "sourceURL": extension, "origin": "injected", "isInline": false, "frameId": "T"},
	}
	public := []string{"inspector", "injected", "injected-linked", "regular-vault", "inspector-vault", "injected-vault"}
	withheld := []string{"regular-extension", "inspector-extension", "injected-extension"}
	for _, h := range headers {
		b.Event(t, "S", "CSS.styleSheetAdded", map[string]any{"header": h})
	}
	for _, h := range headers {
		b.Event(t, "S", "CSS.styleSheetChanged", map[string]any{"styleSheetId": h["styleSheetId"]})
	}
	events := assetEvents(t, client)
	var added, changed []string
	for _, p := range events["CSS.styleSheetAdded"] {
		added = append(added, p["header"].(map[string]any)["styleSheetId"].(string))
	}
	for _, p := range events["CSS.styleSheetChanged"] {
		changed = append(changed, p["styleSheetId"].(string))
	}
	if !slices.Equal(added, public) {
		t.Errorf("stylesheet headers %v, want %v", added, public)
	}
	if !slices.Equal(changed, public) {
		t.Errorf("stylesheet change events %v, want %v", changed, public)
	}
	b.Reply("CSS.getStyleSheetText", map[string]any{"text": "p{}"})
	for _, id := range public {
		if stage1.Result(t, client.Call(t, "CSS.getStyleSheetText", "S", map[string]any{"styleSheetId": id}))["text"] != "p{}" {
			t.Errorf("stylesheet text of %s did not reach the peer", id)
		}
	}
	for _, id := range withheld {
		stage1.Refused(t, client.Call(t, "CSS.getStyleSheetText", "S", map[string]any{"styleSheetId": id}))
	}
	var rows []any
	for _, h := range headers {
		rows = append(rows, map[string]any{"styleSheetId": h["styleSheetId"], "startOffset": 0, "endOffset": 3, "used": true})
	}
	for _, c := range []struct{ method, key string }{{"CSS.takeCoverageDelta", "coverage"}, {"CSS.stopRuleUsageTracking", "ruleUsage"}} {
		b.Reply(c.method, map[string]any{c.key: rows})
		if got := rowIDs(t, stage1.Result(t, client.Call(t, c.method, "S", nil)), c.key, "styleSheetId"); !slices.Equal(got, public) {
			t.Errorf("%s rows %v, want %v", c.method, got, public)
		}
	}
}

func TestSourceURLCommentSheetsAreJudgedLikeInlineSheets(t *testing.T) {
	const vault = "https://vault.sliccy.ai/sheet.css"
	const file = "file:///sheet.css"
	client, b := stage1Link(t)
	headers := []map[string]any{
		{"styleSheetId": "inline-labelled", "sourceURL": vault, "origin": "regular", "isInline": true, "hasSourceURL": true, "frameId": "T"},
		{"styleSheetId": "injected-labelled", "sourceURL": vault, "origin": "injected", "isInline": false, "hasSourceURL": true, "frameId": "T"},
		{"styleSheetId": "linked-labelled", "sourceURL": vault, "origin": "regular", "isInline": false, "hasSourceURL": true, "frameId": "T"},
		{"styleSheetId": "data-labelled", "sourceURL": "data:text/css,body%7B%7D", "origin": "regular", "isInline": false, "hasSourceURL": true, "frameId": "T"},
		{"styleSheetId": "tool-labelled", "sourceURL": "webpack://app/src/theme.css", "origin": "regular", "isInline": false, "hasSourceURL": true, "frameId": "T"},
		{"styleSheetId": "linked-vault", "sourceURL": vault, "origin": "regular", "isInline": false, "hasSourceURL": false, "frameId": "T"},
		{"styleSheetId": "unflagged-vault", "sourceURL": vault, "origin": "regular", "isInline": false, "frameId": "T"},
		{"styleSheetId": "string-flag-vault", "sourceURL": vault, "origin": "regular", "isInline": false, "hasSourceURL": "true", "frameId": "T"},
		{"styleSheetId": "inline-vault", "sourceURL": vault, "origin": "regular", "isInline": true, "hasSourceURL": false, "frameId": "T"},
		{"styleSheetId": "linked-file", "sourceURL": file, "origin": "regular", "isInline": false, "hasSourceURL": false, "frameId": "T"},
		{"styleSheetId": "unflagged-file", "sourceURL": file, "origin": "regular", "isInline": false, "frameId": "T"},
		{"styleSheetId": "string-flag-file", "sourceURL": file, "origin": "regular", "isInline": false, "hasSourceURL": "true", "frameId": "T"},
		{"styleSheetId": "inline-file", "sourceURL": file, "origin": "regular", "isInline": true, "hasSourceURL": false, "frameId": "T"},
	}
	public := []string{"inline-labelled", "injected-labelled", "linked-labelled", "data-labelled", "tool-labelled", "linked-vault", "unflagged-vault", "string-flag-vault", "inline-vault"}
	withheld := []string{"linked-file", "unflagged-file", "string-flag-file", "inline-file"}
	for _, h := range headers {
		b.Event(t, "S", "CSS.styleSheetAdded", map[string]any{"header": h})
	}
	for _, h := range headers {
		b.Event(t, "S", "CSS.styleSheetChanged", map[string]any{"styleSheetId": h["styleSheetId"]})
	}
	events := assetEvents(t, client)
	var added, changed []string
	for _, p := range events["CSS.styleSheetAdded"] {
		added = append(added, p["header"].(map[string]any)["styleSheetId"].(string))
	}
	for _, p := range events["CSS.styleSheetChanged"] {
		changed = append(changed, p["styleSheetId"].(string))
	}
	if !slices.Equal(added, public) {
		t.Errorf("stylesheet headers %v, want %v", added, public)
	}
	if !slices.Equal(changed, public) {
		t.Errorf("stylesheet change events %v, want %v", changed, public)
	}
	b.Reply("CSS.getStyleSheetText", map[string]any{"text": "p{}"})
	for _, id := range public {
		if stage1.Result(t, client.Call(t, "CSS.getStyleSheetText", "S", map[string]any{"styleSheetId": id}))["text"] != "p{}" {
			t.Errorf("stylesheet text of %s did not reach the peer", id)
		}
	}
	for _, id := range withheld {
		stage1.Refused(t, client.Call(t, "CSS.getStyleSheetText", "S", map[string]any{"styleSheetId": id}))
	}
	var rows []any
	for _, h := range headers {
		rows = append(rows, map[string]any{"styleSheetId": h["styleSheetId"], "startOffset": 0, "endOffset": 3, "used": true})
	}
	for _, c := range []struct{ method, key string }{{"CSS.takeCoverageDelta", "coverage"}, {"CSS.stopRuleUsageTracking", "ruleUsage"}} {
		b.Reply(c.method, map[string]any{c.key: rows})
		if got := rowIDs(t, stage1.Result(t, client.Call(t, c.method, "S", nil)), c.key, "styleSheetId"); !slices.Equal(got, public) {
			t.Errorf("%s rows %v, want %v", c.method, got, public)
		}
	}
}
