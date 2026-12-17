package cdp

import (
	"encoding/json"
	"strings"
	"testing"
)

const (
	osHostURL  = "https://seven.sliccy.ai/private/inbox?thread=os-secret"
	osMarker   = "os-srcdoc-text"
	osChild    = "IF"
	osChildOne = "CLIENT-IF"
	osChildTwo = "CLIENT-IF-2"
)

func osChrome(t *testing.T, frameOrigin, contextOrigin string) *ucChrome {
	t.Helper()
	c := ucNew(t)
	c.target("SEVEN", "page", osHostURL, nil)
	c.frames[osChild] = ucFrame(osChild, "SEVEN", "about:srcdoc", frameOrigin, "")
	info := c.target(osChild, "iframe", "about:srcdoc", map[string]any{"parentFrameId": "SEVEN"})
	reader := c.brReader(osChild)
	if reader == "NO-READER" {
		t.Fatal("the srcdoc child of the protected page was not read")
	}
	c.feed(ucEvent(reader, "Runtime.executionContextCreated", map[string]any{"context": map[string]any{"id": 71, "origin": contextOrigin, "auxData": map[string]any{"frameId": osChild, "isDefault": true}}}))
	child := c.g.targets[osChild]
	if child.originProbe != nil || !child.originChecked || child.protected {
		t.Fatalf("own-origin read did not settle the child as ordinary: probe=%t checked=%t protected=%t", child.originProbe != nil, child.originChecked, child.protected)
	}
	c.feed(ucEvent("", "Target.targetCreated", map[string]any{"targetInfo": info}))
	c.osAttach(t, osChildOne)
	return c
}

func (c *ucChrome) osAttach(t *testing.T, session string) {
	t.Helper()
	cmd := c.command("", "Target.attachToTarget", map[string]any{"targetId": osChild, "flatten": true})
	if v := c.g.fromCommand(cmd, cmd.id, true); v.forward == nil {
		t.Fatalf("attach to the opaque child was not forwarded: reply=%s", v.reply)
	}
	c.attach(session, osChild, "")
	c.feed(ucReply(cmd.id, "", map[string]any{"sessionId": session}))
	if c.g.sessions[session] == nil || c.g.sessionRefusedLocked(session) {
		t.Fatalf("child session %s is not usable", session)
	}
}

func osDocument(documentURL, baseURL string, kids ...map[string]any) map[string]any {
	text := map[string]any{"nodeId": 5, "backendNodeId": 15, "nodeType": 3, "nodeName": "#text", "localName": "", "nodeValue": osMarker}
	p := map[string]any{"nodeId": 4, "backendNodeId": 14, "nodeType": 1, "nodeName": "P", "localName": "p", "nodeValue": "", "childNodeCount": 1, "children": []any{text}, "attributes": []any{}}
	body := []any{p}
	for _, k := range kids {
		body = append(body, k)
	}
	html := map[string]any{"nodeId": 2, "backendNodeId": 12, "nodeType": 1, "nodeName": "HTML", "localName": "html", "nodeValue": "", "childNodeCount": 1, "attributes": []any{}, "children": []any{
		map[string]any{"nodeId": 3, "backendNodeId": 13, "nodeType": 1, "nodeName": "BODY", "localName": "body", "nodeValue": "", "childNodeCount": len(body), "attributes": []any{}, "children": body},
	}}
	return map[string]any{"nodeId": 1, "backendNodeId": 11, "nodeType": 9, "nodeName": "#document", "localName": "", "nodeValue": "", "childNodeCount": 1, "children": []any{html}, "documentURL": documentURL, "baseURL": baseURL, "xmlVersion": "", "compatibilityMode": "NoQuirksMode"}
}

func osNestedFrame(documentURL, baseURL string) map[string]any {
	doc := map[string]any{"nodeId": 7, "backendNodeId": 17, "nodeType": 9, "nodeName": "#document", "localName": "", "nodeValue": "", "childNodeCount": 0, "children": []any{}, "documentURL": documentURL, "baseURL": baseURL, "xmlVersion": "", "compatibilityMode": "NoQuirksMode"}
	return map[string]any{"nodeId": 6, "backendNodeId": 16, "nodeType": 1, "nodeName": "IFRAME", "localName": "iframe", "nodeValue": "", "childNodeCount": 0, "attributes": []any{"srcdoc", ""}, "frameId": "NESTED", "contentDocument": doc}
}

func (c *ucChrome) osRead(t *testing.T, session string, root map[string]any) (string, int64) {
	t.Helper()
	id, out := c.send(session, "DOM.getDocument", map[string]any{"depth": -1, "pierce": true})
	if !strings.HasPrefix(out, "forward ") {
		t.Fatalf("DOM.getDocument on %s was not forwarded: %s", session, out)
	}
	before := len(c.client)
	c.feed(ucReply(id, session, map[string]any{"root": root}))
	var got []string
	for _, m := range c.client[before:] {
		if mid, _, s, _ := ucFields([]byte(m)); mid == id && s == session {
			got = append(got, m)
		}
	}
	if len(got) != 1 {
		t.Fatalf("DOM.getDocument on %s: got %q", session, c.client[before:])
	}
	return got[0], id
}

func (c *ucChrome) osForwarded(t *testing.T, session, method string, params map[string]any) {
	t.Helper()
	if _, out := c.send(session, method, params); !strings.HasPrefix(out, "forward ") {
		t.Errorf("%s on %s: want forwarded, got %s", method, session, out)
	}
}

func osRefusal(out string, id int64, session string) bool {
	return out == string(refusal(id, session, refusedTarget))
}

func TestOpaqueSrcdocChild(t *testing.T) {
	t.Run("sandboxed/dom-read", func(t *testing.T) {
		c := osChrome(t, "://", "null")
		out, id := c.osRead(t, osChildOne, osDocument("about:srcdoc", osHostURL))
		if osRefusal(out, id, osChildOne) {
			t.Errorf("DOM.getDocument on the opaque srcdoc child was refused: %s", out)
		} else {
			var reply struct {
				Result struct {
					Root map[string]any `json:"root"`
				} `json:"result"`
			}
			if err := json.Unmarshal([]byte(out), &reply); err != nil || reply.Result.Root == nil {
				t.Fatalf("DOM.getDocument reply: %v %s", err, out)
			}
			if got := reply.Result.Root["baseURL"]; got != ucSevenOrig {
				t.Errorf("baseURL = %v, want the bare origin %s", got, ucSevenOrig)
			}
			if got := reply.Result.Root["documentURL"]; got != "about:srcdoc" {
				t.Errorf("documentURL = %v, want about:srcdoc", got)
			}
			if strings.Contains(out, "/private") || strings.Contains(out, "os-secret") {
				t.Errorf("reply carries the protected page's path or query: %s", out)
			}
			if !strings.Contains(out, osMarker) {
				t.Errorf("reply lost the child's own content: %s", out)
			}
		}
		if c.g.targets[osChild].childDocDOMBlocked {
			t.Errorf("the opaque srcdoc child was marked DOM-blocked")
		}
		c.osForwarded(t, osChildOne, "Page.getFrameTree", nil)
		c.osAttach(t, osChildTwo)
		c.osForwarded(t, osChildTwo, "Page.getFrameTree", nil)
		c.osForwarded(t, osChildTwo, "DOM.getDocument", map[string]any{"depth": -1, "pierce": true})
		host := c.command("", "Target.attachToTarget", map[string]any{"targetId": "SEVEN", "flatten": true})
		if v := c.g.fromCommand(host, host.id, true); string(v.reply) != string(refusal(host.id, "", refusedTarget)) {
			t.Errorf("attach to the protected host was not refused: reply=%s forward=%s", v.reply, v.forward)
		}
	})
	t.Run("sandboxed/protected-document", func(t *testing.T) {
		c := osChrome(t, "://", "null")
		if out, id := c.osRead(t, osChildOne, osDocument(osHostURL, osHostURL)); !osRefusal(out, id, osChildOne) {
			t.Fatalf("a protected document in the opaque child was published: %s", out)
		}
	})
	t.Run("sandboxed/blank-root", func(t *testing.T) {
		c := osChrome(t, "://", "null")
		if out, id := c.osRead(t, osChildOne, osDocument("about:blank", osHostURL)); !osRefusal(out, id, osChildOne) {
			t.Fatalf("an inherited about:blank root was published: %s", out)
		}
	})
	t.Run("sandboxed/nested-inherited", func(t *testing.T) {
		c := osChrome(t, "://", "null")
		root := osDocument("about:srcdoc", osHostURL, osNestedFrame("about:srcdoc", osHostURL))
		if out, id := c.osRead(t, osChildOne, root); !osRefusal(out, id, osChildOne) {
			t.Fatalf("an unverified nested inherited document was published: %s", out)
		}
	})
	t.Run("sandboxed/nested-protected", func(t *testing.T) {
		c := osChrome(t, "://", "null")
		root := osDocument("about:srcdoc", osHostURL, osNestedFrame(osHostURL, osHostURL))
		if out, id := c.osRead(t, osChildOne, root); !osRefusal(out, id, osChildOne) {
			t.Fatalf("a nested protected document was published: %s", out)
		}
	})
	t.Run("ordinary-origin", func(t *testing.T) {
		c := osChrome(t, ucOrigin, ucOrigin)
		if out, id := c.osRead(t, osChildOne, osDocument("about:srcdoc", osHostURL)); !osRefusal(out, id, osChildOne) {
			t.Fatalf("a srcdoc child without a verified opaque origin was published: %s", out)
		}
	})
	t.Run("inherited-srcdoc", func(t *testing.T) {
		c := ucNew(t)
		c.target("SEVEN", "page", osHostURL, nil)
		c.frames[osChild] = ucFrame(osChild, "SEVEN", "about:srcdoc", ucSevenOrig, "")
		c.target(osChild, "iframe", "about:srcdoc", map[string]any{"parentFrameId": "SEVEN"})
		if !c.g.targets[osChild].protected || c.g.opaqueSrcdocLocked(c.g.targets[osChild]) {
			t.Fatal("a srcdoc child in its parent's protected origin was not protected")
		}
		cmd := c.command("", "Target.attachToTarget", map[string]any{"targetId": osChild, "flatten": true})
		if v := c.g.fromCommand(cmd, cmd.id, true); string(v.reply) != string(refusal(cmd.id, "", refusedTarget)) {
			t.Fatalf("attach to the inherited srcdoc child was not refused: reply=%s forward=%s", v.reply, v.forward)
		}
	})
	t.Run("unread-child", func(t *testing.T) {
		c := ucNew(t)
		c.page(ucOrdinary)
		info := c.target(osChild, "iframe", "about:srcdoc", map[string]any{"parentFrameId": ucPage})
		if c.g.targets[osChild].originProbe != nil || c.g.targets[osChild].originChecked {
			t.Fatal("srcdoc with an ordinary parent was read")
		}
		c.feed(ucEvent("", "Target.targetCreated", map[string]any{"targetInfo": info}))
		c.osAttach(t, osChildOne)
		if out, id := c.osRead(t, osChildOne, osDocument("about:srcdoc", osHostURL)); !osRefusal(out, id, osChildOne) {
			t.Fatalf("a srcdoc child without a verified opaque origin was published: %s", out)
		}
	})
}
