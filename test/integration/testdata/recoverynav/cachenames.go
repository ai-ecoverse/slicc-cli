package cdp

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	browsers "github.com/ai-ecoverse/slicc-browsers"
	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const cacheRootURL = "https://example.test/page"

func cacheFixture(t *testing.T) (*rnChrome, json.RawMessage) {
	t.Helper()
	c := rnNewChrome(t)
	c.attach()
	c.commitDocument(cacheRootURL, "https://example.test", "CACHE-L1")
	c.guardCommit()
	c.clientCommit()
	c.infoChanged(cacheRootURL, "ordinary")
	c.stopped()
	c.answerHeld(false)
	f := map[string]any{"id": "CACHE-CHILD", "parentId": rnTarget, "loaderId": "C1", "url": rnVault, "securityOrigin": "https://vault.sliccy.ai"}
	c.feed(rnEvent(rnNav, "Page.frameNavigated", map[string]any{"frame": f, "type": "Navigation"}))
	if !c.g.framesProtectedLocked(rnTarget) || c.g.sessionRefusedLocked(rnClient) {
		t.Fatal("fixture: expected usable ordinary session on a mixed page")
	}
	return c, encode(map[string]any{"frameTree": map[string]any{"frame": c.frameParams()["frame"], "childFrames": []any{map[string]any{"frame": f}}}})
}

func cacheIssue(t *testing.T, c *rnChrome, sid string, id int64, params map[string]any, tree json.RawMessage) *command {
	t.Helper()
	cmd := &command{id: id, method: protect.CacheNamesMethod, session: sid, params: params}
	v := c.g.fromCommand(cmd, id, true)
	if v.cacheNames == nil || v.forward != nil || v.cacheNames.stamp.private != rnNav {
		t.Fatalf("cache command must wait for its own private tree read: %s", v.reply)
	}
	v = c.g.afterCacheNamesRead(v.cacheNames, tree)
	if string(v.forward) != string(cmd.bytes()) || v.reply != nil {
		t.Fatalf("cache request not admitted intact: %s", v.reply)
	}
	return cmd
}

func cacheAnswer(t *testing.T, c *rnChrome, cmd *command, result json.RawMessage) message {
	t.Helper()
	v := c.g.fromBrowser(encode(message{ID: &cmd.id, SessionID: cmd.session, Result: result}))
	wire := c.g.scrub(v.forward)
	var answer message
	if json.Unmarshal(wire, &answer) != nil || answer.ID == nil || *answer.ID != cmd.id || answer.SessionID != cmd.session {
		t.Fatalf("invalid cache answer: %s", wire)
	}
	return answer
}

func TestCacheNamesPublication(t *testing.T) {
	var set struct{ Rows []json.RawMessage }
	if err := json.Unmarshal(browsers.EngineVectorsJSON(), &set); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, raw := range set.Rows {
		var id struct{ ID string }
		if err := json.Unmarshal(raw, &id); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(id.ID, "cacheNames.") {
			continue
		}
		n++
		t.Run(id.ID, func(t *testing.T) {
			var row struct {
				Method string
				Params map[string]any
				Result json.RawMessage
				Expect struct {
					Result any
					Action string
				}
			}
			if err := json.Unmarshal(raw, &row); err != nil {
				t.Fatal(err)
			}
			if row.Method != protect.CacheNamesMethod {
				t.Fatalf("unexpected method %s", row.Method)
			}
			c, tree := cacheFixture(t)
			cmd := cacheIssue(t, c, rnClient, 81, row.Params, tree)
			answer := cacheAnswer(t, c, cmd, row.Result)
			if row.Expect.Action == "refuse" {
				if answer.Error == nil || answer.Result != nil {
					t.Fatalf("want refusal, got %s", encode(answer))
				}
				return
			}
			var got any
			if json.Unmarshal(answer.Result, &got) != nil || !reflect.DeepEqual(got, row.Expect.Result) || answer.Error != nil {
				t.Fatalf("got %s, want %s", encode(answer), encode(row.Expect.Result))
			}
		})
	}
	if n != 10 {
		t.Fatalf("ran %d published cache name rows, want 10", n)
	}
	for _, mode := range []string{"missing-caches", "stale-root", "stale-child", "missing-pin", "backend-error", "contradictory-proof", "cross-session-id", "immutable-scope", "invalid-selector", "rebound-during-read", "detached", "wrong-private-root", "duplicate-frame", "new-layout-during-read"} {
		t.Run(mode, func(t *testing.T) {
			c, tree := cacheFixture(t)
			params := map[string]any{"securityOrigin": "https://example.test"}
			if mode == "invalid-selector" {
				params["extra"] = true
			}
			switch mode {
			case "invalid-selector", "contradictory-proof", "wrong-private-root", "duplicate-frame", "rebound-during-read", "new-layout-during-read":
				cmd := c.command(protect.CacheNamesMethod, params)
				r := c.g.fromCommand(cmd, cmd.id, true).cacheNames
				if r == nil {
					t.Fatal("no private read")
				}
				switch mode {
				case "contradictory-proof":
					tree = encode(map[string]any{"frameTree": map[string]any{"frame": c.frameParams()["frame"]}})
				case "wrong-private-root":
					tree = json.RawMessage(strings.Replace(string(tree), rnTarget, "UNRELATED", 1))
				case "duplicate-frame":
					tree = json.RawMessage(strings.Replace(string(tree), "CACHE-CHILD", rnTarget, 1))
				case "rebound-during-read":
					cmd.params["securityOrigin"] = "https://other.test"
				case "new-layout-during-read":
					c.feed(rnEvent(rnNav, "Page.frameAttached", map[string]any{"frameId": "NEW-FRAME", "parentFrameId": rnTarget}))
				}
				v := c.g.afterCacheNamesRead(r, tree)
				if v.forward != nil || v.reply == nil {
					t.Fatalf("invalid cache admission: %s", v.forward)
				}
				return
			}
			cmd := cacheIssue(t, c, rnClient, 77, params, tree)
			result := json.RawMessage(`{"caches":[]}`)
			switch mode {
			case "missing-caches":
				result = json.RawMessage(`{}`)
			case "stale-root":
				c.started(rnAway, "OTHER")
			case "stale-child":
				c.feed(rnEvent(rnNav, "Page.frameDetached", map[string]any{"frameId": "CACHE-CHILD", "reason": "remove"}))
			case "missing-pin":
				delete(c.g.cacheNamesCalls, callKey{cmd.session, cmd.id})
			case "detached":
				c.feed(rnEvent("", "Target.detachedFromTarget", map[string]any{"sessionId": cmd.session, "targetId": rnTarget}))
				if len(c.g.cacheNamesCalls) != 0 {
					t.Fatal("detached scope retained")
				}
				v := c.g.fromBrowser(encode(message{ID: &cmd.id, SessionID: cmd.session, Result: result}))
				if v.forward != nil {
					t.Fatalf("late reply delivered: %s", v.forward)
				}
				return
			case "backend-error":
				v := c.g.fromBrowser(encode(message{ID: &cmd.id, SessionID: cmd.session, Error: json.RawMessage(`{"code":-32000,"message":"private-cache-marker"}`)}))
				if len(v.forward) == 0 || strings.Contains(string(v.forward), "private-cache-marker") || !strings.Contains(string(v.forward), "slicc: refused:") {
					t.Fatalf("backend error forwarded: %s", v.forward)
				}
				return
			case "cross-session-id":
				const second = "OTHER-SESSION"
				c.g.sessions[second] = &session{id: second, typ: "page", target: rnTarget}
				other := cacheIssue(t, c, second, cmd.id, map[string]any{"securityOrigin": "https://other.test"}, tree)
				result = json.RawMessage(`{"caches":[{"cacheId":"a","cacheName":"a","securityOrigin":"https://example.test","storageKey":"https://example.test/"},{"cacheId":"b","cacheName":"b","securityOrigin":"https://other.test","storageKey":"https://other.test/"}]}`)
				a, b := cacheAnswer(t, c, other, result), cacheAnswer(t, c, cmd, result)
				if !strings.Contains(string(b.Result), `"cacheId":"a"`) || strings.Contains(string(b.Result), `"cacheId":"b"`) || !strings.Contains(string(a.Result), `"cacheId":"b"`) || strings.Contains(string(a.Result), `"cacheId":"a"`) {
					t.Fatalf("crossed scopes: %s %s", a.Result, b.Result)
				}
				return
			case "immutable-scope":
				params["securityOrigin"] = "https://other.test"
				result = json.RawMessage(`{"caches":[{"cacheId":"b","cacheName":"b","securityOrigin":"https://other.test","storageKey":"https://other.test/"}]}`)
				a := cacheAnswer(t, c, cmd, result)
				if string(a.Result) != `{"caches":[]}` {
					t.Fatalf("rebound cache scope: %s", a.Result)
				}
				return
			}
			answer := cacheAnswer(t, c, cmd, result)
			if answer.Result != nil || answer.Error == nil {
				t.Fatalf("want refused, got %s", encode(answer))
			}
		})
	}
}
