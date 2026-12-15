package cdp

import (
	"bytes"
	"testing"
)

const ccOrigin = "https://ordinary.test"

func (c *rnChrome) ccContext(sid string, id int, unique, frame, origin string) {
	c.feed(rnEvent(sid, "Runtime.executionContextCreated", map[string]any{"context": map[string]any{"id": id, "uniqueId": unique, "origin": origin, "name": "", "auxData": map[string]any{"frameId": frame, "isDefault": true, "type": "default"}}}))
}

func (c *rnChrome) ccBoth(method string, p map[string]any) {
	c.feed(rnEvent(rnNav, method, p))
	c.feed(rnEvent(rnClient, method, p))
}

func (c *rnChrome) ccChild(id string, context int, url, origin string) {
	c.ccBoth("Page.frameAttached", map[string]any{"frameId": id, "parentFrameId": rnTarget})
	c.ccBoth("Page.frameStartedNavigating", map[string]any{"frameId": id, "url": url, "loaderId": "L-" + id, "navigationType": "differentDocument"})
	c.ccBoth("Page.frameNavigated", map[string]any{"type": "Navigation", "frame": map[string]any{"id": id, "parentId": rnTarget, "loaderId": "L-" + id, "url": url, "securityOrigin": origin}})
	c.ccContext(rnNav, context, "CTX-"+id, id, origin)
	c.ccContext(rnClient, context, "CTX-"+id, id, origin)
	c.ccBoth("Page.frameStoppedLoading", map[string]any{"frameId": id})
}

func (c *rnChrome) ccChildren() {
	c.ccChild("CHILD-1", 11, rnAway+"/child?n=1", ccOrigin)
	c.ccChild("CHILD-2", 12, rnAway+"/child?n=2", ccOrigin)
}

func (c *rnChrome) ccTree(id int64) []byte {
	root := map[string]any{"id": rnTarget, "loaderId": c.loader, "url": c.url, "securityOrigin": c.origin, "mimeType": "text/html"}
	var kids []any
	for _, k := range []string{"CHILD-1", "CHILD-2"} {
		if c.g.frameParentOfLocked(k) == "" {
			continue
		}
		n := "1"
		if k == "CHILD-2" {
			n = "2"
		}
		kids = append(kids, map[string]any{"frame": map[string]any{"id": k, "parentId": rnTarget, "loaderId": "L-" + k, "url": rnAway + "/child?n=" + n, "securityOrigin": ccOrigin, "mimeType": "text/html"}})
	}
	tree := map[string]any{"frame": root}
	if len(kids) > 0 {
		tree["childFrames"] = kids
	}
	return encode(map[string]any{"id": id, "sessionId": rnNav, "result": map[string]any{"frameTree": tree}})
}

func (c *rnChrome) ccAnswerReads() int {
	answered := 0
	for round := 0; len(c.held) > 0 && round < 8; round++ {
		held := c.held
		c.held = nil
		for _, id := range held {
			c.feed(c.ccTree(id))
			answered++
		}
	}
	return answered
}

func (c *rnChrome) ccOutput(want bool) {
	c.t.Helper()
	raw := rnEvent(rnClient, "Runtime.consoleAPICalled", map[string]any{"type": "log", "args": []any{map[string]any{"type": "string", "value": "ordinary"}}, "executionContextId": 7})
	v := c.g.fromBrowser(raw)
	got := bytes.Equal(v.forward, raw) && bytes.Equal(c.g.scrub(raw), raw)
	if got != want || !want && (len(v.forward) != 0 || len(v.page) != 0) {
		c.t.Fatalf("root console delivery=%t, want %t", got, want)
	}
}

func TestConsoleChildFrames(t *testing.T) {
	for _, row := range []string{"children-before-read", "read-raced", "placeholder-raced", "reenabled", "raced-unanswered", "root-replaced", "protected-child", "pending-root", "navigation-raced", "read-failed"} {
		t.Run(row, func(t *testing.T) {
			c := rnNewChrome(t)
			c.attach()
			c.hold = true
			g := c.g
			nt := g.navTargets[rnTarget]
			c.ccContext(rnNav, 7, "ROOT", rnTarget, ccOrigin)
			read := func() { c.outbound(g.sampleConsoleTreeLocked(nt)) }
			client := func() { c.ccContext(rnClient, 7, "ROOT", rnTarget, ccOrigin) }
			want := true
			switch row {
			case "children-before-read":
				c.ccChildren()
				client()
				read()
			case "read-raced", "reenabled", "raced-unanswered", "read-failed":
				read()
				c.ccChildren()
				client()
			case "placeholder-raced", "root-replaced":
				client()
				read()
				c.ccChildren()
				if row == "root-replaced" {
					c.commitDocument(rnAway+"/next", ccOrigin, "L1")
					c.guardCommit()
					c.clientCommit()
				}
			case "protected-child":
				read()
				c.ccChild("CHILD-1", 11, rnAway+"/child?n=1", ccOrigin)
				c.ccChild("CHILD-2", 12, rnProtected, "https://seven.sliccy.ai")
				client()
			case "pending-root":
				c.ccChildren()
				c.started(rnAway+"/next", "L1")
				client()
				read()
			case "navigation-raced":
				read()
				c.ccChildren()
				c.started(rnProtected, "L1")
			}
			switch row {
			case "raced-unanswered":
				if len(c.held) != 1 {
					t.Fatalf("held reads %d", len(c.held))
				}
				c.feed(c.ccTree(c.held[0]))
				c.held = c.held[1:]
				want = false
			case "read-failed":
				for _, id := range c.held {
					c.feed(encode(map[string]any{"id": id, "sessionId": rnNav, "error": map[string]any{"code": -32000, "message": "Frame tree is not available"}}))
				}
				c.held = nil
				want = false
			default:
				if c.ccAnswerReads() == 0 && row != "pending-root" {
					t.Fatal("no private frame read")
				}
			}
			switch row {
			case "reenabled", "navigation-raced":
				client()
			}
			switch row {
			case "root-replaced", "protected-child", "pending-root", "navigation-raced":
				want = false
			}
			c.ccOutput(want)
			if want {
				c.legacyOutput(rnClient, true)
			}
			if row != "pending-root" {
				c.contextOutput(rnClient, 11, want)
			}
		})
	}
}
