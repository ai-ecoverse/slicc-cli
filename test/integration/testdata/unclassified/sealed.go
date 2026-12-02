package cdp

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestUnclassifiedPopupOrigin(t *testing.T) {
	for _, r := range []struct {
		name, url, opener, origin  string
		failed, timeout, protected bool
	}{
		{"seven", "about:blank", "OP", ucSevenOrig, false, false, true}, {"vault", "about:srcdoc", "OP", "https://vault.sliccy.ai", false, false, true},
		{"read-error", "", "OP", "", true, false, false}, {"timeout", "about:blank", "OP", "", false, true, false},
		{"opaque", "about:blank", "OP", "", false, false, false}, {"noopener", "about:blank", "", "", false, false, false},
	} {
		t.Run(r.name, func(t *testing.T) {
			c := ucNew(t)
			c.g.flushAsync = func(send, page [][]byte) { c.take(browserVerdict{send: send, page: page}) }
			c.target("OP", "page", ucSeven, nil)
			info := c.target("POP", "page", r.url, map[string]any{"openerId": r.opener})
			c.client = nil
			cmd := c.command("", "Target.attachToTarget", map[string]any{"targetId": "POP", "flatten": true})
			v := c.g.fromCommand(cmd, cmd.id, true)
			if r.opener == "" {
				if v.wait != nil || v.forward == nil || len(v.send) != 0 {
					t.Fatal("no-opener page was probed or refused")
				}
				return
			}
			if v.forward != nil || !ucOpen(v.wait) || len(v.send) != 1 {
				t.Fatal("client attach was not gated on the private origin read")
			}
			id, method, sid, params := ucFields(v.send[0])
			if method != "Target.attachToTarget" || sid != "RELAY" || params["targetId"] != "POP" {
				t.Fatal("origin probe used the wrong target or session")
			}
			ev := c.g.fromBrowser(ucEvent("", "Target.attachedToTarget", map[string]any{"sessionId": "S-POP", "targetInfo": info}))
			if ev.forward != nil || len(ev.page) != 0 {
				t.Fatal("automatic attachment published during read")
			}
			priv := "ORIGIN-POP"
			en := c.g.fromBrowser(ucReply(id, sid, map[string]any{"sessionId": priv}))
			if en.forward != nil || len(en.send) != 1 {
				t.Fatal("private attachment published or failed to enable runtime")
			}
			eid, m, s, _ := ucFields(en.send[0])
			if m != "Runtime.enable" || s != priv {
				t.Fatal("default origin not requested privately")
			}
			report := func(frame, origin string, def bool) browserVerdict {
				return c.g.fromBrowser(ucEvent(priv, "Runtime.executionContextCreated", map[string]any{"context": map[string]any{"id": 42, "origin": origin, "auxData": map[string]any{"frameId": frame, "isDefault": def}}}))
			}
			report("CHILD", ucOrigin, true)
			report("POP", ucOrigin, false)
			if !ucOpen(v.wait) {
				t.Fatal("unrelated context decided the popup")
			}
			switch {
			case r.failed:
				c.take(c.g.fromBrowser(ucError(eid, priv)))
			case r.timeout:
				c.g.expirePopupRead(c.g.targets["POP"], c.g.targets["POP"].popupRead)
			default:
				c.take(report("POP", r.origin, true))
			}
			if ucOpen(v.wait) {
				t.Fatal("origin result did not settle")
			}
			after := c.g.fromCommand(cmd, cmd.id, true)
			if r.protected {
				if after.forward != nil || !strings.Contains(string(after.reply), "refused") || c.g.sessions["S-POP"] != nil || c.attachedSeen("S-POP") != "" {
					t.Fatal("popup with protected default origin admitted")
				}
				return
			}
			if after.forward == nil || c.g.sessions["S-POP"] == nil {
				t.Fatal("non-protected popup not attachable")
			}
			if r.failed || r.timeout {
				c.refused("S-POP", "Runtime.evaluate", refusedSealed)
				c.refused("S-POP", "Page.captureScreenshot", refusedSealed)
				c.forwarded("S-POP", "Page.navigate", map[string]any{"url": ucOrdinary})
				c.forwarded("", "Target.closeTarget", map[string]any{"targetId": "POP"})
				c.forwarded("", "Target.getTargets", nil)
			} else {
				c.forwarded("S-POP", "Runtime.evaluate", map[string]any{"expression": "1"})
			}
		})
	}
}

func TestUnclassifiedSealed(t *testing.T) {
	for _, r := range []struct {
		name, failed string
		sealed       bool
	}{{"protected", ucSeven + "callback?private-token", true}, {"rejected", "http://[broken/private-token", true}, {"ordinary", ucOrdinary + "?private-token", false}} {
		t.Run(r.name, func(t *testing.T) {
			c := ucNew(t)
			c.page(ucOrdinary)
			f := ucFrame(ucPage, "", ucErrorDoc, "://", "")
			f["unreachableUrl"] = r.failed
			c.frames[ucPage] = f
			c.feed(ucEvent(ucNav(ucPage), "Page.frameNavigated", map[string]any{"frame": f}))
			c.target(ucPage, "page", ucErrorDoc, nil)
			if c.g.targets[ucPage].protected || c.g.sessionRefusedLocked(ucClient) {
				t.Fatal("failed destination detached the existing session")
			}
			c.attach("FRESH", ucPage, "")
			if c.attachedSeen("FRESH") == "" || c.g.sessionRefusedLocked("FRESH") || c.g.held["FRESH"] != nil {
				t.Fatal("fresh attach hidden or held on error document")
			}
			for _, m := range []string{"Runtime.evaluate", "DOM.getDocument", "Page.captureScreenshot"} {
				cmd := c.command("FRESH", m, nil)
				v := c.g.fromCommand(cmd, cmd.id, true)
				reason := refusedErrorPage
				if r.name == "rejected" {
					reason = refusedSealed
				}
				if r.sealed && (v.forward != nil || string(v.reply) != string(refusal(cmd.id, cmd.session, reason))) || !r.sealed && v.forward == nil {
					t.Fatalf("%s: %s %s", m, v.forward, v.reply)
				}
			}
			if r.sealed {
				reason := refusedErrorPage
				if r.name == "rejected" {
					reason = refusedSealed
				}
				c.refused("FRESH", "Page.resetNavigationHistory", reason)
			} else {
				c.forwarded("FRESH", "Page.resetNavigationHistory", nil)
			}
			for _, m := range []string{"Page.reload", "Page.close", "Page.navigate"} {
				params := map[string]any{}
				if m == "Page.navigate" {
					params["url"] = ucOrdinary
				}
				c.forwarded("FRESH", m, params)
			}
			cmd := c.command("FRESH", "Page.getFrameTree", nil)
			v := c.g.fromCommand(cmd, cmd.id, true)
			raw := v.reply
			if v.forward != nil {
				ans := ucReply(cmd.id, "FRESH", map[string]any{"frameTree": ucNode(f)})
				out := c.feed(ans)
				if len(out) > 0 {
					raw = []byte(out[0])
				}
			}
			if !strings.Contains(string(raw), ucPage) || r.sealed && strings.Contains(string(raw), "private-token") {
				t.Fatalf("unsafe or unavailable root metadata: %s", raw)
			}
		})
	}
}

func TestUnclassifiedRedirectExtraMetadata(t *testing.T) {
	c := ucNew(t)
	c.page(ucOrdinary)
	for _, url := range []string{"https://seven.sliccy.ai/auth/callback?code=fixture%2Fmarker", "https://vault.sliccy.ai/oauth/callback#access_token=fixture%2Fmarker"} {
		origin := strings.SplitN(url, "/", 4)
		bare := strings.Join(origin[:3], "/")
		pairs := func(u string) map[string]any {
			return map[string]any{"Location": u, "Content-Location": u, "Refresh": "0;url=" + u, "Link": "<" + u + ">; rel=preconnect"}
		}
		rawheaders := func(u string) string {
			return fmt.Sprintf("HTTP/1.1 302 Found\r\nLocation: %s\r\nContent-Location: %s\r\nRefresh: 0;url=%s\r\nLink: <%s>; rel=preconnect\r\n\r\n", u, u, u, u)
		}
		c.feed(ucEvent(ucClient, "Network.loadingFinished", map[string]any{"requestId": "REQ"}))
		got := c.feed(ucEvent(ucClient, "Network.responseReceivedExtraInfo", map[string]any{"requestId": "REQ", "statusCode": 302, "headers": pairs(url), "headersText": rawheaders(url)}))
		if len(got) != 1 {
			t.Fatalf("expected one extra-info event, got %d", len(got))
		}
		var m struct {
			Params struct {
				Headers     map[string]any
				HeadersText string
			}
		}
		if json.Unmarshal([]byte(got[0]), &m) != nil {
			t.Fatal("invalid response")
		}
		if strings.Contains(got[0], "fixture") {
			t.Fatal("marker was not removed")
		}
		for k, want := range pairs(bare) {
			if m.Params.Headers[k] != want {
				t.Errorf("%s = %q, want %q", k, m.Params.Headers[k], want)
			}
		}
		if m.Params.HeadersText != rawheaders(bare) {
			t.Errorf("headersText got %q", m.Params.HeadersText)
		}
	}
}
