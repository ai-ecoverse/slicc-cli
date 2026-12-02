package integration

import "testing"

func TestCDPRecordedCookiesRowsAndMutants(t *testing.T) {
	const base = "TestCookieScopeRecorded"
	const recorded = "internal/caps/cdp/recorded.go"
	sockets := []string{"request", "handshake"}
	http := []string{"response", "redirect", "exchange"}
	all := cookieScopeJoin(sockets, http)
	rows := func(names ...string) []string { return cookieScopeCross(base, names) }
	cross := func(kind string, surfaces []string) []string { return cookieScopeCross(base+"/"+kind, surfaces) }
	hops := func(names ...string) []string { return cross("hops", names) }
	hidden := cookieScopeJoin(cookieScopeCross(base, []string{"sent", "unknown", "host"}, []string{"handshake", "response", "redirect", "exchange"}), hops("first-sent", "second-sent", "without-extra"), rows("exchange/outer-hop", "exchange/inner-response", "eviction/sent", "eviction/loss-limit"))
	mutations := []cookieScopeMutation{
		{"SocketHostIgnored", cookieScopeNet, "g.urlSeen[k].source = observedCookieSocket", "g.urlSeen[k].source = observedWebSocket", cross("host", sockets), nil},
		{"RecordedHostIgnored", cookieScopeNet, "if !e.withholdCookie() && !g.o.HostOnlyCookie(protect.Host(url))", "if _ = url; !e.withholdCookie()", cross("host", http), nil},
		{"SentIgnored", cookieScopeExtra, "hide := d.sentSeven || d.sentAmbiguous", "hide := d.sentAmbiguous", cross("sent", all), rows("hops/first-sent", "hops/second-sent", "hops/without-extra", "hops/late-first", "exchange/outer-hop", "exchange/inner-response", "promised/response-sent", "promised/exchange-sent", "pause/sent", "pause/promised", "promised/two-hops")},
		{"UnknownIgnored", cookieScopeExtra, "hide := d.sentSeven || d.sentAmbiguous", "hide := d.sentSeven", cross("unknown", all), nil},
		{"BlockedIsSent", cookieScopeExtra, "hide := d.sentSeven || d.sentAmbiguous", "hide := d.seven || d.sentAmbiguous", cross("blocked", all), nil},
		{"HandshakeRequestIgnored", cookieScopeNet, "e.withholdCookie() || setCookieAmbiguous", "setCookieAmbiguous", cookieScopeCross(base, []string{"host", "sent", "unknown"}, []string{"request"}), nil},
		{"HandshakeResponseIgnored", cookieScopeNet, "changed = g.stripRecordedCookie(r, e) || changed", "changed = false", cookieScopeCross(base, []string{"host", "sent", "unknown"}, []string{"handshake"}), nil},
		{"RecordedMapIgnored", cookieScopeNet, "changed := stripHeaders(r, \"requestHeaders\", requestCookies...)", "changed := false", hidden, nil},
		{"RecordedTextIgnored", cookieScopeNet, "return stripHeaderLines(r, \"requestHeadersText\", requestCookies...) || changed", "return changed", hidden, nil},
		{"RedirectWithoutExtraUsesNextHop", cookieScopeNet, "if !promised && p[\"redirectHasExtraInfo\"] == false {", "if false {", hops("without-extra"), nil},
		{"RedirectAlwaysAdvances", cookieScopeNet, "if redirect != nil && promised {", "if redirect != nil {", hops("without-extra"), rows("sign-in/redirect")},
		{"OverflowIgnored", cookieScopeExtra, "e.overflow = true", "e.overflow = false", hops("bounded"), nil},
		{"ResponseIgnoresEvidence", cookieScopeNet, "changed := g.stripRecordedCookie(r, e)", "changed := false", cookieScopeCross(base, []string{"host", "sent", "unknown"}, []string{"response"}), rows("hops/second-sent", "hops/without-extra", "exchange/inner-response", "eviction/sent", "eviction/loss-limit")},
		{"RedirectIgnoresEvidence", cookieScopeNet, "g.stripRecordedCookie(redirect, e) || world", "false && g.stripRecordedCookie(redirect, e) || world", cookieScopeCross(base, []string{"host", "sent", "unknown"}, []string{"redirect"}), rows("hops/first-sent", "exchange/outer-hop", "eviction/sent")},
		{"ExchangeIgnoresEvidence", cookieScopeNet, "changed := g.stripRecordedCookie(outer, g.observedRequestLocked(k))", "changed := false", cookieScopeCross(base, []string{"host", "sent", "unknown"}, []string{"exchange"}), rows("exchange/outer-hop")},
		{"RedirectStaysOnFirstHop", cookieScopeNet, "g.trackEvidenceLocked(k).nextHop()", "_ = k", hops("first-sent", "second-sent", "late-first"), rows("promised/two-hops")},
		{"NoResponseWait", cookieScopeNet, `*wait = e.missing(p["hasExtraInfo"] == true)`, "*wait = 0", rows("promised/response-sent", "promised/response-ordinary"), rows("fallback/limit", "fallback/budget", "fallback/no-id", "fallback/timeout", "fallback/detach", "promised/two-hops")},
		{"NoRedirectWait", cookieScopeNet, "*wait = e.missing(true)", "*wait = 0", hops("late-first"), rows("promised/two-hops")},
		{"NoExchangeWait", cookieScopeNet, "*wait = g.observedRequestLocked(k).missing(true)", "*wait = 0", rows("promised/exchange-ordinary", "promised/exchange-sent"), nil},
		{"IgnorePendingHopCount", cookieScopeExtra, "return 1 - e.ahead", "return 1", rows("promised/two-hops"), nil},
		{"DropMarkedPause", recorded, "return g.markedRecordedPauseLocked(k.session, h.method, h.full)", "return nil", rows("pause/promised-marked"), nil},
		{"ExchangeNotCounted", cookieScopeNet, "g.trackEvidenceLocked(k).exchange = true", "g.trackEvidenceLocked(k).exchange = false", rows("exchange/outer-hop", "exchange/inner-response"), nil},
		{"UnlimitedHolds", recorded, " || g.heldRecordedCount >= maxHeldExtras", "", rows("fallback/limit"), nil},
		{"IgnoreBudget", recorded, "if g.tryReserveBytes != nil {", "if false && g.tryReserveBytes != nil {", rows("fallback/budget"), nil},
		{"DeadlineKeepsHold", recorded, "page := g.drainRecordedLocked(k, true)", "page := g.drainRecordedLocked(k, false)", rows("fallback/timeout"), nil},
		{"DetachKeepsHold", cookieScopeExtra, "g.discardRecordedLocked(session)", "_ = session", rows("fallback/detach"), nil},
		{"LostDecisionForgotten", cookieScopeExtra, "g.noteCookieLossLocked(old)", "_ = old", rows("eviction/sent"), nil},
		{"LossOverflowForgotten", cookieScopeExtra, "s.cookieLossFull = true", "s.cookieLossFull = false", rows("eviction/loss-limit"), nil},
		{"PauseIgnoresEvidence", cookieScopeNet, "if e.withholdCookie() || g.o.HostOnlyCookie(protect.Host(u)) {", "if g.o.HostOnlyCookie(protect.Host(u)) {", rows("pause/sent"), nil},
		{"PauseIgnoresHost", cookieScopeNet, "if e.withholdCookie() || g.o.HostOnlyCookie(protect.Host(u)) {", "if e.withholdCookie() {", rows("pause/host"), nil},
		{"PauseBothStages", cookieScopeNet, " && (status || failed)", " && (status || failed || !status)", rows("pause/request-stage"), nil},
		{"PauseIgnoresPromise", cookieScopeNet, "*wait = e.missing(e.promised || e.exchange)", "*wait = 0", rows("pause/promised", "pause/promised-marked"), nil},
	}
	cookieScopeSuite(t, "test/integration/testdata/cookiescope/recorded.go", "^TestCookieScopeRecorded$", 58, mutations)
}
