package cdp

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"
)

const (
	soExtension = "chrome-extension://abcdefghijklmnopabcdefghijklmnop/"
	soVault     = "https://vault.sliccy.ai/"
)

var soHop = ucOrigin + "/hop?to=" + url.QueryEscape(soVault+"theme.css?n=final")

func soOrdinary(t *testing.T) *ucChrome {
	t.Helper()
	c := ucNew(t)
	c.g.flushAsync = func(send, page [][]byte) { c.take(browserVerdict{send: send, page: page}) }
	c.page(ucOrdinary)
	for _, domain := range []string{"Page", "Network", "DOM", "CSS"} {
		c.forwarded(ucClient, domain+".enable", nil)
	}
	return c
}

func (c *ucChrome) soAnnounced(session, id, u, sourceMap, frame string) map[string]any {
	c.t.Helper()
	mark := len(c.client)
	c.feed(ucEvent(session, "CSS.styleSheetAdded", map[string]any{"header": map[string]any{"styleSheetId": id, "sourceURL": u, "sourceMapURL": sourceMap, "origin": "regular", "isInline": false, "frameId": frame}}))
	for _, raw := range c.client[mark:] {
		_, method, sid, params := ucFields([]byte(raw))
		header, _ := params["header"].(map[string]any)
		if sid == session && method == "CSS.styleSheetAdded" && header["styleSheetId"] == id {
			return header
		}
	}
	return nil
}

func (c *ucChrome) soSheet(session, id, u, frame string) bool {
	c.t.Helper()
	return c.soAnnounced(session, id, u, "", frame) != nil
}

func (c *ucChrome) soMedia(session, id, u string) any {
	c.t.Helper()
	call, out := c.send(session, "CSS.getMatchedStylesForNode", map[string]any{"nodeId": 1})
	if !strings.HasPrefix(out, "forward ") {
		c.t.Fatalf("matched styles not forwarded: %s", out)
	}
	media := map[string]any{"text": "screen", "source": "linkedSheet", "sourceURL": u}
	rule := map[string]any{"styleSheetId": id, "origin": "regular", "selectorList": map[string]any{"text": "body"}, "media": []any{media}}
	mark := len(c.client)
	c.feed(ucReply(call, session, map[string]any{"matchedCSSRules": []any{map[string]any{"rule": rule, "matchingSelectors": []any{0}}}}))
	for _, raw := range c.client[mark:] {
		var m struct {
			Result struct {
				Rules []struct {
					Rule struct {
						Media []map[string]any `json:"media"`
					} `json:"rule"`
				} `json:"matchedCSSRules"`
			} `json:"result"`
		}
		if json.Unmarshal([]byte(raw), &m) == nil && len(m.Result.Rules) == 1 && len(m.Result.Rules[0].Rule.Media) == 1 {
			return m.Result.Rules[0].Rule.Media[0]["sourceURL"]
		}
	}
	return nil
}

func (c *ucChrome) soText(session, id string) bool {
	c.t.Helper()
	_, out := c.send(session, "CSS.getStyleSheetText", map[string]any{"styleSheetId": id})
	return strings.HasPrefix(out, "forward ")
}

func (c *ucChrome) soChanged(session, id string) bool {
	c.t.Helper()
	mark := len(c.client)
	c.feed(ucEvent(session, "CSS.styleSheetChanged", map[string]any{"styleSheetId": id}))
	return recoverySaw(c.client[mark:], session, "CSS.styleSheetChanged")
}

func (c *ucChrome) soChain(urls ...string) {
	c.t.Helper()
	p := map[string]any{"requestId": "SHEET", "type": "Stylesheet", "frameId": ucPage, "loaderId": "L0", "request": map[string]any{"url": urls[0]}}
	c.feed(ucEvent(ucNav(ucPage), "Network.requestWillBeSent", p))
	for i, u := range urls[1:] {
		p["request"] = map[string]any{"url": u}
		p["redirectResponse"] = map[string]any{"url": urls[i], "status": 302}
		c.feed(ucEvent(ucNav(ucPage), "Network.requestWillBeSent", p))
	}
}

func (c *ucChrome) soWithheld(session, id, u, frame string) {
	c.t.Helper()
	if c.soSheet(session, id, u, frame) {
		c.t.Error("the sheet was announced")
	}
	if c.soText(session, id) {
		c.t.Error("the sheet text was readable")
	}
}

func TestSheetOwnerOrdinary(t *testing.T) {
	const ordinaryMap = ucOrigin + "/theme.css.map"
	for _, row := range []struct {
		name, url, sourceMap, wantURL, wantMap string
		chain                                  []string
	}{
		{name: "plain", url: ucOrigin + "/theme.css?k=v", sourceMap: ordinaryMap, wantURL: ucOrigin + "/theme.css?k=v", wantMap: ordinaryMap},
		{name: "seven", url: ucSeven + "theme.css?k=v#f", sourceMap: ordinaryMap, wantURL: ucSevenOrig},
		{name: "vault", url: soVault + "theme.css?n=1", sourceMap: soVault + "theme.css.map", wantURL: "https://vault.sliccy.ai"},
		{name: "blob", url: "blob:" + soVault + "07183497-5cef-49cb-a500-31325cf8646b", wantURL: "https://vault.sliccy.ai"},
		{name: "redirect", url: soHop, sourceMap: ordinaryMap, wantURL: ucOrigin, chain: []string{soHop, soVault + "theme.css?n=final"}},
		{name: "hop", url: ucOrigin + "/theme.css", sourceMap: ordinaryMap, wantURL: ucOrigin, chain: []string{ucOrigin + "/theme.css", ucSeven + "hop", ucOrigin + "/final.css"}},
		{name: "source-map", url: ucOrigin + "/theme.css?k=v", sourceMap: ucSeven + "theme.css.map?k=v", wantURL: ucOrigin},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := soOrdinary(t)
			if len(row.chain) != 0 {
				c.soChain(row.chain...)
			}
			header := c.soAnnounced(ucClient, "S1", row.url, row.sourceMap, ucPage)
			if header == nil {
				t.Fatal("the sheet on the ordinary page was not announced")
			}
			if header["sourceURL"] != row.wantURL || header["sourceMapURL"] != row.wantMap {
				t.Errorf("announced sourceURL %v and sourceMapURL %v, want %q and %q", header["sourceURL"], header["sourceMapURL"], row.wantURL, row.wantMap)
			}
			if got := c.soMedia(ucClient, "S1", row.url); got != row.wantURL {
				t.Errorf("matched rule media sourceURL %v, want %q", got, row.wantURL)
			}
			if !c.soText(ucClient, "S1") {
				t.Error("the sheet text was not readable")
			}
			if !c.soChanged(ucClient, "S1") {
				t.Error("the sheet change was withheld")
			}
		})
	}
}

func TestSheetOwnerURL(t *testing.T) {
	for _, row := range []struct {
		name, url, frame string
		chain            []string
	}{
		{name: "extension", url: soExtension + "theme.css", frame: ucPage},
		{name: "file", url: "file:///theme.css", frame: ucPage},
		{name: "browser", url: "chrome://settings/theme.css", frame: ucPage},
		{name: "extension-redirect", url: ucOrigin + "/theme.css", frame: ucPage, chain: []string{ucOrigin + "/theme.css", soExtension + "theme.css"}},
		{name: "unknown-frame", url: ucSeven + "theme.css", frame: "OTHER-FRAME"},
		{name: "no-frame", url: ucSeven + "theme.css"},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := soOrdinary(t)
			if len(row.chain) != 0 {
				c.soChain(row.chain...)
			}
			c.soWithheld(ucClient, "S1", row.url, row.frame)
			if c.soChanged(ucClient, "S1") {
				t.Error("the sheet change was announced")
			}
		})
	}
}

func TestSheetOwnerWithheld(t *testing.T) {
	t.Run("protected-child", func(t *testing.T) {
		c := soOrdinary(t)
		c.target("SO-SEVEN-IF", "iframe", ucSeven, map[string]any{"parentFrameId": ucPage})
		if !c.g.paintLockedLocked(ucPage) {
			t.Fatal("the protected child did not lock the page")
		}
		if c.soSheet(ucClient, "S1", ucSeven+"theme.css", ucPage) {
			t.Error("the sheet was announced")
		}
	})
	t.Run("locked", func(t *testing.T) {
		c := soOrdinary(t)
		c.feed(ucEvent(ucNav(ucPage), "Fetch.requestPaused", map[string]any{"frameId": ucPage, "resourceType": "Document", "requestId": "NEXT", "request": map[string]any{"url": ucSeven + "other"}}))
		if !c.g.lockedContentEventsLocked(ucClient) {
			t.Fatal("the page did not lock")
		}
		c.soWithheld(ucClient, "S1", ucSeven+"theme.css", ucPage)
	})
	t.Run("sealed", func(t *testing.T) {
		c := ucNew(t)
		nav := ucNav(ucPage)
		const client = "SO-SEALED"
		start, failed := "data:text/html,ordinary", ucSeven+"blocked"
		c.frames[ucPage] = ucFrame(ucPage, "", start, "://", "")
		c.page(start)
		c.feed(ucEvent(nav, "Page.frameStartedNavigating", map[string]any{"frameId": ucPage, "url": failed, "loaderId": "FAIL", "navigationType": "differentDocument"}))
		c.feed(ucEvent(nav, "Fetch.requestPaused", map[string]any{"requestId": "DENIED", "frameId": ucPage, "resourceType": "Document", "request": map[string]any{"url": failed}}))
		root := ucFrame(ucPage, "", ucErrorDoc, "://", "")
		root["loaderId"], root["unreachableUrl"] = "FAIL", failed
		c.frames[ucPage] = root
		c.feed(ucEvent(nav, "Page.frameNavigated", map[string]any{"frame": root}))
		c.target(ucPage, "page", failed, nil)
		c.feed(ucEvent(nav, "Page.frameStoppedLoading", map[string]any{"frameId": ucPage}))
		c.attach(client, ucPage, "")
		for _, domain := range []string{"Page", "DOM", "CSS"} {
			c.forwarded(client, domain+".enable", nil)
		}
		if c.g.sealedSessionLocked(client) == nil {
			t.Fatal("the page was not sealed")
		}
		c.soWithheld(client, "S1", ucSeven+"theme.css", ucPage)
	})
	t.Run("protected-page", func(t *testing.T) {
		c := ucNew(t)
		c.target(ucPage, "page", ucSeven+"app", nil)
		c.attach(ucClient, ucPage, "")
		c.soWithheld(ucClient, "S1", ucSeven+"theme.css", ucPage)
	})
}

func TestSheetOwnerOpaque(t *testing.T) {
	for _, method := range []string{"Runtime.evaluate", "Runtime.callFunctionOn"} {
		t.Run(method, func(t *testing.T) {
			c := soOrdinary(t)
			if c.soAnnounced(ucClient, "S1", soVault+"theme.css?k=v", "", ucPage) == nil {
				t.Fatal("the sheet on the ordinary page was not announced")
			}
			call, out := c.send(ucClient, method, map[string]any{"expression": "1", "functionDeclaration": "function(){}", "objectId": "1", "returnByValue": true})
			if !strings.HasPrefix(out, "forward ") {
				t.Fatalf("%s not forwarded: %s", method, out)
			}
			value := map[string]any{"styleSheetId": "S1", "sourceURL": soVault + "theme.css?k=v", "other": map[string]any{"styleSheetId": "example", "sourceURL": soVault + "page.css?k=v"}}
			want, _ := json.Marshal(value)
			mark := len(c.client)
			c.feed(ucReply(call, ucClient, map[string]any{"result": map[string]any{"type": "object", "value": value}}))
			for _, raw := range c.client[mark:] {
				var m struct {
					Result struct {
						Result struct {
							Value json.RawMessage `json:"value"`
						} `json:"result"`
					} `json:"result"`
				}
				if json.Unmarshal([]byte(raw), &m) == nil && m.Result.Result.Value != nil {
					var got, w any
					_ = json.Unmarshal(m.Result.Result.Value, &got)
					_ = json.Unmarshal(want, &w)
					g, _ := json.Marshal(got)
					w2, _ := json.Marshal(w)
					if string(g) != string(w2) {
						t.Errorf("the by-value result changed to %s, want %s", g, w2)
					}
					return
				}
			}
			t.Fatal("the by-value result did not reach the client")
		})
	}
}

func TestSheetOwnerFull(t *testing.T) {
	c := soOrdinary(t)
	for i := range maxAssets {
		c.g.noteCutSheetLocked(ucClient, "F"+itoa(int64(i)), true)
	}
	c.soChain(ucOrigin+"/theme.css", ucSeven+"hop", ucOrigin+"/final.css?k=v")
	header := c.soAnnounced(ucClient, "S1", ucOrigin+"/final.css?k=v", ucOrigin+"/theme.css.map", ucPage)
	if header == nil {
		t.Fatal("the sheet on the ordinary page was not announced")
	}
	if header["sourceURL"] != ucOrigin || header["sourceMapURL"] != "" {
		t.Errorf("announced sourceURL %v and sourceMapURL %v after the cut sheets filled, want %q and none", header["sourceURL"], header["sourceMapURL"], ucOrigin)
	}
}
