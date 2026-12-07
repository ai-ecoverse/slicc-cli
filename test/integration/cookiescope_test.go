package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

const (
	cookieScopeFixture = "test/integration/testdata/cookiescope/regression.go"
	cookieScopeTest    = "internal/caps/cdp/cookie_scope_test.go"
	cookieScopeRun     = "^TestCookieScope"
	cookieScopeRows    = 549
	cookieScopeNet     = "internal/caps/cdp/guard_net.go"
	cookieScopeExtra   = "internal/caps/cdp/extra.go"
	cookieScopePlant   = "internal/caps/cdp/guard_plant.go"
	cookieScopeBrowser = "internal/caps/cdp/guard_browser.go"
)

type cookieScopeMutation struct {
	name, file, anchor, replacement string
	named, incidental               []string
}

var (
	cookieScopeSurfaces  = []string{"response", "redirect", "extra-map", "extra-text", "paused-list", "early-hints", "exchange-outer", "exchange-inner", "socket-map", "socket-text"}
	cookieScopeDomains   = []string{"seven-host", "parent", "bare-parent-upper", "trailing-dot", "quoted", "vault", "zone-apex", "seven-ip", "second-domain", "second-line"}
	cookieScopeAmbiguous = []string{"ambiguous", "control-character"}
	cookieScopeLines     = append(append([]string{}, cookieScopeDomains...), cookieScopeAmbiguous...)
	cookieScopeOrdinary  = []string{"host-only", "own-domain", "adobe", "sign-in", "zone-sibling", "deletion", "two-lines"}
	cookieScopePlants    = []string{"fulfill", "fulfill-binary", "continue-response", "continue-response-binary"}
	cookieScopeFetchDom  = []string{"seven-host", "parent", "bare-parent-upper", "trailing-dot", "quoted", "second-domain", "vault", "zone-apex", "zone-apex-bare", "parent-on-apex", "ipv6-domain", "seven-ip", "set-cookie2", "second-header"}
	cookieScopeFetchHost = []string{"host-only-seven-ip", "host-only-seven-ip-https", "empty-domain-seven-ip", "nbsp-name", "nel-name", "empty-last", "empty-first"}
	cookieScopeFetchOpen = []string{"host-only-zone-apex", "host-only-zone-apex-https", "host-only-shared-parent", "empty-domain-shared-parent"}
	cookieScopeBlind     = []string{"finished-only/request", "finished-only/response", "failed-only/request", "failed-only/response", "forgotten-session/request", "expired/request", "expired/response", "expired-seen/request", "expired-seen/response", "no-request-id/request", "no-request-id/response"}
	cookieScopeUnclass   = []string{"domain-missing", "domain-not-a-string", "domain-empty", "domain-dot", "domain-space", "domain-non-ascii", "authority-port", "empty-label", "edge-hyphen", "bad-bracket", "long-label", "invalid-alabel", "repeated-dot", "partition-opaque", "partition-opaque-not-bool", "partition-not-a-site", "partition-not-http", "partition-object-without-site", "partition-site-not-a-string", "partition-not-a-key", "partition-nested"}
	cookieScopeAssocBad  = []string{"entry-not-an-object", "entry-without-cookie-or-line", "cookie-not-an-object", "cookie-unclassified-domain", "cookie-opaque-partition", "cookie-partition-not-a-site"}
	cookieScopePartBad   = []string{"opaque", "opaque-not-bool", "key-not-a-site", "key-not-http", "key-object-without-site", "key-not-a-key", "key-protected-site", "key-protected-string", "partitioned-map", "partitioned-text", "cross-site", "unknown-ancestor", "malformed-exemption"}
)

func cookieScopeCross(prefix string, parts ...[]string) []string {
	out := []string{prefix}
	for _, part := range parts {
		var next []string
		for _, head := range out {
			for _, p := range part {
				next = append(next, head+"/"+p)
			}
		}
		out = next
	}
	return out
}

func cookieScopeJoin(sets ...[]string) []string {
	var out []string
	for _, s := range sets {
		out = append(out, s...)
	}
	return out
}

func cookieScopeResponses(kind string, surfaces, lines []string) []string {
	return cookieScopeCross("TestCookieScope/"+kind+"/Responses", surfaces, lines)
}

func cookieScopeRowsOf(test string, names ...string) []string {
	var rows []string
	for _, name := range names {
		kind, row, _ := strings.Cut(name, "/")
		rows = append(rows, "TestCookieScope/"+kind+"/"+test+"/"+row)
	}
	return rows
}

func cookieScopeFetch(lines []string) []string {
	return cookieScopeCross("TestCookieScope/protected-first/Fetch", lines, cookieScopePlants)
}

func cookieScopeMutations() []cookieScopeMutation {
	rawParent := cookieScopeResponses("protected-first", []string{"response-text", "redirect-text"}, []string{"parent"})
	text := cookieScopeRowsOf("HeadersText", "protected-first/lf-protected-domain", "protected-first/lf-ambiguous", "protected-first/cr-protected-domain", "protected-first/fold-ordinary", "protected-first/fold-named-ordinary", "protected-first/named-fold-value")
	return []cookieScopeMutation{
		{
			name: "ResponseKeyAlwaysUsed", file: cookieScopeNet,
			anchor: "return responseCookiesMatch(p, cookieLinePartitioned)", replacement: "return true",
			named: cookieScopeRowsOf("Partition", "ordinary/c7-control"),
		},
		{
			name: "PartitionLinesIgnored", file: cookieScopeNet,
			anchor: "return responseCookiesMatch(p, cookieLinePartitioned)", replacement: "return false",
			named: cookieScopeRowsOf("Partition", "protected-first/partitioned-map", "protected-first/partitioned-text"),
		},
		{
			name: "PartitionAncestorIgnored", file: cookieScopeNet,
			anchor: "if key[\"hasCrossSiteAncestor\"] != false {", replacement: "if false && key[\"hasCrossSiteAncestor\"] != false {",
			named: cookieScopeRowsOf("Partition", "protected-first/cross-site", "protected-first/unknown-ancestor"),
		},
		{
			name: "PartitionRecordsIgnored", file: cookieScopeNet,
			anchor: "!ok || len(list) != 0", replacement: "false && (!ok || len(list) != 0)",
			named: cookieScopeRowsOf("Partition", "protected-first/key-protected-site", "protected-first/malformed-exemption"),
		},
		{
			name: "CookieTrimUnicode", file: "internal/caps/cdp/guard_cookielines.go",
			anchor: "return strings.Trim(s, \" \\t\")", replacement: "return strings.TrimSpace(s)",
			named: cookieScopeFetch([]string{"nbsp-name", "nel-name", "nbsp-value", "nel-quoted-value"}),
		},
		{
			name: "EmptyDomainIgnored", file: "internal/caps/cdp/guard_cookielines.go",
			anchor: "domains.hostOnly = true", replacement: "domains.hostOnly = false",
			named: cookieScopeFetch([]string{"empty-first", "empty-last"}),
		},
		{
			name: "UnderscoreRejected", file: "internal/caps/cdp/guard_cookielines.go",
			anchor: " || c == '_'", replacement: "",
			named: cookieScopeJoin(cookieScopeRowsOf("Records", "ordinary/underscore", "protected-first/reply"), cookieScopeResponses("ordinary", []string{"response"}, []string{"underscore"}), cookieScopeCross("TestCookieScope/ordinary/Fetch", []string{"underscore"}, cookieScopePlants)),
		},
		{
			name: "LoopbackAlwaysProtected", file: "internal/protect/protect.go",
			anchor: "return host != \"\" && (o.URL", replacement: "return host == \"127.0.0.1\" || host != \"\" && (o.URL",
			named: cookieScopeRowsOf("ProtectedHost", "ordinary/unconfigured-loopback"),
		},
		{
			name: "EarlyHintsUnhandled", file: cookieScopeBrowser,
			anchor:      "\t\"Network.responseReceivedEarlyHints\":         (*guard).earlyHintsEvent,\n",
			replacement: "",
			named:       cookieScopeJoin(cookieScopeResponses("protected-first", []string{"early-hints"}, cookieScopeLines), cookieScopeRowsOf("EarlyHints", "protected-first/seven-url", "protected-first/unseen-request", "protected-first/no-request-id")),
		},
		{
			name: "SignedExchangeUnhandled", file: cookieScopeBrowser,
			anchor:      "\t\"Network.signedExchangeReceived\":             (*guard).signedExchangeEvent,\n",
			replacement: "",
			named:       cookieScopeJoin(cookieScopeResponses("protected-first", []string{"exchange-outer", "exchange-inner"}, cookieScopeLines), cookieScopeRowsOf("SignedExchange", "protected-first/seven-outer", "protected-first/seven-inner", "protected-first/unseen-no-url")),
		},
		{
			name: "EarlyHintsMarkedKept", file: cookieScopeNet,
			anchor:      "if g.requestMarkedLocked(k.session, k.request) || g.observedRequestLocked(k).source == 0 || g.setCookieGuarded(p[\"headers\"]) {",
			replacement: "if g.observedRequestLocked(k).source == 0 || g.setCookieGuarded(p[\"headers\"]) {",
			named:       cookieScopeRowsOf("EarlyHints", "protected-first/seven-url"),
		},
		{
			name: "EarlyHintsUnseenKept", file: cookieScopeNet,
			anchor:      "if g.requestMarkedLocked(k.session, k.request) || g.observedRequestLocked(k).source == 0 || g.setCookieGuarded(p[\"headers\"]) {",
			replacement: "if g.requestMarkedLocked(k.session, k.request) || g.setCookieGuarded(p[\"headers\"]) {",
			named:       cookieScopeRowsOf("EarlyHints", "protected-first/unseen-request", "protected-first/no-request-id"),
		},
		{
			name: "EarlyHintsLinesKept", file: cookieScopeNet,
			anchor:      "if g.requestMarkedLocked(k.session, k.request) || g.observedRequestLocked(k).source == 0 || g.setCookieGuarded(p[\"headers\"]) {",
			replacement: "if g.requestMarkedLocked(k.session, k.request) || g.observedRequestLocked(k).source == 0 {",
			named:       cookieScopeResponses("protected-first", []string{"early-hints"}, cookieScopeLines),
		},
		{
			name: "ExchangeInnerURLIgnored", file: cookieScopeNet,
			anchor:      "if g.o.Loaded(u) || g.o.Loaded(inner) {",
			replacement: "if g.o.Loaded(u) || false && g.o.Loaded(inner) {",
			named:       cookieScopeRowsOf("SignedExchange", "protected-first/seven-inner"),
		},
		{
			name: "ExchangeMarkedOpen", file: cookieScopeNet,
			anchor:      "\t\tif g.requestMarkedLocked(k.session, k.request) {\n\t\t\tchanged := stripResponse(outer)\n",
			replacement: "\t\tif false {\n\t\t\tchanged := stripResponse(outer)\n",
			named:       cookieScopeRowsOf("SignedExchange", "protected-first/seven-outer", "protected-first/seven-inner"),
		},
		{
			name: "ExchangeMarkedInnerKept", file: cookieScopeNet,
			anchor:      "\t\t\treturn true, stripHeaders(header, \"responseHeaders\", responseCookies...) || changed, nil\n",
			replacement: "\t\t\treturn true, changed, nil\n",
			named:       cookieScopeRowsOf("SignedExchange", "protected-first/seven-outer", "protected-first/seven-inner"),
		},
		{
			name: "ExchangeOuterLinesKept", file: cookieScopeNet,
			anchor:      "} else if g.responseGuarded(outer) {",
			replacement: "} else if false {",
			named:       cookieScopeResponses("protected-first", []string{"exchange-outer"}, cookieScopeLines),
		},
		{
			name: "ExchangeOuterUnseenKept", file: cookieScopeNet,
			anchor:      "if g.observedRequestLocked(k).source == 0 {\n\t\t\tchanged = stripResponse(outer)",
			replacement: "if false {\n\t\t\tchanged = stripResponse(outer)",
			named:       cookieScopeRowsOf("SignedExchange", "protected-first/unseen-no-url"),
		},
		{
			name: "ExchangeInnerLinesKept", file: cookieScopeNet,
			anchor:      "if g.observedRequestLocked(k).source == 0 || g.setCookieGuarded(header[\"responseHeaders\"]) {",
			replacement: "if g.observedRequestLocked(k).source == 0 {",
			named:       cookieScopeResponses("protected-first", []string{"exchange-inner"}, cookieScopeLines),
		},
		{
			name: "ExchangeInnerUnseenKept", file: cookieScopeNet,
			anchor:      "if g.observedRequestLocked(k).source == 0 || g.setCookieGuarded(header[\"responseHeaders\"]) {",
			replacement: "if g.setCookieGuarded(header[\"responseHeaders\"]) {",
			named:       cookieScopeRowsOf("SignedExchange", "protected-first/unseen-no-url"),
		},
		{
			name: "ExchangeURLNotNoted", file: cookieScopeNet,
			anchor:      "\t\tif u != \"\" {\n\t\t\tg.noteURLLocked(k)\n\t\t}\n",
			replacement: "",
			named:       cookieScopeResponses("ordinary", []string{"exchange-outer", "exchange-inner"}, cookieScopeOrdinary),
			incidental:  cookieScopeJoin(cookieScopeResponses("protected-first", []string{"exchange-outer"}, cookieScopeLines), cookieScopeResponses("protected-first", []string{"exchange-inner"}, cookieScopeLines)),
		},
		{
			name: "LFNotALineEnd", file: cookieScopeNet,
			anchor:      "\t\tif c != '\\r' && c != '\\n' {\n",
			replacement: "\t\tif c != '\\r' {\n",
			named:       cookieScopeRowsOf("HeadersText", "protected-first/seven-lf", "protected-first/seven-mixed", "protected-first/lf-protected-domain", "protected-first/lf-ambiguous", "protected-first/request-text-lf"),
		},
		{
			name: "CRNotALineEnd", file: cookieScopeNet,
			anchor:      "\t\tif c != '\\r' && c != '\\n' {\n",
			replacement: "\t\tif c != '\\n' {\n",
			named:       cookieScopeRowsOf("HeadersText", "protected-first/seven-lone-cr", "protected-first/cr-protected-domain"),
			incidental: cookieScopeJoin(
				cookieScopeResponses("ordinary", []string{"extra-text", "socket-text"}, cookieScopeOrdinary),
				cookieScopeRowsOf("HeadersText", "ordinary/fold-other-header", "ordinary/crlf", "protected-first/seven-last-line"),
				cookieScopeRowsOf("Partition", "ordinary/key-object", "ordinary/key-string", "ordinary/key-null", "ordinary/opaque-false", "ordinary/c7-control"),
				cookieScopeRowsOf("SignedExchange", "ordinary/seen-no-url"),
				cookieScopeRowsOf("Unseen", "ordinary/seen-request/response"),
				cookieScopeResponses("protected-first", []string{"socket-text"}, cookieScopeDomains),
				cookieScopeRowsOf("Wire", "protected-first/blockedCookies-object", "protected-first/blockedCookies-null", "protected-first/exemptedCookies-object", "protected-first/exemptedCookies-null", "ordinary/blockedCookies-absent", "ordinary/exemptedCookies-absent", "ordinary/handshake-response", "ordinary/idp-reads/ims-na1.adobelogin.com", "ordinary/idp-reads/ims-na1-stg1.adobelogin.com"),
				rawParent,
			),
		},
		{
			name: "FoldNotDropped", file: cookieScopeNet,
			anchor:      "dropping = headerLineNamed(l.text, names) || dropping && headerFolded(l.text)",
			replacement: "dropping = headerLineNamed(l.text, names)",
			named:       cookieScopeRowsOf("HeadersText", "protected-first/seven-fold", "protected-first/fold-ordinary", "protected-first/request-text-fold"),
			incidental:  cookieScopeRowsOf("HeadersText", "protected-first/named-fold-value"),
		},
		{
			name: "FoldNameKept", file: cookieScopeNet,
			anchor:      "dropping = headerLineNamed(l.text, names) || dropping && headerFolded(l.text)",
			replacement: "dropping = !headerFolded(l.text) && headerLineNamed(l.text, names) || dropping && headerFolded(l.text)",
			named:       cookieScopeRowsOf("HeadersText", "protected-first/seven-fold-named", "protected-first/fold-named-ordinary"),
			incidental:  cookieScopeRowsOf("HeadersText", "protected-first/named-fold-value"),
		},
		{
			name: "FoldAfterCookieMissed", file: cookieScopeNet,
			anchor:      "if headerFolded(l.text) || i+1 < len(lines) && headerFolded(lines[i+1].text) {",
			replacement: "if headerFolded(l.text) || false && i+1 < len(lines) && headerFolded(lines[i+1].text) {",
			named:       cookieScopeRowsOf("HeadersText", "protected-first/fold-ordinary"),
		},
		{
			name: "FoldedCookieMissed", file: cookieScopeNet,
			anchor:      "if headerFolded(l.text) || i+1 < len(lines) && headerFolded(lines[i+1].text) {",
			replacement: "if i+1 < len(lines) && headerFolded(lines[i+1].text) {",
			named:       cookieScopeRowsOf("HeadersText", "protected-first/fold-named-ordinary"),
		},
		{
			name: "SeparatorRewritten", file: cookieScopeNet,
			anchor:      "\t\t\tb.WriteString(kept[i-1].end)\n",
			replacement: "\t\t\tb.WriteString(\"\\r\\n\")\n",
			named:       cookieScopeRowsOf("HeadersText", "protected-first/seven-lf", "protected-first/seven-lone-cr", "protected-first/lf-protected-domain", "protected-first/lf-ambiguous", "protected-first/cr-protected-domain", "protected-first/request-text-lf"),
		},
		{
			name: "TextLinesIgnored", file: cookieScopeNet,
			anchor:      "(setCookieMatch(r[\"headers\"], bad) || setCookieLinesMatch(r, \"headersText\", bad))",
			replacement: "(setCookieMatch(r[\"headers\"], bad))",
			named:       cookieScopeJoin(cookieScopeResponses("protected-first", []string{"extra-text", "socket-text"}, cookieScopeLines), text),
			incidental:  cookieScopeJoin(cookieScopeRowsOf("Wire", "protected-first/not-text"), rawParent, cookieScopeRowsOf("Partition", "protected-first/partitioned-text")),
		},
		{
			name: "UnseenForwarded", file: cookieScopeExtra,
			anchor:      "if g.observedRequestLocked(k).source == 0 || marked && !g.requestMarkedLocked(k.session, k.request) {",
			replacement: "if marked && !g.requestMarkedLocked(k.session, k.request) {",
			named:       cookieScopeRowsOf("Unseen", "protected-first/finished-only/request", "protected-first/finished-only/response", "protected-first/failed-only/request", "protected-first/failed-only/response", "protected-first/forgotten-session/request"),
			incidental:  cookieScopeRowsOf("Wire", "protected-first/saturated-request", "protected-first/saturated-response"),
		},
		{
			name: "ExpiredFiltered", file: cookieScopeExtra,
			anchor:      "if g.observedRequestLocked(k).source == 0 || marked && !g.requestMarkedLocked(k.session, k.request) {",
			replacement: "if g.observedRequestLocked(k).source == 0 {",
			named:       cookieScopeRowsOf("Unseen", "protected-first/expired-seen/request"),
			incidental:  cookieScopeRowsOf("Unseen", "protected-first/expired-seen/response"),
		},
		{
			name: "RequestURLNotNoted", file: cookieScopeNet,
			anchor:      "\t\tif u != \"\" {\n\t\t\tg.noteURLLocked(requestKey{m.SessionID, id})\n\t\t}\n\t\tif !g.requestMarkedLocked(m.SessionID, id) {\n\t\t\tk := requestKey{m.SessionID, id}\n\t\t\te := g.redirectEvidenceLocked(k, p, redirect, wait)",
			replacement: "\t\tif !g.requestMarkedLocked(m.SessionID, id) {\n\t\t\tk := requestKey{m.SessionID, id}\n\t\t\te := g.redirectEvidenceLocked(k, p, redirect, wait)",
			named:       cookieScopeJoin(cookieScopeRowsOf("Unseen", "ordinary/seen-request-failed/request"), cookieScopeResponses("ordinary", []string{"early-hints"}, cookieScopeOrdinary), cookieScopeRowsOf("SignedExchange", "ordinary/seen-no-url")),
		},
		{
			name: "ResponseURLNotNoted", file: cookieScopeNet,
			anchor:      "\t\tif u != \"\" {\n\t\t\tg.noteURLLocked(requestKey{m.SessionID, id})\n\t\t}\n\t\tif !g.requestMarkedLocked(m.SessionID, id) {\n\t\t\tk := requestKey{m.SessionID, id}\n\t\t\tif e := g.urlSeen[k]",
			replacement: "\t\tif !g.requestMarkedLocked(m.SessionID, id) {\n\t\t\tk := requestKey{m.SessionID, id}\n\t\t\tif e := g.urlSeen[k]",
			named:       cookieScopeRowsOf("Unseen", "ordinary/seen-response/request"),
			incidental:  cookieScopeJoin(cookieScopeRowsOf("Wire", "protected-first/associatedCookies-object", "protected-first/associatedCookies-null", "protected-first/blockedCookies-object", "protected-first/blockedCookies-null", "protected-first/exemptedCookies-object", "protected-first/exemptedCookies-null"), cookieScopeRowsOf("Wire", "ordinary/associatedCookies-absent", "ordinary/blockedCookies-absent", "ordinary/exemptedCookies-absent", "ordinary/blocked-opaque")),
		},
		{
			name: "PauseURLNotNoted", file: cookieScopeNet,
			anchor:      "\t\t\tg.noteURLLocked(requestKey{m.SessionID, other})\n",
			replacement: "",
			named:       cookieScopeRowsOf("Unseen", "ordinary/seen-pause/request"),
		},
		{
			name: "SocketURLNotNoted", file: cookieScopeNet,
			anchor:      "\t\tif u != \"\" && id != \"\" {\n\t\t\tk := requestKey{m.SessionID, id}\n\t\t\tg.noteURLLocked(k)\n\t\t\tif m.Method == \"Network.webSocketCreated\" {\n\t\t\t\tg.urlSeen[k].source = observedWebSocket\n\t\t\t\tif g.o.HostOnlyCookie(protect.Host(u)) {\n\t\t\t\t\tg.urlSeen[k].source = observedCookieSocket\n\t\t\t\t}\n\t\t\t}\n\t\t}\n",
			replacement: "",
			named:       cookieScopeRowsOf("Unseen", "ordinary/seen-socket/request"),
			incidental:  cookieScopeJoin(cookieScopeRowsOf("Wire", "ordinary/handshake-request", "ordinary/handshake-response"), cookieScopeResponses("ordinary", []string{"socket-map", "socket-text"}, cookieScopeOrdinary), cookieScopeResponses("protected-first", []string{"socket-map", "socket-text"}, cookieScopeDomains)),
		},
		{
			name: "ForgetKeepsURLs", file: cookieScopeExtra,
			anchor:      "\tfor k := range g.urlSeen {\n\t\tif k.session == session {\n\t\t\tdelete(g.urlSeen, k)\n\t\t}\n\t}\n",
			replacement: "",
			named:       cookieScopeRowsOf("Unseen", "protected-first/forgotten-session/request"),
		},
		{
			name: "URLsUnbounded", file: cookieScopeExtra,
			anchor:      "\tfor len(g.urlSeenOrder) > maxSettled {\n",
			replacement: "\tfor false && len(g.urlSeenOrder) > maxSettled {\n",
			named:       cookieScopeRowsOf("Unseen", "protected-first/seen-bound"),
		},
		{
			name: "BlindListsKept", file: cookieScopeExtra,
			anchor:      "\t\t\tp[k] = []any{}\n",
			replacement: "\t\t\t_ = p\n",
			named:       cookieScopeCross("TestCookieScope/protected-first/Unseen", cookieScopeBlind),
			incidental:  cookieScopeRowsOf("Wire", "protected-first/saturated-request", "protected-first/saturated-response"),
		},
		{
			name: "BlindRequestKept", file: cookieScopeExtra,
			anchor:      "\t\tchanged = stripHeaders(p, \"headers\", requestCredentials...)\n",
			replacement: "\t\tchanged = false\n",
			named:       cookieScopeRowsOf("Unseen", "protected-first/finished-only/request", "protected-first/failed-only/request", "protected-first/forgotten-session/request", "protected-first/expired/request", "protected-first/expired-seen/request", "protected-first/no-request-id/request"),
			incidental:  cookieScopeRowsOf("Wire", "protected-first/saturated-request"),
		},
		{
			name: "BlindResponseMapKept", file: cookieScopeExtra,
			anchor:      "\t\tchanged = stripHeaders(p, \"headers\", responseCookies...)\n",
			replacement: "\t\tchanged = false\n",
			named:       cookieScopeRowsOf("Unseen", "protected-first/finished-only/response", "protected-first/failed-only/response", "protected-first/expired/response", "protected-first/expired-seen/response", "protected-first/no-request-id/response"),
			incidental:  cookieScopeRowsOf("Wire", "protected-first/saturated-response"),
		},
		{
			name: "BlindResponseTextKept", file: cookieScopeExtra,
			anchor:      "\t\tchanged = stripHeaderLines(p, \"headersText\", responseCookies...) || changed\n",
			replacement: "",
			named:       cookieScopeRowsOf("Unseen", "protected-first/finished-only/response", "protected-first/failed-only/response", "protected-first/expired/response", "protected-first/expired-seen/response", "protected-first/no-request-id/response"),
			incidental:  cookieScopeRowsOf("Wire", "protected-first/saturated-response"),
		},
		{
			name: "CookieListShapeKept", file: cookieScopeNet,
			anchor:      "\tif !ok {\n\t\treturn []any{}\n\t}\n",
			replacement: "\tif !ok {\n\t\treturn v\n\t}\n",
			named:       cookieScopeRowsOf("Records", "protected-first/list-not-a-list", "protected-first/list-a-string"),
			incidental:  cookieScopeRowsOf("Records", "protected-first/null-list"),
		},
		{
			name: "CookieNilListed", file: cookieScopeBrowser,
			anchor:      "if cookies, present := res[\"cookies\"]; present {",
			replacement: "if cookies := res[\"cookies\"]; true {",
			named:       cookieScopeRowsOf("Records", "ordinary/no-list"),
		},
		{
			name: "CookieEntryShapeKept", file: cookieScopeNet,
			anchor:      "if !ok || protected || unknown {",
			replacement: "if ok && (protected || unknown) {",
			named:       cookieScopeRowsOf("Records", "protected-first/entry-not-an-object", "protected-first/entry-null", "protected-first/reply"),
		},
		{
			name: "CookieUnclassifiedKept", file: cookieScopeNet,
			anchor:      "if !ok || protected || unknown {",
			replacement: "if !ok || protected || false && unknown {",
			named:       cookieScopeJoin(cookieScopeCross("TestCookieScope/protected-first/Records", cookieScopeUnclass), cookieScopeRowsOf("Records", "protected-first/reply")),
		},
		{
			name: "PartitionOpaqueBoolOnly", file: cookieScopeNet,
			anchor:      "\tif opaque, has := m[opaqueKey]; has && opaque != false {\n",
			replacement: "\tif opaque, _ := m[opaqueKey].(bool); opaque {\n",
			named:       cookieScopeJoin(cookieScopeRowsOf("Records", "protected-first/partition-opaque-not-bool", "protected-first/reply"), cookieScopeRowsOf("Partition", "protected-first/opaque-not-bool")),
		},
		{
			name: "PartitionOpaqueIgnored", file: cookieScopeNet,
			anchor:      "\tif opaque, has := m[opaqueKey]; has && opaque != false {\n",
			replacement: "\tif opaque, has := m[opaqueKey]; false && has && opaque != false {\n",
			named:       cookieScopeJoin(cookieScopeRowsOf("Records", "protected-first/partition-opaque", "protected-first/partition-opaque-not-bool", "protected-first/reply"), cookieScopeRowsOf("Partition", "protected-first/opaque", "protected-first/opaque-not-bool"), cookieScopeRowsOf("Associated", "protected-first/request/cookie-opaque-partition", "protected-first/blocked/cookie-opaque-partition")),
			incidental:  cookieScopeRowsOf("Wire", "ordinary/blocked-opaque"),
		},
		{
			name: "PartitionMissingUnclassified", file: cookieScopeNet,
			anchor:      "\tpk := m[key]\n\tif pk == nil {\n\t\treturn false\n\t}\n",
			replacement: "\tpk := m[key]\n",
			named:       cookieScopeRowsOf("Records", "ordinary/partition-null"),
			incidental: cookieScopeJoin(
				cookieScopeRowsOf("Partition", "protected-first/partitioned-map", "protected-first/partitioned-text", "protected-first/cross-site", "protected-first/unknown-ancestor", "protected-first/malformed-exemption", "ordinary/c7-control"),
				cookieScopeCross("TestCookieScope/protected-first/Associated", []string{"request", "blocked"}, cookieScopeAssocBad),
				cookieScopeRowsOf("Associated", "ordinary/request/cookie", "ordinary/request/cookie-and-line"),
				cookieScopeRowsOf("HeadersText", "ordinary/crlf", "ordinary/fold-other-header", "ordinary/lf", "ordinary/lone-cr"),
				cookieScopeRowsOf("Partition", "ordinary/key-null", "ordinary/key-object", "ordinary/key-string", "ordinary/opaque-false"),
				cookieScopeRowsOf("Records", "ordinary/underscore", "ordinary/dotted-parent", "ordinary/host", "ordinary/ip", "ordinary/ipv6", "ordinary/alabel", "protected-first/ipv4-alias", "protected-first/ipv6-alias", "ordinary/opaque-false", "ordinary/upper-trailing-dot", "protected-first/entry-not-an-object", "protected-first/entry-null", "protected-first/protected-partition", "protected-first/seven-domain", "protected-first/reply"),
				cookieScopeCross("TestCookieScope/protected-first/Records", cookieScopeUnclass),
				cookieScopeJoin(cookieScopeRowsOf("Wire", "ordinary/blocked-opaque", "ordinary/blockedCookies-absent", "ordinary/exemptedCookies-absent", "ordinary/idp-reads/ims-na1.adobelogin.com", "ordinary/idp-reads/ims-na1-stg1.adobelogin.com"), cookieScopeRowsOf("Wire", "protected-first/blockedCookies-object", "protected-first/blockedCookies-null", "protected-first/exemptedCookies-object", "protected-first/exemptedCookies-null")),
				cookieScopeResponses("ordinary", []string{"extra-map", "extra-text"}, cookieScopeOrdinary),
				cookieScopeRowsOf("Unseen", "ordinary/seen-pause/request", "ordinary/seen-request/request", "ordinary/seen-request/response", "ordinary/seen-request-failed/request", "ordinary/seen-response/request", "ordinary/seen-socket/request"),
			),
		},
		{
			name: "PartitionObjectUnread", file: cookieScopeNet,
			anchor:      "\tif m, ok := pk.(map[string]any); ok {\n\t\tpk = m[\"topLevelSite\"]\n\t}\n",
			replacement: "",
			named:       cookieScopeJoin(cookieScopeRowsOf("Records", "ordinary/partition-object", "protected-first/reply"), cookieScopeRowsOf("Associated", "ordinary/request/partitioned"), cookieScopeRowsOf("Partition", "ordinary/key-object")),
			incidental:  cookieScopeRowsOf("Partition", "ordinary/c7-control"),
		},
		{
			name: "PartitionSchemeUnchecked", file: cookieScopeNet,
			anchor:      "\treturn site, s == \"http\" || s == \"https\"\n",
			replacement: "\treturn site, s != \"\"\n",
			named:       cookieScopeJoin(cookieScopeRowsOf("Records", "protected-first/partition-not-http", "protected-first/reply"), cookieScopeRowsOf("Partition", "protected-first/key-not-http")),
		},
		{
			name: "PartitionSiteUnparsed", file: cookieScopeNet,
			anchor:      "\treturn site, s == \"http\" || s == \"https\"\n",
			replacement: "\treturn site, s == \"http\" || s == \"https\" || true\n",
			named:       cookieScopeJoin(cookieScopeRowsOf("Records", "protected-first/partition-not-a-site", "protected-first/partition-not-http", "protected-first/partition-object-without-site", "protected-first/partition-site-not-a-string", "protected-first/partition-not-a-key", "protected-first/partition-nested", "protected-first/reply"), cookieScopeRowsOf("Partition", "protected-first/key-not-a-site", "protected-first/key-not-http", "protected-first/key-object-without-site", "protected-first/key-not-a-key"), cookieScopeRowsOf("Associated", "protected-first/request/cookie-partition-not-a-site", "protected-first/blocked/cookie-partition-not-a-site")),
		},
		{
			name: "PartitionProtectedKept", file: cookieScopeNet,
			anchor:      "if !g.siteProtected(site) {",
			replacement: "if true || !g.siteProtected(site) {",
			named:       cookieScopeRowsOf("Partition", "protected-first/key-protected-site", "protected-first/key-protected-string", "protected-first/partitioned-map", "protected-first/partitioned-text", "protected-first/cross-site", "protected-first/unknown-ancestor", "protected-first/malformed-exemption"),
		},
		{
			name: "PartitionIgnored", file: cookieScopeNet,
			anchor:      "guardedPartition := g.partitionGuarded(p)",
			replacement: "guardedPartition := false",
			named:       cookieScopeCross("TestCookieScope/protected-first/Partition", cookieScopePartBad),
		},
		{
			name: "AssociatedShapeKept", file: cookieScopeNet,
			anchor:      "\t\tif !hasCookie && !hasLine || hasCookie && (!isCookie || unknown) {\n",
			replacement: "\t\tif hasCookie && (!isCookie || unknown) {\n",
			named:       cookieScopeRowsOf("Associated", "protected-first/request/entry-not-an-object", "protected-first/blocked/entry-not-an-object", "protected-first/request/entry-without-cookie-or-line", "protected-first/blocked/entry-without-cookie-or-line"),
		},
		{
			name: "AssociatedCookieShapeKept", file: cookieScopeNet,
			anchor:      "\t\tif !hasCookie && !hasLine || hasCookie && (!isCookie || unknown) {\n",
			replacement: "\t\tif !hasCookie && !hasLine || hasCookie && isCookie && unknown {\n",
			named:       cookieScopeRowsOf("Associated", "protected-first/request/cookie-not-an-object", "protected-first/blocked/cookie-not-an-object"),
		},
		{
			name: "AssociatedUnclassifiedKept", file: cookieScopeNet,
			anchor:      "\t\tif !hasCookie && !hasLine || hasCookie && (!isCookie || unknown) {\n",
			replacement: "\t\tif !hasCookie && !hasLine || hasCookie && (!isCookie || false && unknown) {\n",
			named:       cookieScopeCross("TestCookieScope/protected-first/Associated", []string{"request", "blocked"}, []string{"cookie-unclassified-domain", "cookie-opaque-partition", "cookie-partition-not-a-site"}),
			incidental:  cookieScopeRowsOf("Wire", "ordinary/blocked-opaque"),
		},
		{
			name: "HandshakeTextIgnored", file: cookieScopeNet,
			anchor:      "} else if g.responseGuarded(r) {",
			replacement: "} else if g.setCookieGuarded(r[\"headers\"]) {",
			named:       cookieScopeResponses("protected-first", []string{"socket-text"}, cookieScopeLines),
		},
		{
			name: "HandshakeUnchecked", file: cookieScopeNet,
			anchor:      "} else if g.responseGuarded(r) {",
			replacement: "} else if false {",
			named:       cookieScopeResponses("protected-first", []string{"socket-map", "socket-text"}, cookieScopeLines),
		},
		{
			name: "ProtectedDomainOpen", file: cookieScopeNet,
			anchor:      "\treturn cookieLineAmbiguous(line) || g.sevenCookieLine(line)\n",
			replacement: "\treturn cookieLineAmbiguous(line)\n",
			named:       cookieScopeJoin(cookieScopeResponses("protected-first", cookieScopeSurfaces, cookieScopeDomains), cookieScopeRowsOf("HeadersText", "protected-first/lf-protected-domain", "protected-first/cr-protected-domain")),
			incidental:  rawParent,
		},
		{
			name: "AmbiguousOpen", file: cookieScopeNet,
			anchor:      "\treturn cookieLineAmbiguous(line) || g.sevenCookieLine(line)\n",
			replacement: "\treturn g.sevenCookieLine(line)\n",
			named:       cookieScopeJoin(cookieScopeResponses("protected-first", cookieScopeSurfaces, cookieScopeAmbiguous), cookieScopeRowsOf("HeadersText", "protected-first/lf-ambiguous")),
		},
		{
			name: "ResponseEventOpen", file: cookieScopeNet,
			anchor:      "\t\t\tif g.responseGuarded(r) {\n\t\t\t\treturn true, stripCookieResponse(r) || changed, nil",
			replacement: "\t\t\tif false {\n\t\t\t\treturn true, stripCookieResponse(r) || changed, nil",
			named:       cookieScopeResponses("protected-first", []string{"response"}, cookieScopeLines),
			incidental:  cookieScopeJoin(cookieScopeRowsOf("Wire", "protected-first/map-value", "protected-first/list-value", "protected-first/list-entry", "protected-first/not-headers", "protected-first/not-text"), cookieScopeResponses("protected-first", []string{"response-text"}, []string{"parent"})),
		},
		{
			name: "RedirectOpen", file: cookieScopeNet,
			anchor:      "\t\t\tif !g.responseGuarded(redirect) {\n",
			replacement: "\t\t\tif true {\n",
			named:       cookieScopeResponses("protected-first", []string{"redirect"}, cookieScopeLines),
			incidental:  cookieScopeResponses("protected-first", []string{"redirect-text"}, []string{"parent"}),
		},
		{
			name: "ResponseExtraOpen", file: cookieScopeNet,
			anchor:      "\tif !marked && !g.responseGuarded(p) && !guardedPartition {\n",
			replacement: "\tif !marked && !guardedPartition {\n",
			named:       cookieScopeJoin(cookieScopeResponses("protected-first", []string{"extra-map", "extra-text"}, cookieScopeLines), text),
		},
		{
			name: "PausedOpen", file: cookieScopeNet,
			anchor:      "\t\t\tif !g.setCookieGuarded(p[\"responseHeaders\"]) {\n",
			replacement: "\t\t\tif true {\n",
			named:       cookieScopeResponses("protected-first", []string{"paused-list"}, cookieScopeLines),
		},
		{
			name: "FetchScopeForwarded", file: cookieScopePlant,
			anchor:      "\t\tcase domains.hostOnly && g.o.HostOnlyCookie(host), slices.ContainsFunc(domains.explicit, g.o.CookieDomain):\n",
			replacement: "\t\tcase false && (domains.hostOnly && g.o.HostOnlyCookie(host) || slices.ContainsFunc(domains.explicit, g.o.CookieDomain)):\n",
			named:       cookieScopeFetch(append(append([]string{}, cookieScopeFetchDom...), cookieScopeFetchHost...)),
			incidental:  cookieScopeRowsOf("ProtectedHost", "protected-first/127.0.0.1", "protected-first/seven.guard.test", "protected-first/seven.sliccy.ai", "protected-first/vault.sliccy.ai", "protected-first/www.sliccy.ai", "protected-first/main--seven.sliccy.ai", "protected-first/vault-x.sliccy.ai"),
		},
		{
			name: "FetchHostOnlyForwarded", file: cookieScopePlant,
			anchor:      "\t\tcase domains.hostOnly && g.o.HostOnlyCookie(host), slices.ContainsFunc(domains.explicit, g.o.CookieDomain):\n",
			replacement: "\t\tcase slices.ContainsFunc(domains.explicit, g.o.CookieDomain):\n",
			named:       cookieScopeFetch(cookieScopeFetchHost),
			incidental:  cookieScopeRowsOf("ProtectedHost", "protected-first/127.0.0.1", "protected-first/seven.guard.test", "protected-first/seven.sliccy.ai", "protected-first/vault.sliccy.ai", "protected-first/www.sliccy.ai", "protected-first/main--seven.sliccy.ai", "protected-first/vault-x.sliccy.ai"),
		},
		{
			name: "FetchDomainForwarded", file: cookieScopePlant,
			anchor:      "\t\tcase domains.hostOnly && g.o.HostOnlyCookie(host), slices.ContainsFunc(domains.explicit, g.o.CookieDomain):\n",
			replacement: "\t\tcase domains.hostOnly && g.o.HostOnlyCookie(host), false && slices.ContainsFunc(domains.explicit, g.o.CookieDomain):\n",
			named:       cookieScopeFetch(cookieScopeFetchDom),
		},
		{
			name: "FetchHostlessForwarded", file: cookieScopePlant,
			anchor:      "\t\tcase domains.hostOnly && host == \"\":\n",
			replacement: "\t\tcase false:\n",
			named:       cookieScopeFetch([]string{"host-only-hostless"}),
			incidental:  cookieScopeRowsOf("ProtectedHost", "protected-first/hostless"),
		},
		{
			name: "FetchRefusalText", file: cookieScopePlant,
			anchor:      "\t\t\treturn refusedCookies\n",
			replacement: "\t\t\treturn refusedPlant\n",
			named:       cookieScopeFetch(append(append([]string{}, cookieScopeFetchDom...), cookieScopeFetchHost...)),
			incidental:  cookieScopeRowsOf("ProtectedHost", "protected-first/127.0.0.1", "protected-first/seven.guard.test", "protected-first/seven.sliccy.ai", "protected-first/vault.sliccy.ai", "protected-first/www.sliccy.ai", "protected-first/main--seven.sliccy.ai", "protected-first/vault-x.sliccy.ai"),
		},
		{
			name: "FetchHostMissing", file: cookieScopePlant,
			anchor:      "\thost := protect.Host(url)\n",
			replacement: "\thost := protect.Host(\"\")\n",
			named:       cookieScopeJoin(cookieScopeFetch(append([]string{"second-header"}, cookieScopeFetchHost...)), cookieScopeCross("TestCookieScope/ordinary/Fetch", append([]string{"host-only", "deletion", "empty-domain", "zone-sibling-host-only", "host-only-other-ip", "nbsp-name", "nel-name", "empty-last", "empty-first"}, cookieScopeFetchOpen...), cookieScopePlants)),
			incidental:  cookieScopeJoin(cookieScopeRowsOf("ProtectedHost", "protected-first/127.0.0.1", "protected-first/seven.guard.test", "protected-first/seven.sliccy.ai", "protected-first/vault.sliccy.ai", "protected-first/www.sliccy.ai", "protected-first/main--seven.sliccy.ai", "protected-first/vault-x.sliccy.ai"), cookieScopeRowsOf("ProtectedHost", "ordinary/sliccy.ai", "ordinary/guard.test", "ordinary/echo.sliccy.ai", "ordinary/a.seven.sliccy.ai", "ordinary/ordinary.guard.test", "ordinary/127.0.0.2", "ordinary/unconfigured-loopback")),
		},
		{
			name: "FetchHostByCookieDomain", file: cookieScopePlant,
			anchor:      "\t\tcase domains.hostOnly && g.o.HostOnlyCookie(host), slices.ContainsFunc(domains.explicit, g.o.CookieDomain):\n",
			replacement: "\t\tcase domains.hostOnly && g.o.CookieDomain(host), slices.ContainsFunc(domains.explicit, g.o.CookieDomain):\n",
			named:       cookieScopeCross("TestCookieScope/ordinary/Fetch", cookieScopeFetchOpen, cookieScopePlants),
			incidental:  cookieScopeRowsOf("ProtectedHost", "ordinary/sliccy.ai", "ordinary/guard.test"),
		},
		{
			name: "ProtectedHostCatalogIgnored", file: "internal/protect/protect.go",
			anchor:      "return host != \"\" && (o.URL(\"https://\"+host+\"/\") || o != nil && slices.Contains(o.hosts, host))",
			replacement: "return host != \"\" && o != nil && slices.Contains(o.hosts, host)",
			named:       cookieScopeRowsOf("ProtectedHost", "protected-first/seven.sliccy.ai", "protected-first/vault.sliccy.ai", "protected-first/www.sliccy.ai", "protected-first/main--seven.sliccy.ai", "protected-first/vault-x.sliccy.ai"),
		},
		{
			name: "ProtectedHostExtrasIgnored", file: "internal/protect/protect.go",
			anchor:      "return host != \"\" && (o.URL(\"https://\"+host+\"/\") || o != nil && slices.Contains(o.hosts, host))",
			replacement: "return host != \"\" && o.URL(\"https://\"+host+\"/\")",
			named:       cookieScopeJoin(cookieScopeRowsOf("ProtectedHost", "protected-first/127.0.0.1", "protected-first/seven.guard.test"), cookieScopeFetch(cookieScopeFetchHost)),
		},
		{
			name: "RequestCookieCoupled", file: cookieScopeNet,
			anchor:      "return stripResponseFields(r)\n",
			replacement: "return stripResponseFields(r, requestCookies...)\n",
			named:       cookieScopeResponses("protected-first", []string{"response", "redirect", "exchange-outer", "socket-map", "socket-text"}, cookieScopeDomains),
			incidental:  rawParent,
		},
		{
			name: "NextRequestCookieCoupled", file: cookieScopeNet,
			anchor:      "if responseCookiesMatch(redirect, cookieLineAmbiguous) {",
			replacement: "if true {",
			named:       cookieScopeResponses("protected-first", []string{"redirect"}, cookieScopeDomains),
			incidental:  cookieScopeResponses("protected-first", []string{"redirect-text"}, []string{"parent"}),
		},
		{
			name: "PauseCookieCoupled", file: cookieScopeNet,
			anchor:      "if setCookieAmbiguous(p[\"responseHeaders\"]) {",
			replacement: "if true {",
			named:       cookieScopeResponses("protected-first", []string{"paused-list"}, cookieScopeDomains),
		},
		{
			name: "BlockedUnknownStrips", file: cookieScopeNet,
			anchor:      "d.sentAmbiguous = d.sentAmbiguous || sent",
			replacement: "d.sentAmbiguous = true",
			named:       cookieScopeRowsOf("Wire", "ordinary/blocked-opaque"),
		},
		{
			name: "MalformedCollectionKept", file: cookieScopeNet,
			anchor:      "p[field] = []any{}\n\t\treturn associatedDrop{ambiguous: true, sentAmbiguous: true}",
			replacement: "return d",
			named:       cookieScopeRowsOf("Wire", "protected-first/associatedCookies-object", "protected-first/associatedCookies-null", "protected-first/blockedCookies-object", "protected-first/blockedCookies-null", "protected-first/exemptedCookies-object", "protected-first/exemptedCookies-null"),
		},
		{
			name: "SocketUnseenOpen", file: cookieScopeNet,
			anchor:      "blind := e.source < observedWebSocket",
			replacement: "blind := false",
			named:       cookieScopeRowsOf("Wire", "protected-first/handshake-request", "protected-first/handshake-response", "protected-first/handshake-request-other-url", "protected-first/handshake-response-other-url"),
		},
		{
			name: "DomainNotCanonical", file: cookieScopeNet,
			anchor:      "return ok && g.o.CookieDomain(host) || g.sevenPartition(c),",
			replacement: "return ok && host != \"\" && g.o.CookieDomain(d) || g.sevenPartition(c),",
			named:       cookieScopeRowsOf("Records", "protected-first/ipv4-alias", "protected-first/ipv6-alias", "protected-first/reply"),
		},
		{
			name: "DomainDNSUnchecked", file: "internal/caps/cdp/guard_cookielines.go",
			anchor:      "len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-'",
			replacement: "len(label) == 0",
			named:       cookieScopeRowsOf("Records", "protected-first/edge-hyphen", "protected-first/long-label", "protected-first/reply"),
		},
		{
			name: "DomainIPv6Unparsed", file: "internal/caps/cdp/guard_cookielines.go",
			anchor:      "return protect.Hostname(\"[\" + ip.String() + \"]\")",
			replacement: "return h, true",
			named:       cookieScopeRowsOf("Records", "protected-first/ipv6-alias", "protected-first/reply"),
			incidental:  cookieScopeFetch([]string{"ipv6-domain"}),
		},
		{
			name: "DomainDotsNotTrimmed", file: "internal/caps/cdp/guard_cookielines.go",
			anchor:      "h := strings.TrimSuffix(strings.TrimPrefix(d, \".\"), \".\")",
			replacement: "h := d",
			named:       cookieScopeJoin(cookieScopeRowsOf("Records", "ordinary/dotted-parent", "ordinary/upper-trailing-dot"), cookieScopeRowsOf("Records", "protected-first/reply")),
			incidental: cookieScopeJoin(
				cookieScopeResponses("ordinary", cookieScopeSurfaces, []string{"adobe", "sign-in"}),
				cookieScopeResponses("protected-first", []string{"response", "redirect", "exchange-outer", "paused-list", "socket-map", "socket-text"}, []string{"parent", "trailing-dot", "quoted", "zone-apex", "second-line"}),
				cookieScopeFetch([]string{"parent", "trailing-dot", "quoted", "zone-apex", "set-cookie2", "second-header"}),
				cookieScopeCross("TestCookieScope/ordinary/Fetch", []string{"adobe", "sign-in"}, cookieScopePlants),
				rawParent,
			),
		},
		{
			name: "DNSNotParsed", file: "internal/caps/cdp/guard_cookielines.go",
			anchor: "return protect.Hostname(h)", replacement: "return strings.ToLower(h), true",
			named: cookieScopeRowsOf("Records", "protected-first/invalid-alabel", "protected-first/ipv4-alias", "protected-first/reply"),
		},
		{
			name: "DomainAuthorityAccepted", file: "internal/caps/cdp/guard_cookielines.go",
			anchor: "if err != nil || !ip.Is6()", replacement: "if err != nil { return h, true }; if !ip.Is6()",
			named: cookieScopeJoin(cookieScopeRowsOf("Records", "protected-first/authority-port", "protected-first/reply"), cookieScopeFetch([]string{"domain-port"})),
		},
		{
			name: "BinaryNameUnchecked", file: cookieScopePlant,
			anchor:      "if !found || !httpguts.ValidHeaderFieldName(name) {",
			replacement: "if !found {",
			named:       cookieScopeCross("TestCookieScope/protected-first/Fetch", []string{"name-empty", "name-separator", "name-non-ascii"}, []string{"fulfill-binary", "continue-response-binary"}),
		},
		{
			name: "ListNameUnchecked", file: cookieScopePlant,
			anchor:      "!valOK || !httpguts.ValidHeaderFieldName(name) ||",
			replacement: "!valOK ||",
			named:       cookieScopeCross("TestCookieScope/protected-first/Fetch", []string{"name-empty", "name-separator", "name-non-ascii"}, []string{"fulfill", "continue-response"}),
		},
	}
}

func cookieScopeApply(root string, mutation cookieScopeMutation) (string, error) {
	data, err := os.ReadFile(filepath.Join(root, mutation.file))
	if err != nil {
		return "", err
	}
	source := string(data)
	if mutation.anchor == "" || strings.Count(source, mutation.anchor) != 1 {
		return "", fmt.Errorf("%s: anchor in %s must occur exactly once", mutation.name, mutation.file)
	}
	return strings.Replace(source, mutation.anchor, mutation.replacement, 1), nil
}

func cookieScopeTempFile(t *testing.T, dir, pattern string, data []byte) string {
	t.Helper()
	file, err := os.CreateTemp(dir, pattern)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		t.Fatal(err)
	}
	return file.Name()
}

func cookieScopeOverlay(t *testing.T, root, scratch, file, source, fixture string) string {
	t.Helper()
	replace := map[string]string{filepath.Join(root, cookieScopeTest): filepath.Join(root, cookieScopeFixture)}
	if fixture != "" {
		replace[filepath.Join(root, "internal/caps/cdp/cookie_recorded_test.go")] = filepath.Join(root, fixture)
	}
	if file != "" {
		replace[filepath.Join(root, file)] = cookieScopeTempFile(t, scratch, "source-*.go", []byte(source))
	}
	data, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		t.Fatal(err)
	}
	return cookieScopeTempFile(t, scratch, "overlay-*.json", data)
}

func cookieScopeChild(t *testing.T, root, overlay, run string) (string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, "go", "test", "-count=1", "-overlay", overlay, "-v", "-run", run, "./internal/caps/cdp")
	command.Dir = root
	output, err := command.CombinedOutput()
	if err == nil {
		return string(output), 0
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || ctx.Err() != nil {
		t.Fatalf("guard test: %v, context: %v\n%s", err, ctx.Err(), output)
	}
	return string(output), exit.ExitCode()
}

var cookieScopeResult = regexp.MustCompile(`(?m)^\s*--- (PASS|FAIL|SKIP): (TestCookieScope\S*) \(`)

func cookieScopeParse(output string) map[string]string {
	results := map[string]string{}
	parents := map[string]bool{}
	for _, match := range cookieScopeResult.FindAllStringSubmatch(output, -1) {
		name := match[2]
		results[name] = match[1]
		if cut := strings.LastIndexByte(name, '/'); cut >= 0 {
			for p := name[:cut]; ; {
				parents[p] = true
				i := strings.LastIndexByte(p, '/')
				if i < 0 {
					break
				}
				p = p[:i]
			}
		}
	}
	for name := range parents {
		delete(results, name)
	}
	return results
}

func cookieScopeCheck(t *testing.T, mutation cookieScopeMutation, baseline, results map[string]string) {
	t.Helper()
	if len(mutation.named) == 0 {
		t.Errorf("%s names no failing row", mutation.name)
	}
	red := map[string]bool{}
	for _, row := range append(append([]string{}, mutation.named...), mutation.incidental...) {
		if baseline[row] != "PASS" || red[row] {
			t.Errorf("invalid failing row %q", row)
		}
		red[row] = true
	}
	for row := range baseline {
		want := "PASS"
		if red[row] {
			want = "FAIL"
		}
		if got := results[row]; got != want {
			t.Errorf("%s: got %q, want %s", row, got, want)
		}
	}
	for row := range results {
		if baseline[row] != "PASS" {
			t.Errorf("unexpected row %q", row)
		}
	}
}

func TestCDPCookieScopeRowsAndMutants(t *testing.T) {
	cookieScopeSuite(t, "", cookieScopeRun, cookieScopeRows, cookieScopeMutations())
}

func cookieScopeSuite(t *testing.T, fixture, run string, rows int, mutations []cookieScopeMutation) {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	sources := make([]string, len(mutations))
	for i, mutation := range mutations {
		sources[i], err = cookieScopeApply(root, mutation)
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("checked %d mutation anchors", len(mutations))
	scratch := t.TempDir()
	output, code := cookieScopeChild(t, root, cookieScopeOverlay(t, root, scratch, "", "", fixture), run)
	baseline := cookieScopeParse(output)
	if code != 0 || len(baseline) != rows {
		t.Fatalf("guard rows: %d rows, exit %d\n%s", len(baseline), code, output)
	}
	for row, status := range baseline {
		if status != "PASS" {
			t.Fatalf("%s: got %s, want PASS\n%s", row, status, output)
		}
	}
	for i, mutation := range mutations {
		t.Run(mutation.name, func(t *testing.T) {
			t.Parallel()
			output, code := cookieScopeChild(t, root, cookieScopeOverlay(t, root, scratch, mutation.file, sources[i], fixture), run)
			if code != 1 {
				t.Errorf("guard rows: exit %d, want 1", code)
			}
			cookieScopeCheck(t, mutation, baseline, cookieScopeParse(output))
			if t.Failed() {
				t.Log(output)
			}
		})
	}
}
