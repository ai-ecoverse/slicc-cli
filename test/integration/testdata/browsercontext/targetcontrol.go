package cdp

import "testing"

func bcNewPageCall(id int64, ctx, session string) string {
	return bcCall(id, "Target.createTarget", `{"browserContextId":"`+ctx+`","url":"about:blank"}`, session)
}

func TestBrowserContextTargetCreation(t *testing.T) {
	for _, route := range []string{"", bcBrowserSession} {
		t.Run("creation/"+route, func(t *testing.T) {
			w := bcNew(t)
			w.browserSession(1)
			w.create(4, bcBrowserSession, "{}", bcOwn)
			w.forwarded(bcCall(10, "Target.createTarget", `{"url":"about:blank"}`, route))
			w.forwarded(bcNewPageCall(11, bcOwn, route))
			w.reset()
			w.cmd(bcCall(13, "Target.createTarget", `{"url":"`+bcPageURL+`","URL":"https://seven.sliccy.ai/"}`, route))
			want := bcCall(13, "Target.createTarget", `{"url":"`+bcPageURL+`"}`, route)
			if len(w.chrome) != 1 || w.chrome[0] != want || len(w.client) != 0 {
				t.Fatalf("expected only the checked URL on the browser wire: chrome=%q client=%q", w.chrome, w.client)
			}
			w.listed(12, route, `{"browserContextIds":["`+bcOwn+`","`+bcForeign+`"],"defaultBrowserContextId":"`+bcDefault+`"}`, bcAnswer(12, `{"browserContextIds":["`+bcOwn+`"],"defaultBrowserContextId":"`+bcDefault+`"}`, route))
			for i, selector := range []string{`"` + bcForeign + `"`, `"` + bcDefault + `"`, `"` + bcShared + `"`, `""`, `null`, `3`, `{}`} {
				id := int64(20 + i)
				w.refused(id, bcCall(id, "Target.createTarget", `{"browserContextId":`+selector+`,"url":"about:blank"}`, route), route, bcSurface(t))
			}
			w.refused(30, bcCall(30, "Target.createTarget", `{"BrowserContextId":"foreign","url":"about:blank"}`, route), route, bcSurface(t))
			w.disposed(31, bcOwn, route)
			w.refused(32, bcNewPageCall(32, bcOwn, route), route, bcSurface(t))
			w.create(33, bcBrowserSession, "{}", bcSecond)
			w.forwarded(bcCall(34, "Target.detachFromTarget", `{"sessionId":"`+bcBrowserSession+`"}`, ""))
			w.refused(35, bcNewPageCall(35, bcSecond, ""), "", bcSurface(t))
		})
	}
}

func TestBrowserContextChildTargetCommands(t *testing.T) {
	w := bcNew(t)
	w.browserSession(1)
	w.create(3, "", "{}", bcOwn)
	w.nestedSession(4, bcBrowserSession, "NESTED")
	w.g.sessions[bcPageSession].parent = bcBrowserSession
	routes := []string{bcPageSession, "NESTED"}
	for _, c := range bcChildren {
		routes = append(routes, c.session)
	}
	w.g.observeAll([]targetInfo{{TargetID: "OTHER", Type: "page", URL: bcPageURL, BrowserContextID: bcShared}})
	for _, route := range routes {
		for i, f := range []struct{ method, params string }{
			{"Target.createTarget", `{"url":"about:blank"}`}, {"Target.createTarget", `{"browserContextId":"` + bcOwn + `","url":"about:blank"}`},
			{"Target.setDiscoverTargets", `{"discover":true,"filter":[{}]}`}, {"Target.getTargets", `{"filter":[{}]}`},
			{"Target.closeTarget", `{"targetId":"OTHER"}`}, {"Target.activateTarget", `{"targetId":"OTHER"}`},
			{"Target.getTargetInfo", `{"targetId":"OTHER"}`}, {"Target.closeTarget", `{"selected":true,"targetId":"OTHER"}`},
			{"Target.autoAttachRelated", `{"targetId":"OTHER","waitForDebuggerOnStart":false}`},
		} {
			id := int64(30 + i)
			w.refused(id, bcCall(id, f.method, f.params, route), route, bcSurface(t))
		}
	}
	for _, route := range []string{"", bcBrowserSession} {
		w.refused(50, bcCall(50, "Target.autoAttachRelated", `{"targetId":"OTHER","waitForDebuggerOnStart":false}`, route), route, bcSurface(t))
		w.forwarded(bcCall(51, "Target.setDiscoverTargets", `{"discover":true,"filter":[{}]}`, route))
		w.forwarded(bcCall(52, "Target.getTargets", `{"filter":[{}]}`, route))
		w.forwarded(bcCall(53, "Target.getTargetInfo", `{"targetId":"OTHER"}`, route))
		w.forwarded(bcCall(54, "Target.activateTarget", `{"targetId":"OTHER"}`, route))
		w.forwarded(bcCall(55, "Target.closeTarget", `{"targetId":"OTHER"}`, route))
	}
	for _, selector := range []string{`""`, `null`} {
		w.refused(56, `{"id":56,"method":"Target.createTarget","params":{"url":"about:blank"},"sessionId":`+selector+`}`, "", bcSurface(t))
	}
	w.forwarded(bcCall(57, "Target.getTargetInfo", "", bcPageSession))
	w.forwarded(bcCall(58, "Target.setAutoAttach", `{"autoAttach":true,"flatten":true,"waitForDebuggerOnStart":false}`, bcPageSession))
}

func TestBrowserContextTabChildControl(t *testing.T) {
	const tab = "T-TAB"
	const sid = "S-TAB"
	w := bcNew(t)
	w.g.observeAll([]targetInfo{{TargetID: tab, Type: "tab", URL: bcPageURL, BrowserContextID: bcShared}, {TargetID: "OTHER", Type: "page", URL: bcPageURL, BrowserContextID: bcShared}})
	w.g.sessions[sid] = &session{id: sid, target: tab, typ: "tab"}
	s := w.g.sessions[bcPageSession]
	s.parent = sid
	params := `{"targetId":"` + bcPage + `"}`
	for _, route := range []string{sid, s.id} {
		w.refused(1, bcCall(1, "Target.closeTarget", params, route), route, bcSurface(t))
	}
	msg := []byte(bcAttachedEvent(sid, s.id, "page", bcPage))
	s.issueAnnouncement(msg, false)
	w.g.finishPublication(w.g.beginPublication(msg, msg), true)
	w.forwarded(bcCall(2, "Target.closeTarget", params, sid))
	w.forwarded(bcCall(3, "Target.closeTarget", params, s.id))
	w.forwarded(bcCall(4, "Target.activateTarget", params, s.id))
	w.refused(5, bcCall(5, "Target.closeTarget", `{"targetId":"OTHER"}`, sid), sid, bcSurface(t))
	w.refused(6, bcCall(6, "Target.activateTarget", params, sid), sid, bcSurface(t))
	w.refused(7, bcCall(7, "Target.attachToTarget", `{"flatten":true,"targetId":"OTHER"}`, sid), sid, bcSurface(t))
	w.forwarded(bcCall(8, "Target.setAutoAttach", `{"autoAttach":true,"flatten":true,"waitForDebuggerOnStart":true}`, sid))
	w.g.targets[bcPage].gone = true
	w.refused(9, bcCall(9, "Target.closeTarget", params, sid), sid, bcSurface(t))
	w.g.targets[bcPage].gone = false
	w.g.forgetSessionLocked(s.id)
	w.refused(10, bcCall(10, "Target.closeTarget", params, sid), sid, bcSurface(t))
}
