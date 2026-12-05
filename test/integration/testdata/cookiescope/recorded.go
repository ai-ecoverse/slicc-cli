package cdp

import (
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/link"
)

type recordedRow struct {
	name, host, associated string
	hide                   bool
}

func recordedExtra(id, associated string) map[string]any {
	p := csRequestExtra(id)
	entry := csOrdinaryEntry("sample")
	entry["cookie"].(map[string]any)["domain"] = ".sliccy.ai"
	switch associated {
	case "blocked":
		entry["blockedReasons"] = []any{"DomainMismatch"}
	case "unknown":
		delete(entry, "cookie")
	case "ordinary":
		entry["cookie"].(map[string]any)["domain"] = "echo.sliccy.ai"
	}
	p["associatedCookies"] = []any{entry}
	return p
}

func recordedMessage(surface, url string) (string, map[string]any, map[string]any, string, string) {
	method, p := "Network.responseReceived", csResponse("R", url)
	r := p["response"].(map[string]any)
	field, text := "requestHeaders", "requestHeadersText"
	switch surface {
	case "request":
		method = "Network.webSocketWillSendHandshakeRequest"
		r = map[string]any{}
		p = map[string]any{"requestId": "R", "request": r}
		field, text = "headers", ""
	case "handshake":
		method = "Network.webSocketHandshakeResponseReceived"
		delete(r, "url")
		r["status"] = 101
	case "redirect", "redirect-without-extra":
		method, p = "Network.requestWillBeSent", csRequest("R", csBase+"/next")
		p["request"].(map[string]any)["headers"] = map[string]any{"Cookie": "next=blue"}
		p["redirectResponse"], p["redirectHasExtraInfo"] = r, surface == "redirect"
	case "exchange":
		method, p = "Network.signedExchangeReceived", csExchange(url, csBase, csHeaderMap("pref=small"), csHeaderMap("pref=small"))
		p["requestId"] = "R"
		r = p["info"].(map[string]any)["outerResponse"].(map[string]any)
	}
	h := map[string]any{"cOoKiE": "sample=blue", "Authorization": csAuth, "Accept": "*/*"}
	r[field] = h
	if text != "" {
		r[text] = "GET / HTTP/1.1\r\ncOoKiE: sample=blue\r\n continued\r\nAccept: */*\r\n\r\n"
	}
	return method, p, r, field, text
}

func checkRecorded(t *testing.T, got, p, r map[string]any, field, text string, hide bool) {
	t.Helper()
	h := r[field].(map[string]any)
	if hide {
		delete(h, "cOoKiE")
		if text != "" {
			r[text] = "GET / HTTP/1.1\r\nAccept: */*\r\n\r\n"
		}
	}
	csEqual(t, got, p)
}

func recordedEvent(t *testing.T, g *guard, surface, url string, hide bool) {
	t.Helper()
	method, p, r, field, text := recordedMessage(surface, url)
	checkRecorded(t, csOne(t, csSend(t, g, method, p), method), p, r, field, text, hide)
}

func TestCookieScopeRecordedOrder(t *testing.T) {
	for _, tc := range []struct{ name, first, next, verdict string }{
		{"response-finished", "response", "Network.loadingFinished", "sent"},
		{"response-failed", "response", "Network.loadingFailed", "ordinary"},
		{"redirect-next-hop", "redirect", "Network.responseReceived", "ordinary"},
		{"paused-finished", "pause", "Network.loadingFinished", "sent"},
		{"data-finished", "response", "Network.dataReceived", "ordinary"},
		{"extra-finished", "response", "Network.responseReceivedExtraInfo", "ordinary"},
		{"timeout", "response", "Network.loadingFinished", "timeout"},
		{"count", "response", "Network.loadingFinished", "count"},
		{"budget", "response", "Network.loadingFailed", "budget"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := csGuard(t)
			synctest.Test(t, func(t *testing.T) {
				id := "R"
				method, p, r, field, text := recordedMessage(tc.first, csEcho)
				ch := make(chan [][]byte, 1)
				g.flushAsync = func(_ [][]byte, msgs [][]byte) { ch <- msgs }
				if tc.first == "pause" {
					method, id = "Fetch.requestPaused", "NI1"
					res := csResponse(id, csEcho)
					res["hasExtraInfo"] = true
					csSend(t, g, "Network.responseReceived", res)
					p = csPauseEvent("I1", csEcho, csHeaderList("pref=small"))
					r, field, text = p["request"].(map[string]any), "headers", ""
					r[field] = map[string]any{"cOoKiE": "sample=blue", "Authorization": csAuth}
					csNone(t, csPause(t, g, "I1", p), method)
				} else {
					if tc.first == "response" {
						p["hasExtraInfo"] = true
					}
					csNone(t, csSend(t, g, method, p), method)
				}
				terminal := map[string]any{"requestId": id, "timestamp": 2}
				next := terminal
				switch tc.next {
				case "Network.responseReceived":
					next = csResponse(id, csBase+"/next")
				case "Network.responseReceivedExtraInfo":
					next = csResponseExtra(id)
				}
				if tc.verdict == "count" {
					g.heldRecordedCount = maxHeldExtras
				}
				if tc.verdict == "budget" {
					g.tryReserveBytes = func(int) *link.Reservation { return nil }
				}
				msgs := csSend(t, g, tc.next, next)
				if tc.verdict != "count" && tc.verdict != "budget" {
					csNone(t, msgs, tc.next)
					other := csResponse("other", csBase)
					csEqual(t, csOne(t, csSend(t, g, "Network.responseReceived", other), "Network.responseReceived"), other)
					if tc.verdict == "timeout" {
						select {
						case page := <-ch:
							msgs = csPage(t, browserVerdict{page: page})
						case <-time.After(ExtraHold + time.Second):
							t.Fatal("queue missed its deadline")
						}
					} else {
						msgs = csSend(t, g, requestExtraInfo, recordedExtra(id, tc.verdict))
					}
				}
				want := 2
				if tc.verdict == "sent" || tc.verdict == "ordinary" {
					want = 3
				}
				if len(msgs) != want || msgs[0].Method != method || msgs[1].Method != tc.next || want == 3 && msgs[2].Method != requestExtraInfo {
					t.Fatalf("want %s then %s, got %+v", method, tc.next, msgs)
				}
				checkRecorded(t, msgs[0].Params, p, r, field, text, tc.verdict != "ordinary")
				csEqual(t, msgs[1].Params, next)
			})
		})
	}
}

type recordedOrderStream struct {
	relayStream
	g      *guard
	frames chan recordedFrame
}

type recordedFrame struct {
	data   []byte
	locked bool
}

func (s *recordedOrderStream) ReserveAllocation(n int, _ bool) *link.Reservation {
	return link.ReserveLocal(n)
}

func (s *recordedOrderStream) Write(data []byte) (int, error) {
	locked := !s.g.deliveryMu.TryLock()
	if !locked {
		s.g.deliveryMu.Unlock()
	}
	s.frames <- recordedFrame{data: data[4:], locked: locked}
	return len(data), nil
}

func csOtherSession(g *guard) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.sessions["other"] = &session{id: "other", target: "P", typ: "page"}
}

func TestCookieScopeRecordedQueue(t *testing.T) {
	t.Run("delivery", func(t *testing.T) {
		g := csGuard(t)
		synctest.Test(t, func(t *testing.T) {
			stream := &recordedOrderStream{g: g, frames: make(chan recordedFrame, 2)}
			rl := &relay{g: g, s: stream}
			g.flushAsync = func(_ [][]byte, page [][]byte) {
				for _, msg := range page {
					_ = rl.writePage(msg)
				}
			}
			first, p, r, field, text := recordedMessage("response", csEcho)
			p["hasExtraInfo"] = true
			deliver := func(method string, params map[string]any) {
				t.Helper()
				if !rl.deliverBrowser(t.Context(), encode(map[string]any{"method": method, "sessionId": "S", "params": params})) {
					t.Fatal("delivery failed")
				}
			}
			deliver(first, p)
			var expired recordedFrame
			select {
			case expired = <-stream.frames:
			case <-time.After(ExtraHold + time.Second):
				t.Fatal("no timeout frame")
			}
			checkRecorded(t, csDecode(t, expired.data).Params, p, r, field, text, true)
			end := "Network.loadingFinished"
			deliver(end, map[string]any{"requestId": "R"})
			last := <-stream.frames
			if !expired.locked || !last.locked || csDecode(t, last.data).Method != end {
				t.Fatal("timer and browser delivery must serialize through the wire write")
			}
		})
	})
	t.Run("shared-deadline", func(t *testing.T) {
		g := csGuard(t)
		synctest.Test(t, func(t *testing.T) {
			ch := make(chan [][]byte, 1)
			g.flushAsync = func(_ [][]byte, msgs [][]byte) { ch <- msgs }
			start := time.Now()
			first, p, r, field, text := recordedMessage("redirect", csEcho)
			csNone(t, csSend(t, g, first, p), first)
			<-time.After(ExtraHold / 2)
			next, p2, r2, f2, t2 := recordedMessage("response", csBase)
			p2["hasExtraInfo"] = true
			csNone(t, csSend(t, g, next, p2), next)
			msgs := csSend(t, g, requestExtraInfo, recordedExtra("R", "ordinary"))
			if len(msgs) != 1 {
				t.Fatalf("want only the decided redirect, got %+v", msgs)
			}
			checkRecorded(t, csOne(t, msgs, first), p, r, field, text, false)
			end := "Network.loadingFinished"
			csNone(t, csSend(t, g, end, map[string]any{"requestId": "R"}), end)
			select {
			case page := <-ch:
				msgs = csPage(t, browserVerdict{page: page})
				if time.Since(start) != ExtraHold || len(msgs) != 3 || msgs[0].Method != next || msgs[1].Method != requestExtraInfo || msgs[2].Method != end {
					t.Fatalf("at %s got %+v", time.Since(start), msgs)
				}
				checkRecorded(t, msgs[0].Params, p2, r2, f2, t2, true)
			case <-time.After(ExtraHold + time.Second):
				t.Fatal("the queue outlived its deadline")
			}
		})
	})
	t.Run("fetch-network-id", func(t *testing.T) {
		g := csGuard(t)
		first, p, r, field, text := recordedMessage("response", csEcho)
		p["requestId"], p["hasExtraInfo"] = "NI1", true
		csNone(t, csSend(t, g, first, p), first)
		pause := csPauseEvent("I1", csEcho, nil)
		csNone(t, csPause(t, g, "I1", pause), "Fetch.requestPaused")
		msgs := csSend(t, g, requestExtraInfo, recordedExtra("NI1", "ordinary"))
		if len(msgs) != 3 || msgs[0].Method != first || msgs[1].Method != "Fetch.requestPaused" || msgs[2].Method != requestExtraInfo {
			t.Fatalf("wrong network ID or order: %+v", msgs)
		}
		checkRecorded(t, msgs[0].Params, p, r, field, text, false)
		csEqual(t, msgs[1].Params, pause)
	})
	t.Run("other-session", func(t *testing.T) {
		g := csGuard(t)
		csOtherSession(g)
		first, p, _, _, _ := recordedMessage("response", csEcho)
		p["hasExtraInfo"] = true
		csNone(t, csSend(t, g, first, p), first)
		end, params := "Network.loadingFinished", map[string]any{"requestId": "R", "timestamp": 3}
		m := map[string]any{"method": end, "params": params, "sessionId": "other"}
		csEqual(t, csOne(t, csPage(t, g.fromBrowser(encode(m))), end), params)
		csSend(t, g, requestExtraInfo, recordedExtra("R", "ordinary"))
	})
}

func TestCookieScopeRecorded(t *testing.T) {
	for _, row := range []recordedRow{
		{"host", "127.0.0.1:7002", "", true},
		{"sent", "echo.sliccy.ai", "sent", true},
		{"unknown", "echo.sliccy.ai", "unknown", true},
		{"blocked", "echo.sliccy.ai", "blocked", false},
		{"own", "echo.sliccy.ai", "ordinary", false},
		{"sign-in", "ims-na1.adobelogin.com", "", false},
	} {
		for _, surface := range []string{"request", "handshake", "response", "redirect", "exchange"} {
			t.Run(row.name+"/"+surface, func(t *testing.T) {
				g := csGuard(t)
				url := "http://" + row.host + "/"
				if surface == "request" || surface == "handshake" {
					csSend(t, g, "Network.webSocketCreated", map[string]any{"requestId": "R", "url": strings.Replace(url, "http:", "ws:", 1)})
				} else {
					csSend(t, g, "Network.requestWillBeSent", csRequest("R", url))
				}
				if row.associated != "" {
					csSend(t, g, requestExtraInfo, recordedExtra("R", row.associated))
				}
				if row.name == "sign-in" && surface == "redirect" {
					surface = "redirect-without-extra"
				}
				recordedEvent(t, g, surface, url, row.hide)
			})
		}
	}
	for _, surface := range []string{"response", "exchange"} {
		for _, kind := range []string{"sent", "ordinary"} {
			t.Run("promised/"+surface+"-"+kind, func(t *testing.T) {
				g := csGuard(t)
				method, p, r, field, text := recordedMessage(surface, csEcho)
				if surface == "exchange" {
					p["info"].(map[string]any)["hasExtraInfo"] = true
				} else {
					p["hasExtraInfo"] = true
				}
				csNone(t, csSend(t, g, method, p), method)
				got := csOne(t, csSend(t, g, requestExtraInfo, recordedExtra("R", kind)), method)
				checkRecorded(t, got, p, r, field, text, kind == "sent")
			})
		}
	}
	for _, fallback := range []string{"limit", "budget", "detach", "no-id"} {
		t.Run("fallback/"+fallback, func(t *testing.T) {
			g := csGuard(t)
			method, p, r, field, text := recordedMessage("response", csEcho)
			p["hasExtraInfo"] = true
			switch fallback {
			case "limit":
				g.heldRecordedCount = maxHeldExtras
			case "budget":
				g.tryReserveBytes = func(int) *link.Reservation { return nil }
			case "no-id":
				delete(p, "requestId")
			}
			msgs := csSend(t, g, method, p)
			if fallback == "detach" {
				csNone(t, msgs, method)
				g.mu.Lock()
				g.forgetExtrasLocked("S")
				g.mu.Unlock()
				if g.heldRecordedCount != 0 || len(g.heldRecorded) != 0 {
					t.Fatal("session teardown retained an event")
				}
				return
			}
			checkRecorded(t, csOne(t, msgs, method), p, r, field, text, true)
		})
	}
	t.Run("fallback/timeout", func(t *testing.T) {
		g := csGuard(t)
		synctest.Test(t, func(t *testing.T) {
			method, p, r, field, text := recordedMessage("response", csEcho)
			p["hasExtraInfo"] = true
			ch := make(chan [][]byte, 1)
			g.flushAsync = func(_ [][]byte, msgs [][]byte) { ch <- msgs }
			start := time.Now()
			csNone(t, csSend(t, g, method, p), method)
			select {
			case page := <-ch:
				if time.Since(start) != ExtraHold {
					t.Fatal("event released outside its deadline")
				}
				checkRecorded(t, csOne(t, csPage(t, browserVerdict{page: page}), method), p, r, field, text, true)
			case <-time.After(ExtraHold + time.Second):
				t.Fatal("deadline did not release the event")
			}
		})
	})
	t.Run("promised/two-hops", func(t *testing.T) {
		g := csGuard(t)
		method, p, r, field, text := recordedMessage("redirect", csEcho)
		csNone(t, csSend(t, g, method, p), method)
		next, p2, r2, f2, t2 := recordedMessage("response", csBase)
		p2["hasExtraInfo"] = true
		csNone(t, csSend(t, g, next, p2), next)
		first := csSend(t, g, requestExtraInfo, recordedExtra("R", "ordinary"))
		csNone(t, first, next)
		checkRecorded(t, csOne(t, first, method), p, r, field, text, false)
		second := csSend(t, g, requestExtraInfo, recordedExtra("R", "sent"))
		checkRecorded(t, csOne(t, second, next), p2, r2, f2, t2, true)
	})
	t.Run("promised/no-cookie", func(t *testing.T) {
		g := csGuard(t)
		p := csResponse("R", csEcho)
		p["hasExtraInfo"] = true
		r := p["response"].(map[string]any)
		r["requestHeaders"] = map[string]any{"Authorization": csAuth}
		method := "Network.responseReceived"
		csEqual(t, csOne(t, csSend(t, g, method, p), method), p)
	})
	t.Run("exchange/outer-hop", func(t *testing.T) {
		g := csGuard(t)
		csSend(t, g, requestExtraInfo, recordedExtra("R", "sent"))
		method, p, r, field, text := recordedMessage("exchange", csEcho)
		p["info"].(map[string]any)["hasExtraInfo"] = true
		checkRecorded(t, csOne(t, csSend(t, g, method, p), method), p, r, field, text, true)
		recordedEvent(t, g, "redirect-without-extra", csEcho, true)
		csSend(t, g, requestExtraInfo, recordedExtra("R", "ordinary"))
		recordedEvent(t, g, "response", csBase, false)
	})
	t.Run("exchange/inner-response", func(t *testing.T) {
		g := csGuard(t)
		csSend(t, g, requestExtraInfo, recordedExtra("R", "ordinary"))
		csSend(t, g, requestExtraInfo, recordedExtra("R", "sent"))
		method, p, r, field, text := recordedMessage("exchange", csEcho)
		p["info"].(map[string]any)["hasExtraInfo"] = true
		checkRecorded(t, csOne(t, csSend(t, g, method, p), method), p, r, field, text, false)
		recordedEvent(t, g, "response", csBase, true)
	})
	t.Run("pause/promised", func(t *testing.T) {
		g := csGuard(t)
		res := csResponse("NI1", csEcho)
		res["hasExtraInfo"] = true
		csSend(t, g, "Network.responseReceived", res)
		p := csPauseEvent("I1", csEcho, csHeaderList("pref=small"))
		r := p["request"].(map[string]any)
		r["headers"] = map[string]any{"cOoKiE": "sample=blue", "Accept": "*/*"}
		csNone(t, csPause(t, g, "I1", p), "Fetch.requestPaused")
		got := csOne(t, csSend(t, g, requestExtraInfo, recordedExtra("NI1", "sent")), "Fetch.requestPaused")
		checkRecorded(t, got, p, r, "headers", "", true)
	})
	t.Run("pause/promised-marked", func(t *testing.T) {
		g := csGuard(t)
		res := csResponse("NI1", csEcho)
		res["hasExtraInfo"] = true
		csSend(t, g, "Network.responseReceived", res)
		p := csPauseEvent("I1", csEcho, csHeaderList("pref=small"))
		r := p["request"].(map[string]any)
		r["headers"] = map[string]any{"Cookie": "sample=blue", "Authorization": csAuth, "Accept": "*/*"}
		csNone(t, csPause(t, g, "I1", p), "Fetch.requestPaused")
		g.markRequestLocked("S", "NI1")
		got := csOne(t, csSend(t, g, requestExtraInfo, recordedExtra("NI1", "ordinary")), "Fetch.requestPaused")
		r["headers"] = map[string]any{"Accept": "*/*"}
		p["responseHeaders"] = []any{map[string]any{"name": "X-Kept", "value": "k"}}
		csEqual(t, got, p)
		if !g.requestMarkedLocked("S", "I1") {
			t.Fatal("returned a pause without its marked request protections")
		}
	})
	t.Run("pause/request-stage", func(t *testing.T) {
		g := csGuard(t)
		csSend(t, g, requestExtraInfo, recordedExtra("NI1", "sent"))
		p := csPauseEvent("I1", csEcho, nil)
		p["request"].(map[string]any)["headers"] = map[string]any{"Cookie": "sample=blue"}
		csEqual(t, csOne(t, csPause(t, g, "I1", p), "Fetch.requestPaused"), p)
	})
	t.Run("eviction/loss-limit", func(t *testing.T) {
		g := csGuard(t)
		for i := range maxSettled + 1 {
			g.noteCookieLossLocked(requestKey{"S", strconv.Itoa(i)})
		}
		if len(g.cookieLoss) > maxSettled || g.cookieEvidenceLostLocked(requestKey{"other", "R"}) {
			t.Fatal("loss tracking exceeded its bound or affected another session")
		}
		recordedEvent(t, g, "response", csEcho, true)
	})
	t.Run("eviction/sent", func(t *testing.T) {
		g := csGuard(t)
		csSend(t, g, requestExtraInfo, recordedExtra("R", "sent"))
		for i := range maxSettled {
			g.noteURLLocked(requestKey{"S", strconv.Itoa(i)})
		}
		recordedEvent(t, g, "response", csEcho, true)
		recordedEvent(t, g, "redirect-without-extra", csEcho, true)
	})
	for _, row := range []recordedRow{{"sent", "echo.sliccy.ai", "sent", true}, {"host", "127.0.0.1:7002", "", true}, {"own", "echo.sliccy.ai", "ordinary", false}} {
		t.Run("pause/"+row.name, func(t *testing.T) {
			g := csGuard(t)
			if row.associated != "" {
				csSend(t, g, requestExtraInfo, recordedExtra("NI1", row.associated))
			}
			p := csPauseEvent("I1", "http://"+row.host+"/x", csHeaderList("pref=small"))
			r := p["request"].(map[string]any)
			r["headers"] = map[string]any{"cOoKiE": "sample=blue", "Authorization": csAuth}
			got := csOne(t, csPause(t, g, "I1", p), "Fetch.requestPaused")
			checkRecorded(t, got, p, r, "headers", "", row.hide)
		})
	}
	t.Run("hops/without-extra", func(t *testing.T) {
		g := csGuard(t)
		csSend(t, g, requestExtraInfo, recordedExtra("R", "sent"))
		recordedEvent(t, g, "redirect-without-extra", csEcho, false)
		recordedEvent(t, g, "response", csEcho, true)
	})
	t.Run("hops/bounded", func(t *testing.T) {
		var e requestEvidence
		for range 64 {
			e.noteExtra(false)
		}
		e.noteExtra(true)
		for range 64 {
			if e.withholdCookie() {
				t.Fatal("withheld an ordinary hop before the overflow")
			}
			e.nextHop()
		}
		if !e.withholdCookie() {
			t.Fatal("did not withhold the overflow hop")
		}
		e.nextHop()
		if e.withholdCookie() {
			t.Fatal("retained overflow after the final hop")
		}
	})
	t.Run("ordinary/other-request", func(t *testing.T) {
		g := csGuard(t)
		csSend(t, g, requestExtraInfo, recordedExtra("other", "sent"))
		recordedEvent(t, g, "response", csEcho, false)
	})
	t.Run("ordinary/other-session", func(t *testing.T) {
		g := csGuard(t)
		csOtherSession(g)
		csSend(t, g, requestExtraInfo, recordedExtra("R", "sent"))
		p := csResponse("R", csEcho)
		p["response"].(map[string]any)["requestHeaders"] = map[string]any{"Cookie": "sample=blue"}
		method := "Network.responseReceived"
		m := map[string]any{"method": method, "sessionId": "other", "params": p}
		csEqual(t, csOne(t, csPage(t, g.fromBrowser(encode(m))), method), p)
	})
	for _, row := range []struct {
		name, first, second string
		before              bool
	}{
		{"second-sent", "ordinary", "sent", true},
		{"first-sent", "sent", "ordinary", true},
		{"late-first", "sent", "ordinary", false},
	} {
		t.Run("hops/"+row.name, func(t *testing.T) {
			g := csGuard(t)
			csSend(t, g, "Network.requestWillBeSent", csRequest("R", csEcho))
			if row.before {
				csSend(t, g, requestExtraInfo, recordedExtra("R", row.first))
				csSend(t, g, requestExtraInfo, recordedExtra("R", row.second))
			}
			if row.before {
				recordedEvent(t, g, "redirect", csEcho, row.first == "sent")
			} else {
				method, p, r, field, text := recordedMessage("redirect", csEcho)
				csNone(t, csSend(t, g, method, p), method)
				got := csOne(t, csSend(t, g, requestExtraInfo, recordedExtra("R", row.first)), method)
				checkRecorded(t, got, p, r, field, text, true)
				csSend(t, g, requestExtraInfo, recordedExtra("R", row.second))
			}
			recordedEvent(t, g, "response", csBase, row.second == "sent")
		})
	}
}
