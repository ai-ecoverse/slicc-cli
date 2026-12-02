package integration

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func protectedIframeShapesScript(seven, vault, allowed string, blindSevenFrame bool) fakeScript {
	nextSession := iframeSessionReplies()
	page := map[string]any{"targetId": "P-ordinary", "type": "page", "url": allowed + "/doc"}
	sevenPage := map[string]any{"targetId": "P-seven", "type": "page", "url": seven + "/doc"}
	vaultPage := map[string]any{"targetId": "P-vault", "type": "page", "url": vault + "/doc"}
	shapes := []map[string]any{
		{"targetId": "F-own-seven", "type": "iframe", "url": seven + "/own", "parentFrameId": "FRAME-plain"},
		{"targetId": "F-own-vault", "type": "iframe", "url": vault + "/own", "parentFrameId": "FRAME-plain"},
		{"targetId": "F-seven-ordinary", "type": "iframe", "url": allowed + "/embed", "parentFrameId": "FRAME-seven"},
		{"targetId": "F-seven-srcdoc", "type": "iframe", "url": "about:srcdoc", "parentFrameId": "FRAME-seven"},
		{"targetId": "F-seven-mid", "type": "iframe", "url": allowed + "/mid", "parentFrameId": "FRAME-seven"},
		{"targetId": "F-seven-nest", "type": "iframe", "url": allowed + "/nest", "parentFrameId": "F-seven-mid"},
		{"targetId": "F-vault-ordinary", "type": "iframe", "url": allowed + "/embed-v", "parentFrameId": "FRAME-vault"},
		{"targetId": "F-vault-srcdoc", "type": "iframe", "url": "about:srcdoc", "parentFrameId": "FRAME-vault"},
		{"targetId": "F-vault-mid", "type": "iframe", "url": "about:srcdoc", "parentFrameId": "FRAME-vault"},
		{"targetId": "F-vault-nest", "type": "iframe", "url": allowed + "/nest-v", "parentFrameId": "F-vault-mid"},
		{"targetId": "F-plain", "type": "iframe", "url": allowed + "/plain", "parentFrameId": "FRAME-plain"},
	}
	bodies := map[string]map[string]any{
		"P-ordinary": page, "P-seven": sevenPage, "P-vault": vaultPage,
	}
	for _, info := range shapes {
		bodies[info["targetId"].(string)] = info
	}
	created := func(info map[string]any) string {
		raw, _ := json.Marshal(map[string]any{"method": "Target.targetCreated", "params": map[string]any{"targetInfo": info}})
		return string(raw)
	}
	attach := func(parent, session string, info map[string]any) string {
		raw, _ := json.Marshal(map[string]any{
			"method":    "Target.attachedToTarget",
			"sessionId": parent,
			"params":    map[string]any{"sessionId": session, "targetInfo": info, "waitingForDebugger": true},
		})
		return string(raw)
	}
	frame := func(session, id, parent, raw string) string {
		event, _ := json.Marshal(map[string]any{
			"sessionId": session,
			"method":    "Page.frameNavigated",
			"params":    map[string]any{"frame": map[string]any{"id": id, "parentId": parent, "url": raw, "securityOrigin": raw}},
		})
		return string(event)
	}
	armed := false
	return func(method string, params json.RawMessage) (string, []string) {
		switch method {
		case "Browser.getHistogram":
			var p struct {
				Name string `json:"name"`
			}
			_ = json.Unmarshal(params, &p)
			if p.Name != "arm-protected-iframe" || armed {
				return "{}", nil
			}
			armed = true
			events := []string{
				created(page), attach("", "S-page", page),
				created(sevenPage), attach("", "S-seven", sevenPage),
				created(vaultPage), attach("", "S-vault", vaultPage),
				frame("S-page", "FRAME-plain", "P-ordinary", allowed+"/frame"),
			}
			if !blindSevenFrame {
				events = append(events, frame("S-seven", "FRAME-seven", "P-seven", seven+"/frame"))
			}
			events = append(events, frame("S-vault", "FRAME-vault", "P-vault", vault+"/frame"))
			parentOf := map[string]string{
				"F-seven-ordinary": "S-seven", "F-seven-srcdoc": "S-seven", "F-seven-mid": "S-seven", "F-seven-nest": "S-F-seven-mid",
				"F-vault-ordinary": "S-vault", "F-vault-srcdoc": "S-vault", "F-vault-mid": "S-vault", "F-vault-nest": "S-F-vault-mid",
				"F-plain": "S-page", "F-own-seven": "S-page", "F-own-vault": "S-page",
			}
			for _, info := range shapes {
				id := info["targetId"].(string)
				events = append(events, created(info), attach(parentOf[id], "S-"+id, info))
				if strings.HasPrefix(id, "F-own-") {
					events = append(events,
						`{"sessionId":"S-`+id+`","method":"Runtime.executionContextCreated","params":{"context":{"id":1,"origin":"https://ordinary.test","name":"","auxData":{"isDefault":true,"frameId":"`+id+`"}}}}`,
						`{"sessionId":"S-`+id+`","method":"Runtime.consoleAPICalled","params":{"type":"log","args":[{"type":"string","value":"iframe-secret"}],"executionContextId":1}}`,
					)
				}
			}
			return "{}", events
		case "Target.getTargets":
			if !armed {
				return `{"targetInfos":[]}`, nil
			}
			list := []any{page, sevenPage, vaultPage}
			for _, info := range shapes {
				list = append(list, info)
			}
			raw, _ := json.Marshal(map[string]any{"targetInfos": list})
			return string(raw), nil
		case "Target.getTargetInfo":
			var p struct {
				TargetID string `json:"targetId"`
			}
			_ = json.Unmarshal(params, &p)
			if info, ok := bodies[p.TargetID]; ok {
				raw, _ := json.Marshal(map[string]any{"targetInfo": info})
				return string(raw), nil
			}
		case "Target.attachToTarget":
			return nextSession(), nil
		case "Runtime.evaluate":
			return `{"result":{"type":"string","value":"evaluated"}}`, nil
		case "Target.detachFromTarget", "Runtime.runIfWaitingForDebugger":
			return "{}", nil
		}
		return "{}", nil
	}
}

func iframeSessionReplies() func() string {
	var n int
	return func() string { n++; return fmt.Sprintf(`{"sessionId":"S-attach-%d"}`, n) }
}

type targetAccessAnswer struct {
	cdpOutcome
	Result struct {
		SessionID  string `json:"sessionId"`
		TargetInfo struct {
			TargetID string `json:"targetId"`
		} `json:"targetInfo"`
	} `json:"result"`
}

func requireOrdinaryTarget(t *testing.T, id string, listed bool, info, attach targetAccessAnswer) {
	t.Helper()
	if !listed || !info.OK || info.Result.TargetInfo.TargetID != id || !attach.OK || attach.Result.SessionID == "" {
		t.Fatalf("ordinary %s: listed=%v lookup=%+v attach=%+v", id, listed, info, attach)
	}
}

type targetAccessSnapshot struct {
	List   []string                      `json:"list"`
	Infos  map[string]targetAccessAnswer `json:"infos"`
	Attach map[string]targetAccessAnswer `json:"attach"`
}

func (s targetAccessSnapshot) requireOrdinary(t *testing.T, ids ...string) {
	t.Helper()
	for _, id := range ids {
		requireOrdinaryTarget(t, id, slices.Contains(s.List, id), s.Infos[id], s.Attach[id])
	}
}

func assertProtectedIframeShapes(t *testing.T, env *protectEnv, fake *fakeCDPBrowser, blindSevenFrame bool) {
	t.Helper()
	var result struct {
		Events []struct {
			Method    string `json:"method"`
			SessionID string `json:"sessionId"`
			TargetID  string `json:"targetId"`
			Type      string `json:"type"`
			URL       string `json:"url"`
			Text      string `json:"text"`
		} `json:"events"`
		List []struct {
			TargetID string `json:"targetId"`
			Type     string `json:"type"`
			URL      string `json:"url"`
		} `json:"list"`
		Infos  map[string]targetAccessAnswer `json:"infos"`
		Attach map[string]targetAccessAnswer `json:"attach"`
		Evals  map[string]cdpOutcome         `json:"evals"`
		Plain  struct {
			Info   cdpOutcome `json:"info"`
			Attach cdpOutcome `json:"attach"`
		} `json:"plain"`
	}
	sealed := []string{"F-vault-srcdoc", "F-vault-mid"}
	ordinary := []string{"F-seven-ordinary", "F-seven-mid", "F-seven-nest", "F-vault-ordinary", "F-vault-nest"}
	if blindSevenFrame {
		ordinary = append(ordinary, "F-seven-srcdoc")
	} else {
		sealed = append(sealed, "F-seven-srcdoc")
	}
	env.evalJSONWithin(t, "linkTest.protect.protectedIframeShapes("+jsArgs("chrome-2", sealed)+")", &result, 20*time.Second)
	hidden := slices.Concat([]string{"F-own-seven", "F-own-vault"}, sealed)
	listed := map[string]bool{}
	for _, item := range result.List {
		listed[item.TargetID] = true
	}
	for _, id := range ordinary {
		requireOrdinaryTarget(t, id, listed[id], result.Infos[id], result.Attach[id])
	}
	if !listed["F-plain"] {
		t.Fatal("missing ordinary control")
	}
	for _, id := range hidden {
		if listed[id] {
			t.Errorf("own-protected %s listed", id)
		}
		info := result.Infos[id]
		if info.OK || info.Error.Code != -32602 || info.Error.Message != "No target with given id found" {
			t.Errorf("getTargetInfo on %s: %+v", id, info)
		}
		attach := result.Attach[id]
		want := refusedText
		if slices.Contains(sealed, id) {
			want = "slicc: refused: this document is sealed because its origin or failed destination could not be verified; content and capture are unavailable"
		}
		if attach.OK || attach.Error.Code != -32000 || attach.Error.Message != want {
			t.Errorf("attach to %s: %+v", id, attach)
		}
		eval := result.Evals[id]
		if eval.OK || eval.Error.Message != refusedText {
			t.Errorf("Runtime.evaluate on %s: %+v", id, eval)
		}
	}
	if !result.Plain.Info.OK {
		t.Fatalf("getTargetInfo on ordinary iframe: %+v", result.Plain.Info)
	}
	if !result.Plain.Attach.OK {
		t.Fatalf("attach to ordinary iframe: %+v", result.Plain.Attach)
	}
	for _, event := range result.Events {
		for _, id := range hidden {
			if event.TargetID == id || event.SessionID == "S-"+id {
				t.Errorf("protected iframe reached the client: %+v", event)
			}
		}
		if event.Text == "iframe-secret" {
			t.Errorf("console from a protected iframe reached the client: %+v", event)
		}
	}
	for _, got := range fake.received() {
		if strings.Contains(got, "Runtime.evaluate") {
			for _, id := range hidden {
				if strings.Contains(got, `"sessionId":"S-`+id+`"`) {
					t.Fatalf("Runtime.evaluate for protected iframe was forwarded: %s", got)
				}
			}
		}
	}
}

func TestCDPClassifiesEmbeddedIframesByOwnOrigin(t *testing.T) {
	env, fake := setupFakeProtectPage(t, func(seven, allowed string) fakeScript {
		return protectedIframeShapesScript(seven, "https://vault.sliccy.ai", allowed, false)
	})
	assertProtectedIframeShapes(t, env, fake, false)
}

func TestCDPClassifiesEmbeddedIframesByOwnOriginBlindParent(t *testing.T) {
	env, fake := setupFakeProtectPage(t, func(seven, allowed string) fakeScript {
		return protectedIframeShapesScript(seven, "https://vault.sliccy.ai", allowed, true)
	})
	assertProtectedIframeShapes(t, env, fake, true)
}

func lateIframeParentScript(seven, vault, allowed string) fakeScript {
	nextSession := iframeSessionReplies()
	page := map[string]any{"targetId": "P-ordinary", "type": "page", "url": allowed + "/doc"}
	sevenPage := map[string]any{"targetId": "P-seven", "type": "page", "url": seven + "/doc"}
	vaultPage := map[string]any{"targetId": "P-vault", "type": "page", "url": vault + "/doc"}
	shapes := []map[string]any{
		{"targetId": "F-seven-x", "type": "iframe", "url": allowed + "/seven-x", "parentFrameId": "FRAME-seven-late"},
		{"targetId": "F-seven-child", "type": "iframe", "url": allowed + "/seven-child", "parentFrameId": "F-seven-x"},
		{"targetId": "F-vault-x", "type": "iframe", "url": allowed + "/vault-x", "parentFrameId": "FRAME-vault-late"},
		{"targetId": "F-vault-child", "type": "iframe", "url": allowed + "/vault-child", "parentFrameId": "F-vault-x"},
		{"targetId": "F-plain-x", "type": "iframe", "url": allowed + "/plain-x", "parentFrameId": "FRAME-plain-late"},
		{"targetId": "F-plain-child", "type": "iframe", "url": allowed + "/plain-child", "parentFrameId": "F-plain-x"},
	}
	bodies := map[string]map[string]any{
		"P-ordinary": page, "P-seven": sevenPage, "P-vault": vaultPage,
	}
	for _, info := range shapes {
		bodies[info["targetId"].(string)] = info
	}
	created := func(info map[string]any) string {
		raw, _ := json.Marshal(map[string]any{"method": "Target.targetCreated", "params": map[string]any{"targetInfo": info}})
		return string(raw)
	}
	attach := func(parent, session string, info map[string]any) string {
		raw, _ := json.Marshal(map[string]any{
			"method":    "Target.attachedToTarget",
			"sessionId": parent,
			"params":    map[string]any{"sessionId": session, "targetInfo": info, "waitingForDebugger": false},
		})
		return string(raw)
	}
	frameAttached := func(session, id, parent string) string {
		event, _ := json.Marshal(map[string]any{
			"sessionId": session,
			"method":    "Page.frameAttached",
			"params":    map[string]any{"frameId": id, "parentFrameId": parent},
		})
		return string(event)
	}
	frameNavigated := func(session, id, parent, raw string) string {
		event, _ := json.Marshal(map[string]any{
			"sessionId": session,
			"method":    "Page.frameNavigated",
			"params":    map[string]any{"frame": map[string]any{"id": id, "parentId": parent, "url": raw, "securityOrigin": raw}},
		})
		return string(event)
	}
	armed := false
	revealed := false
	return func(method string, params json.RawMessage) (string, []string) {
		switch method {
		case "Browser.getHistogram":
			var p struct {
				Name string `json:"name"`
			}
			_ = json.Unmarshal(params, &p)
			switch p.Name {
			case "arm-late-iframe-parent":
				if armed {
					return "{}", nil
				}
				armed = true
				events := []string{
					created(page), attach("", "S-page", page),
					created(sevenPage),
					created(vaultPage),
				}
				for _, info := range shapes {
					events = append(events, created(info))
				}
				return "{}", events
			case "reveal-late-iframe-parent":
				if !armed || revealed {
					return "{}", nil
				}
				revealed = true
				return "{}", []string{
					frameAttached("S-page", "FRAME-seven-late", "P-seven"),
					frameNavigated("S-page", "FRAME-seven-late", "P-seven", seven+"/late"),
					frameAttached("S-page", "FRAME-vault-late", "P-vault"),
					frameNavigated("S-page", "FRAME-vault-late", "P-vault", vault+"/late"),
					frameAttached("S-page", "FRAME-plain-late", "P-ordinary"),
					frameNavigated("S-page", "FRAME-plain-late", "P-ordinary", allowed+"/late"),
				}
			}
		case "Target.getTargets":
			if !armed {
				return `{"targetInfos":[]}`, nil
			}
			list := []any{page, sevenPage, vaultPage}
			for _, info := range shapes {
				list = append(list, info)
			}
			raw, _ := json.Marshal(map[string]any{"targetInfos": list})
			return string(raw), nil
		case "Target.getTargetInfo":
			var p struct {
				TargetID string `json:"targetId"`
			}
			_ = json.Unmarshal(params, &p)
			if info, ok := bodies[p.TargetID]; ok {
				raw, _ := json.Marshal(map[string]any{"targetInfo": info})
				return string(raw), nil
			}
		case "Target.attachToTarget":
			return nextSession(), nil
		case "Target.detachFromTarget", "Runtime.runIfWaitingForDebugger":
			return "{}", nil
		}
		return "{}", nil
	}
}

func TestCDPOrdinaryIframesKeepAccessWhenAncestryArrives(t *testing.T) {
	env, _ := setupFakeProtectPage(t, func(seven, allowed string) fakeScript {
		return lateIframeParentScript(seven, "https://vault.sliccy.ai", allowed)
	})
	var result struct{ Before, After targetAccessSnapshot }
	env.evalJSONWithin(t, "linkTest.protect.lateIframeParent('chrome-2')", &result, 20*time.Second)
	for _, s := range []targetAccessSnapshot{result.Before, result.After} {
		s.requireOrdinary(t, "F-seven-x", "F-seven-child", "F-vault-x", "F-vault-child", "F-plain-x", "F-plain-child")
	}
}

func lateIframeWorkerCascadeScript(seven, vault, allowed string) fakeScript {
	nextSession := iframeSessionReplies()
	page := map[string]any{"targetId": "P-ordinary", "type": "page", "url": allowed + "/doc"}
	sevenPage := map[string]any{"targetId": "P-seven", "type": "page", "url": seven + "/doc"}
	vaultPage := map[string]any{"targetId": "P-vault", "type": "page", "url": vault + "/doc"}
	frames := []map[string]any{
		{"targetId": "F-seven", "type": "iframe", "url": allowed + "/seven-x", "parentFrameId": "FRAME-seven-late"},
		{"targetId": "F-vault", "type": "iframe", "url": allowed + "/vault-x", "parentFrameId": "FRAME-vault-late"},
		{"targetId": "F-plain", "type": "iframe", "url": allowed + "/plain-x", "parentFrameId": "FRAME-plain-late"},
	}
	workers := []map[string]any{
		{"targetId": "W-seven", "type": "worker", "url": allowed + "/seven-worker.js", "openerFrameId": "F-seven"},
		{"targetId": "W-seven-2", "type": "worker", "url": allowed + "/seven-worker-2.js", "openerId": "W-seven"},
		{"targetId": "W-vault", "type": "worker", "url": allowed + "/vault-worker.js", "openerFrameId": "F-vault"},
		{"targetId": "W-vault-2", "type": "worker", "url": allowed + "/vault-worker-2.js", "openerId": "W-vault"},
		{"targetId": "W-plain", "type": "worker", "url": allowed + "/plain-worker.js", "openerFrameId": "F-plain"},
		{"targetId": "W-plain-2", "type": "worker", "url": allowed + "/plain-worker-2.js", "openerId": "W-plain"},
	}
	bodies := map[string]map[string]any{
		"P-ordinary": page, "P-seven": sevenPage, "P-vault": vaultPage,
	}
	for _, info := range frames {
		bodies[info["targetId"].(string)] = info
	}
	for _, info := range workers {
		bodies[info["targetId"].(string)] = info
	}
	created := func(info map[string]any) string {
		raw, _ := json.Marshal(map[string]any{"method": "Target.targetCreated", "params": map[string]any{"targetInfo": info}})
		return string(raw)
	}
	attach := func(parent, session string, info map[string]any) string {
		raw, _ := json.Marshal(map[string]any{
			"method":    "Target.attachedToTarget",
			"sessionId": parent,
			"params":    map[string]any{"sessionId": session, "targetInfo": info, "waitingForDebugger": false},
		})
		return string(raw)
	}
	frameAttached := func(session, id, parent string) string {
		event, _ := json.Marshal(map[string]any{
			"sessionId": session,
			"method":    "Page.frameAttached",
			"params":    map[string]any{"frameId": id, "parentFrameId": parent},
		})
		return string(event)
	}
	frameNavigated := func(session, id, parent, raw string) string {
		event, _ := json.Marshal(map[string]any{
			"sessionId": session,
			"method":    "Page.frameNavigated",
			"params":    map[string]any{"frame": map[string]any{"id": id, "parentId": parent, "url": raw, "securityOrigin": raw}},
		})
		return string(event)
	}
	armed := false
	revealed := false
	return func(method string, params json.RawMessage) (string, []string) {
		switch method {
		case "Browser.getHistogram":
			var p struct {
				Name string `json:"name"`
			}
			_ = json.Unmarshal(params, &p)
			switch p.Name {
			case "arm-late-iframe-worker":
				if armed {
					return "{}", nil
				}
				armed = true
				events := []string{
					created(page), attach("", "S-page", page),
					created(sevenPage),
					created(vaultPage),
				}
				for _, info := range frames {
					events = append(events, created(info))
				}
				for _, info := range workers {
					id := info["targetId"].(string)
					events = append(events, created(info), attach("", "S-"+id, info))
				}
				return "{}", events
			case "reveal-late-iframe-worker":
				if !armed || revealed {
					return "{}", nil
				}
				revealed = true
				return "{}", []string{
					frameAttached("S-page", "FRAME-seven-late", "P-seven"),
					frameNavigated("S-page", "FRAME-seven-late", "P-seven", seven+"/late"),
					frameAttached("S-page", "FRAME-vault-late", "P-vault"),
					frameNavigated("S-page", "FRAME-vault-late", "P-vault", vault+"/late"),
					frameAttached("S-page", "FRAME-plain-late", "P-ordinary"),
					frameNavigated("S-page", "FRAME-plain-late", "P-ordinary", allowed+"/late"),
				}
			}
		case "Target.getTargets":
			if !armed {
				return `{"targetInfos":[]}`, nil
			}
			list := []any{page, sevenPage, vaultPage}
			for _, info := range frames {
				list = append(list, info)
			}
			for _, info := range workers {
				list = append(list, info)
			}
			raw, _ := json.Marshal(map[string]any{"targetInfos": list})
			return string(raw), nil
		case "Target.getTargetInfo":
			var p struct {
				TargetID string `json:"targetId"`
			}
			_ = json.Unmarshal(params, &p)
			if info, ok := bodies[p.TargetID]; ok {
				raw, _ := json.Marshal(map[string]any{"targetInfo": info})
				return string(raw), nil
			}
		case "Target.attachToTarget":
			return nextSession(), nil
		case "Target.detachFromTarget", "Runtime.runIfWaitingForDebugger":
			return "{}", nil
		}
		return "{}", nil
	}
}

func TestCDPWorkersOfOrdinaryIframesKeepAccessWhenAncestryArrives(t *testing.T) {
	env, _ := setupFakeProtectPage(t, func(seven, allowed string) fakeScript {
		return lateIframeWorkerCascadeScript(seven, "https://vault.sliccy.ai", allowed)
	})
	var result struct{ Before, After targetAccessSnapshot }
	env.evalJSONWithin(t, "linkTest.protect.lateIframeWorkerCascade('chrome-2')", &result, 20*time.Second)
	for _, s := range []targetAccessSnapshot{result.Before, result.After} {
		s.requireOrdinary(t, "W-seven", "W-seven-2", "W-vault", "W-vault-2", "W-plain", "W-plain-2")
	}
}
