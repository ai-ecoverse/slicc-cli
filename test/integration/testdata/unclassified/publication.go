package cdp

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

func TestPublicationFailedRead(t *testing.T) {
	for _, row := range []struct {
		name, failed  string
		lease, refuse bool
	}{{"lease-root-protected", ucSeven, true, true}, {"lease-root-ordinary", ucOrdinary, true, true}, {"lease-ordinary-success", "", true, false}, {"remote-root-protected", ucSeven, false, true}, {"remote-root-ordinary-failure", ucOrdinary, false, false}} {
		t.Run(row.name, func(t *testing.T) {
			c := ucNew(t)
			c.page(ucOrdinary)
			c.g.leaseFrameReads = row.lease
			f := ucFrame(ucPage, "", ucOrdinary, ucOrigin, "")
			if row.failed != "" {
				f = ucFrame(ucPage, "", ucErrorDoc, "://", "")
				f["unreachableUrl"] = row.failed + "?secret"
			}
			out := c.treeReply(ucClient, ucNode(f))
			if strings.Contains(out, "refused") != row.refuse || c.g.sessionRefusedLocked(ucClient) {
				t.Fatalf("wrong frame reply/detach: %s", out)
			}
			if row.failed == ucSeven && strings.Contains(out, "secret") {
				t.Fatal("failed path was published")
			}
		})
	}
}

func TestPublicationIframeSessionTree(t *testing.T) {
	const child, sid, origin = "CROSS", "CROSS-SESSION", "https://cross.test"
	for _, method := range []string{"Page.getFrameTree", "Page.getResourceTree"} {
		t.Run(method, func(t *testing.T) {
			for _, row := range []struct {
				name, frame, parent string
				refuse              bool
			}{
				{"placed", child, ucPage, false},
				{"wrong-parent", child, "OTHER", true},
				{"wrong-root", "OTHER", ucPage, true},
			} {
				t.Run(row.name, func(t *testing.T) {
					c := ucNew(t)
					c.page(ucOrdinary)
					c.target(child, "iframe", origin+"/inner", map[string]any{"parentFrameId": ucPage})
					c.attach(sid, child, ucClient)
					id, out := c.send(sid, method, nil)
					if !strings.HasPrefix(out, "forward ") {
						t.Fatalf("ordinary iframe tree read not forwarded: %s", out)
					}
					tree := ucNode(ucFrame(row.frame, row.parent, origin+"/inner", origin, "ordinary-child"))
					if method == "Page.getResourceTree" {
						tree["resources"] = []any{}
					}
					raw := ucReply(id, sid, map[string]any{"frameTree": tree})
					got := c.feed(raw)
					want := string(raw)
					if row.refuse {
						want = string(refusal(id, sid, refusedTarget))
					}
					if !slices.Equal(got, []string{want}) {
						t.Fatalf("iframe tree reply: got %q, want %s", got, want)
					}
				})
			}
		})
	}
}

func TestPublicationFailedChildMarker(t *testing.T) {
	for _, r := range []struct {
		name, failed, origin string
		marker               map[string]any
	}{
		{"seven", ucSeven + "doc?n=private-tag#private", "://", map[string]any{"url": ucErrorDoc, "unreachableUrl": ucSevenOrig}},
		{"vault", "https://vault.sliccy.ai/doc?n=private-tag#private", "://", map[string]any{"url": ucErrorDoc, "unreachableUrl": "https://vault.sliccy.ai"}},
		{"vault-x", "http://vault-x.sliccy.ai:8085/doc?n=private", "://", map[string]any{"url": ucErrorDoc, "unreachableUrl": "http://vault-x.sliccy.ai:8085"}},
		{"preview", "http://main--seven.sliccy.ai:8085/doc?n=private", "://", map[string]any{"url": ucErrorDoc, "unreachableUrl": "http://main--seven.sliccy.ai:8085"}},
		{"own", "http://127.0.0.1:8085/doc?n=private", "://", map[string]any{"url": ucErrorDoc, "unreachableUrl": "http://127.0.0.1:8085"}},
		{"unparseable", "http://[broken/private-tag", "://", map[string]any{"url": ucErrorDoc}},
		{"executing-protected", ucSeven + "private-tag", ucSevenOrig, map[string]any{"securityOrigin": ucSevenOrig}},
		{"ordinary", ucOrdinary + "?visible", "://", nil},
	} {
		t.Run(r.name, func(t *testing.T) {
			c := ucNew(t)
			c.g.o = protect.MustNew([]string{"http://127.0.0.1:8085", ucSevenOrig, "https://vault.sliccy.ai"})
			c.page(ucOrdinary)
			f := ucFrame("CHILD", ucPage, ucErrorDoc, r.origin, "private-name")
			f["unreachableUrl"] = r.failed
			child := ucNode(f, ucNode(ucFrame("NESTED", "CHILD", ucOrdinary, ucOrigin, "private-descendant")))
			child["resources"] = []any{map[string]any{"url": ucOrdinary + "/private-resource"}}
			want := encode(child)
			if r.marker != nil {
				want = encode(map[string]any{"frame": r.marker})
			}
			raw := c.treeReply(ucClient, ucNode(ucFrame(ucPage, "", ucOrdinary, ucOrigin, ""), child))
			var reply struct {
				Result struct {
					FrameTree struct{ ChildFrames []json.RawMessage }
				}
			}
			if err := json.Unmarshal([]byte(raw), &reply); err != nil || len(reply.Result.FrameTree.ChildFrames) != 1 || string(reply.Result.FrameTree.ChildFrames[0]) != string(want) {
				t.Fatalf("failed child placeholder: got %s want %s", raw, want)
			}
		})
	}
}

func TestPublicationErrorHint(t *testing.T) {
	for _, method := range []string{"Target.getTargetInfo", "Target.getTargets"} {
		t.Run(method, func(t *testing.T) {
			c := ucNew(t)
			c.page(ucOrdinary)
			failed := ucSeven + "callback?secret"
			f := ucFrame(ucPage, "", ucErrorDoc, "://", "")
			f["unreachableUrl"] = failed
			c.frames[ucPage] = f
			c.feed(ucEvent(ucNav(ucPage), "Page.frameNavigated", map[string]any{"frame": f}))
			c.holdFrame[ucPage] = true
			info := map[string]any{"targetId": ucPage, "type": "page", "url": failed, "title": "hidden title"}
			params := map[string]any{}
			res := map[string]any{"targetInfos": []any{info}}
			if method == "Target.getTargetInfo" {
				params["targetId"] = ucPage
				res = map[string]any{"targetInfo": info}
			}
			id, s := c.send("", method, params)
			if !strings.HasPrefix(s, "forward") {
				t.Fatal(s)
			}
			out := c.feed(ucReply(id, "", res))
			if len(out) != 1 || !strings.Contains(out[0], `"title":"`+ucSevenOrig+`"`) || !strings.Contains(out[0], `"url":"`+ucSevenOrig+`"`) || strings.Contains(out[0], "secret") {
				t.Fatalf("expected both origin fields: %v", out)
			}
			if c.heldFrame[ucPage] == nil || !ucOpen(c.g.commandWait(c.command(ucClient, "Page.reload", nil))) {
				t.Fatal("metadata admitted recovery before fresh root read")
			}
			c.releaseFrame(ucPage, f)
		})
	}
}

func TestPublicationRevokedAndSealed(t *testing.T) {
	c := ucNew(t)
	c.page(ucOrdinary)
	c.feed(ucEvent(ucNav(ucPage), "Page.frameNavigated", map[string]any{"type": "BackForwardCacheRestore", "frame": ucFrame(ucPage, "", ucSeven, ucSevenOrig, "")}))
	if !slices.Contains(c.detached, ucClient) {
		t.Fatal("protected restore did not detach original client")
	}
	f := ucFrame(ucPage, "", ucErrorDoc, "://", "")
	f["unreachableUrl"] = ucSeven + "missing"
	c.frames[ucPage] = f
	c.feed(ucEvent(ucNav(ucPage), "Page.frameNavigated", map[string]any{"frame": f}))
	c.target(ucPage, "page", ucErrorDoc, nil)
	c.refused(ucClient, "Runtime.evaluate", refusedTarget)
	c.attach("FRESH", ucPage, "")
	if c.attachedSeen("FRESH") == "" {
		t.Fatal("fresh attach on sealed page was not delivered")
	}
	c.refused("FRESH", "Runtime.evaluate", refusedErrorPage)
	c.forwarded("FRESH", "Page.reload", nil)
}

func TestPublicationSetupRecovery(t *testing.T) {
	c := ucNew(t)
	c.page(ucOrdinary)
	nt := c.g.navTargets[ucPage]
	nt.historyLocked = true
	c.feed(ucEvent(ucNav(ucPage), "Fetch.requestPaused", map[string]any{"requestId": "R1", "networkId": "N1", "frameId": ucPage, "resourceType": "Document", "request": map[string]any{"url": ucSeven}}))
	if !nt.setupProtectedSeen {
		t.Fatal("blocked start did not latch setup")
	}
	f := ucFrame(ucPage, "", ucOrdinary, ucOrigin, "")
	c.holdFrame[ucPage] = true
	c.feed(ucEvent(ucNav(ucPage), "Page.frameNavigated", map[string]any{"frame": f}))
	if c.heldFrame[ucPage] == nil || !nt.setupProtectedSeen {
		t.Fatal("ordinary commit did not wait for a fresh setup confirmation")
	}
	c.releaseFrame(ucPage, f)
	c.forwarded(ucClient, "Network.setBypassServiceWorker", map[string]any{"bypass": true})
	if !nt.historyLocked {
		t.Fatal("setup changed unscoped content lock")
	}
}

func TestPublicationChildCompletion(t *testing.T) {
	for _, mode := range []string{"ordinary", "protected", "removed", "retired", "deadline"} {
		t.Run(mode, func(t *testing.T) {
			c := ucNew(t)
			c.page(ucOrdinary)
			c.client = nil
			event := func(session, method string, p map[string]any) { c.feed(ucEvent(session, method, p)) }
			event(ucClient, "Page.frameAttached", map[string]any{"frameId": "F", "parentFrameId": ucPage})
			event(ucClient, "Page.frameStartedLoading", map[string]any{"frameId": "F"})
			event(ucClient, "Page.domContentEventFired", map[string]any{"timestamp": 1})
			event(ucClient, "Page.lifecycleEvent", map[string]any{"frameId": ucPage, "name": "DOMContentLoaded"})
			if len(c.client) != 0 {
				t.Fatalf("parent completed before unresolved child: %v", c.client)
			}
			want := []string{"Page.domContentEventFired", "Page.lifecycleEvent"}
			switch mode {
			case "ordinary":
				event(ucNav(ucPage), "Page.frameNavigated", map[string]any{"frame": ucFrame("F", ucPage, ucOrdinary, ucOrigin, "")})
				event(ucClient, "Page.frameNavigated", map[string]any{"frame": ucFrame("F", ucPage, ucOrdinary, ucOrigin, "")})
				want = append([]string{"Page.frameAttached", "Page.frameStartedLoading", "Page.frameNavigated"}, want...)
			case "protected":
				event(ucNav(ucPage), "Page.frameNavigated", map[string]any{"frame": ucFrame("F", ucPage, ucSeven, ucSevenOrig, "")})
			case "removed":
				event(ucClient, "Page.frameDetached", map[string]any{"frameId": "F", "reason": "remove"})
			case "retired":
				c.g.forgetSessionLocked(ucClient)
				want = nil
			case "deadline":
				c.g.flushAsync = func(send, page [][]byte) { c.take(browserVerdict{send: send, page: page}) }
				c.g.expireRootCompletion(ucClient, c.g.frameCompletions[ucClient])
			}
			var got []string
			for _, s := range c.client {
				var m message
				if json.Unmarshal([]byte(s), &m) != nil {
					t.Fatal(s)
				}
				got = append(got, m.Method)
			}
			if !slices.Equal(got, want) || len(c.g.frameCompletions) != 0 {
				t.Fatalf("frame publication got %v want %v", got, want)
			}
		})
	}
}
