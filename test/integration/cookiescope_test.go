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
	cookieScopeRows    = 390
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
	cookieScopeFetchDom  = []string{"seven-host", "parent", "bare-parent-upper", "trailing-dot", "quoted", "second-domain", "vault", "zone-apex", "seven-ip", "set-cookie2", "second-header"}
	cookieScopeFetchHost = []string{"host-only-parent", "host-only-zone-apex", "host-only-seven-ip", "empty-domain-parent"}
	cookieScopeBlind     = []string{"finished-only/request", "finished-only/response", "failed-only/request", "failed-only/response", "forgotten-session/request", "expired/request", "expired/response", "expired-seen/request", "expired-seen/response", "no-request-id/request", "no-request-id/response"}
	cookieScopeUnclass   = []string{"domain-missing", "domain-not-a-string", "domain-empty", "domain-dot", "domain-space", "domain-non-ascii", "partition-opaque", "partition-opaque-not-bool", "partition-not-a-site", "partition-not-http", "partition-object-without-site", "partition-site-not-a-string", "partition-not-a-key", "partition-nested"}
	cookieScopeAssocBad  = []string{"entry-not-an-object", "entry-without-cookie-or-line", "cookie-not-an-object", "cookie-unclassified-domain", "cookie-opaque-partition", "cookie-partition-not-a-site"}
	cookieScopePartBad   = []string{"opaque", "opaque-not-bool", "key-not-a-site", "key-not-http", "key-object-without-site", "key-not-a-key", "key-protected-site", "key-protected-string"}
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
	return cookieScopeCross("TestCookieScopeResponses/"+kind, surfaces, lines)
}

func cookieScopeRowsOf(test string, names ...string) []string {
	return cookieScopeCross("TestCookieScope"+test, names)
}

func cookieScopeFetch(lines []string) []string {
	return cookieScopeCross("TestCookieScopeFetch/protected-first", lines, cookieScopePlants)
}

func cookieScopeMutations() []cookieScopeMutation {
	text := cookieScopeRowsOf("HeadersText", "protected-first/lf-protected-domain", "protected-first/lf-ambiguous", "protected-first/cr-protected-domain", "protected-first/fold-ordinary", "protected-first/fold-named-ordinary")
	return []cookieScopeMutation{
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
			anchor:      "if g.requestMarkedLocked(k.session, k.request) || !g.urlSeen[k] || g.setCookieGuarded(p[\"headers\"]) {",
			replacement: "if !g.urlSeen[k] || g.setCookieGuarded(p[\"headers\"]) {",
			named:       cookieScopeRowsOf("EarlyHints", "protected-first/seven-url"),
		},
		{
			name: "EarlyHintsUnseenKept", file: cookieScopeNet,
			anchor:      "if g.requestMarkedLocked(k.session, k.request) || !g.urlSeen[k] || g.setCookieGuarded(p[\"headers\"]) {",
			replacement: "if g.requestMarkedLocked(k.session, k.request) || g.setCookieGuarded(p[\"headers\"]) {",
			named:       cookieScopeRowsOf("EarlyHints", "protected-first/unseen-request", "protected-first/no-request-id"),
		},
		{
			name: "EarlyHintsLinesKept", file: cookieScopeNet,
			anchor:      "if g.requestMarkedLocked(k.session, k.request) || !g.urlSeen[k] || g.setCookieGuarded(p[\"headers\"]) {",
			replacement: "if g.requestMarkedLocked(k.session, k.request) || !g.urlSeen[k] {",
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
			anchor:      "\t\t\treturn true, stripHeaders(header[\"responseHeaders\"], responseCookies...) || changed, nil\n",
			replacement: "\t\t\treturn true, changed, nil\n",
			named:       cookieScopeRowsOf("SignedExchange", "protected-first/seven-outer", "protected-first/seven-inner"),
		},
		{
			name: "ExchangeOuterLinesKept", file: cookieScopeNet,
			anchor:      "if !g.urlSeen[k] || g.responseGuarded(outer) {",
			replacement: "if !g.urlSeen[k] {",
			named:       cookieScopeResponses("protected-first", []string{"exchange-outer"}, cookieScopeLines),
		},
		{
			name: "ExchangeOuterUnseenKept", file: cookieScopeNet,
			anchor:      "if !g.urlSeen[k] || g.responseGuarded(outer) {",
			replacement: "if g.responseGuarded(outer) {",
			named:       cookieScopeRowsOf("SignedExchange", "protected-first/unseen-no-url"),
		},
		{
			name: "ExchangeInnerLinesKept", file: cookieScopeNet,
			anchor:      "if !g.urlSeen[k] || g.setCookieGuarded(header[\"responseHeaders\"]) {",
			replacement: "if !g.urlSeen[k] {",
			named:       cookieScopeResponses("protected-first", []string{"exchange-inner"}, cookieScopeLines),
		},
		{
			name: "ExchangeInnerUnseenKept", file: cookieScopeNet,
			anchor:      "if !g.urlSeen[k] || g.setCookieGuarded(header[\"responseHeaders\"]) {",
			replacement: "if g.setCookieGuarded(header[\"responseHeaders\"]) {",
			named:       cookieScopeRowsOf("SignedExchange", "protected-first/unseen-no-url"),
		},
		{
			name: "ExchangeURLNotNoted", file: cookieScopeNet,
			anchor:      "\t\tif u != \"\" {\n\t\t\tg.noteURLLocked(k)\n\t\t}\n",
			replacement: "",
			named:       cookieScopeResponses("ordinary", []string{"exchange-outer", "exchange-inner"}, cookieScopeOrdinary),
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
			incidental:  cookieScopeJoin(cookieScopeResponses("ordinary", []string{"extra-text", "socket-text"}, cookieScopeOrdinary), cookieScopeRowsOf("HeadersText", "ordinary/fold-other-header", "ordinary/crlf", "protected-first/seven-last-line"), cookieScopeRowsOf("Partition", "ordinary/key-object", "ordinary/key-string", "ordinary/key-null", "ordinary/opaque-false"), cookieScopeRowsOf("SignedExchange", "ordinary/seen-no-url"), cookieScopeRowsOf("Unseen", "ordinary/seen-request/response")),
		},
		{
			name: "FoldNotDropped", file: cookieScopeNet,
			anchor:      "\t\tif !headerFolded(l.text) {\n\t\t\tdropping = headerLineNamed(l.text, names)\n\t\t}\n",
			replacement: "\t\tdropping = headerLineNamed(l.text, names)\n",
			named:       cookieScopeRowsOf("HeadersText", "protected-first/seven-fold", "protected-first/fold-ordinary", "protected-first/request-text-fold"),
		},
		{
			name: "FoldNameKept", file: cookieScopeNet,
			anchor:      "\t\tif !dropping && !headerLineNamed(l.text, names) {\n",
			replacement: "\t\tif !dropping {\n",
			named:       cookieScopeRowsOf("HeadersText", "protected-first/seven-fold-named", "protected-first/fold-named-ordinary"),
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
		},
		{
			name: "UnseenForwarded", file: cookieScopeExtra,
			anchor:      "if !g.requestMarkedLocked(k.session, k.request) && (marked || !g.urlSeen[k]) {",
			replacement: "if !g.requestMarkedLocked(k.session, k.request) && marked {",
			named:       cookieScopeRowsOf("Unseen", "protected-first/finished-only/request", "protected-first/finished-only/response", "protected-first/failed-only/request", "protected-first/failed-only/response", "protected-first/forgotten-session/request"),
		},
		{
			name: "ExpiredFiltered", file: cookieScopeExtra,
			anchor:      "if !g.requestMarkedLocked(k.session, k.request) && (marked || !g.urlSeen[k]) {",
			replacement: "if !g.requestMarkedLocked(k.session, k.request) && !g.urlSeen[k] {",
			named:       cookieScopeRowsOf("Unseen", "protected-first/expired-seen/request"),
			incidental:  cookieScopeRowsOf("Unseen", "protected-first/expired-seen/response"),
		},
		{
			name: "RequestURLNotNoted", file: cookieScopeNet,
			anchor:      "\t\tif u != \"\" {\n\t\t\tg.noteURLLocked(requestKey{m.SessionID, id})\n\t\t}\n\t\tif !g.requestMarkedLocked(m.SessionID, id) {\n\t\t\tif !g.responseGuarded(redirect) {",
			replacement: "\t\tif !g.requestMarkedLocked(m.SessionID, id) {\n\t\t\tif !g.responseGuarded(redirect) {",
			named:       cookieScopeJoin(cookieScopeRowsOf("Unseen", "ordinary/seen-request-failed/request"), cookieScopeResponses("ordinary", []string{"early-hints"}, cookieScopeOrdinary), cookieScopeRowsOf("SignedExchange", "ordinary/seen-no-url")),
		},
		{
			name: "ResponseURLNotNoted", file: cookieScopeNet,
			anchor:      "\t\tif u != \"\" {\n\t\t\tg.noteURLLocked(requestKey{m.SessionID, id})\n\t\t}\n\t\tif !g.requestMarkedLocked(m.SessionID, id) {\n\t\t\tif g.responseGuarded(r) {",
			replacement: "\t\tif !g.requestMarkedLocked(m.SessionID, id) {\n\t\t\tif g.responseGuarded(r) {",
			named:       cookieScopeRowsOf("Unseen", "ordinary/seen-response/request"),
		},
		{
			name: "PauseURLNotNoted", file: cookieScopeNet,
			anchor:      "\t\t\tg.noteURLLocked(requestKey{m.SessionID, other})\n",
			replacement: "",
			named:       cookieScopeRowsOf("Unseen", "ordinary/seen-pause/request"),
		},
		{
			name: "SocketURLNotNoted", file: cookieScopeNet,
			anchor:      "\t\tif u != \"\" {\n\t\t\tg.noteURLLocked(requestKey{m.SessionID, id})\n\t\t}\n\t\treturn true, false, nil\n",
			replacement: "\t\treturn true, false, nil\n",
			named:       cookieScopeRowsOf("Unseen", "ordinary/seen-socket/request"),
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
			named:       cookieScopeCross("TestCookieScopeUnseen/protected-first", cookieScopeBlind),
		},
		{
			name: "BlindRequestKept", file: cookieScopeExtra,
			anchor:      "\t\tchanged = stripHeaders(p[\"headers\"], requestCredentials...)\n",
			replacement: "\t\tchanged = false\n",
			named:       cookieScopeRowsOf("Unseen", "protected-first/finished-only/request", "protected-first/failed-only/request", "protected-first/forgotten-session/request", "protected-first/expired/request", "protected-first/expired-seen/request", "protected-first/no-request-id/request"),
		},
		{
			name: "BlindResponseMapKept", file: cookieScopeExtra,
			anchor:      "\t\tchanged = stripHeaders(p[\"headers\"], responseCookies...)\n",
			replacement: "\t\tchanged = false\n",
			named:       cookieScopeRowsOf("Unseen", "protected-first/finished-only/response", "protected-first/failed-only/response", "protected-first/expired/response", "protected-first/expired-seen/response", "protected-first/no-request-id/response"),
		},
		{
			name: "BlindResponseTextKept", file: cookieScopeExtra,
			anchor:      "\t\tchanged = stripHeaderLines(p, \"headersText\", responseCookies...) || changed\n",
			replacement: "",
			named:       cookieScopeRowsOf("Unseen", "protected-first/finished-only/response", "protected-first/failed-only/response", "protected-first/expired/response", "protected-first/expired-seen/response", "protected-first/no-request-id/response"),
		},
		{
			name: "CookieListShapeKept", file: cookieScopeNet,
			anchor:      "\tif !ok {\n\t\treturn []any{}\n\t}\n",
			replacement: "\tif !ok {\n\t\treturn v\n\t}\n",
			named:       cookieScopeRowsOf("Records", "protected-first/list-not-a-list", "protected-first/list-a-string"),
		},
		{
			name: "CookieNilListed", file: cookieScopeNet,
			anchor:      "\tif v == nil {\n\t\treturn v\n\t}\n\tlist, ok := v.([]any)\n",
			replacement: "\tlist, ok := v.([]any)\n",
			named:       cookieScopeRowsOf("Records", "ordinary/no-list"),
		},
		{
			name: "CookieEntryShapeKept", file: cookieScopeNet,
			anchor:      "if c, ok := item.(map[string]any); !ok || g.sevenCookie(c) || cookieUnclassified(c) {",
			replacement: "if c, ok := item.(map[string]any); ok && (g.sevenCookie(c) || cookieUnclassified(c)) {",
			named:       cookieScopeRowsOf("Records", "protected-first/entry-not-an-object", "protected-first/entry-null", "protected-first/reply"),
		},
		{
			name: "CookieUnclassifiedKept", file: cookieScopeNet,
			anchor:      "if c, ok := item.(map[string]any); !ok || g.sevenCookie(c) || cookieUnclassified(c) {",
			replacement: "if c, ok := item.(map[string]any); !ok || g.sevenCookie(c) {",
			named:       cookieScopeJoin(cookieScopeCross("TestCookieScopeRecords/protected-first", cookieScopeUnclass), cookieScopeRowsOf("Records", "protected-first/reply")),
		},
		{
			name: "DomainCaseStrict", file: cookieScopeNet,
			anchor:      "\th := strings.Trim(strings.ToLower(d), \".\")\n",
			replacement: "\th := strings.Trim(d, \".\")\n",
			named:       cookieScopeRowsOf("Records", "ordinary/upper-trailing-dot", "protected-first/reply"),
		},
		{
			name: "DomainDotsKept", file: cookieScopeNet,
			anchor:      "\th := strings.Trim(strings.ToLower(d), \".\")\n",
			replacement: "\th := strings.ToLower(d)\n",
			named:       cookieScopeRowsOf("Records", "protected-first/domain-dot", "protected-first/reply"),
		},
		{
			name: "DomainEmptyKept", file: cookieScopeNet,
			anchor:      "\treturn h != \"\" && cookieHost(h)\n",
			replacement: "\treturn cookieHost(h)\n",
			named:       cookieScopeRowsOf("Records", "protected-first/domain-missing", "protected-first/domain-not-a-string", "protected-first/domain-empty", "protected-first/domain-dot", "protected-first/reply"),
		},
		{
			name: "DomainHostUnchecked", file: cookieScopeNet,
			anchor:      "\treturn h != \"\" && cookieHost(h)\n",
			replacement: "\treturn h != \"\"\n",
			named:       cookieScopeJoin(cookieScopeRowsOf("Records", "protected-first/domain-space", "protected-first/domain-non-ascii", "protected-first/reply"), cookieScopeRowsOf("Associated", "protected-first/request/cookie-unclassified-domain", "protected-first/blocked/cookie-unclassified-domain")),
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
		},
		{
			name: "PartitionMissingUnclassified", file: cookieScopeNet,
			anchor:      "\tpk := m[key]\n\tif pk == nil {\n\t\treturn false\n\t}\n",
			replacement: "\tpk := m[key]\n",
			named:       cookieScopeRowsOf("Records", "ordinary/partition-null"),
			incidental: cookieScopeJoin(
				cookieScopeCross("TestCookieScopeAssociated/protected-first", []string{"request", "blocked"}, cookieScopeAssocBad),
				cookieScopeRowsOf("Associated", "ordinary/request/cookie", "ordinary/request/cookie-and-line"),
				cookieScopeRowsOf("HeadersText", "ordinary/crlf", "ordinary/fold-other-header", "ordinary/lf", "ordinary/lone-cr"),
				cookieScopeRowsOf("Partition", "ordinary/key-null", "ordinary/key-object", "ordinary/key-string", "ordinary/opaque-false"),
				cookieScopeRowsOf("Records", "ordinary/dotted-parent", "ordinary/host", "ordinary/ip", "ordinary/opaque-false", "ordinary/upper-trailing-dot", "protected-first/entry-not-an-object", "protected-first/entry-null", "protected-first/protected-partition", "protected-first/seven-domain", "protected-first/reply"),
				cookieScopeCross("TestCookieScopeRecords/protected-first", cookieScopeUnclass),
				cookieScopeResponses("ordinary", []string{"extra-map", "extra-text"}, cookieScopeOrdinary),
				cookieScopeRowsOf("Unseen", "ordinary/seen-pause/request", "ordinary/seen-request/request", "ordinary/seen-request/response", "ordinary/seen-request-failed/request", "ordinary/seen-response/request", "ordinary/seen-socket/request"),
			),
		},
		{
			name: "PartitionObjectUnread", file: cookieScopeNet,
			anchor:      "\tif m, ok := pk.(map[string]any); ok {\n\t\tpk = m[\"topLevelSite\"]\n\t}\n",
			replacement: "",
			named:       cookieScopeJoin(cookieScopeRowsOf("Records", "ordinary/partition-object", "protected-first/reply"), cookieScopeRowsOf("Associated", "ordinary/request/partitioned"), cookieScopeRowsOf("Partition", "ordinary/key-object")),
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
			anchor:      " || g.siteProtected(site)\n",
			replacement: " || false && g.siteProtected(site)\n",
			named:       cookieScopeRowsOf("Partition", "protected-first/key-protected-site", "protected-first/key-protected-string"),
		},
		{
			name: "PartitionIgnored", file: cookieScopeNet,
			anchor:      "\tif !marked && !g.responseGuarded(p) && !g.partitionGuarded(p) {\n",
			replacement: "\tif !marked && !g.responseGuarded(p) {\n",
			named:       cookieScopeCross("TestCookieScopePartition/protected-first", cookieScopePartBad),
		},
		{
			name: "AssociatedShapeKept", file: cookieScopeNet,
			anchor:      "\t\tif !hasCookie && !hasLine || hasCookie && (!isCookie || cookieUnclassified(c)) {\n",
			replacement: "\t\tif hasCookie && (!isCookie || cookieUnclassified(c)) {\n",
			named:       cookieScopeRowsOf("Associated", "protected-first/request/entry-not-an-object", "protected-first/blocked/entry-not-an-object", "protected-first/request/entry-without-cookie-or-line", "protected-first/blocked/entry-without-cookie-or-line"),
		},
		{
			name: "AssociatedCookieShapeKept", file: cookieScopeNet,
			anchor:      "\t\tif !hasCookie && !hasLine || hasCookie && (!isCookie || cookieUnclassified(c)) {\n",
			replacement: "\t\tif !hasCookie && !hasLine || hasCookie && isCookie && cookieUnclassified(c) {\n",
			named:       cookieScopeRowsOf("Associated", "protected-first/request/cookie-not-an-object", "protected-first/blocked/cookie-not-an-object"),
		},
		{
			name: "AssociatedUnclassifiedKept", file: cookieScopeNet,
			anchor:      "\t\tif !hasCookie && !hasLine || hasCookie && (!isCookie || cookieUnclassified(c)) {\n",
			replacement: "\t\tif !hasCookie && !hasLine || hasCookie && !isCookie {\n",
			named:       cookieScopeCross("TestCookieScopeAssociated/protected-first", []string{"request", "blocked"}, []string{"cookie-unclassified-domain", "cookie-opaque-partition", "cookie-partition-not-a-site"}),
		},
		{
			name: "HandshakeTextIgnored", file: cookieScopeNet,
			anchor:      "r != nil && g.responseGuarded(r) {",
			replacement: "r != nil && g.setCookieGuarded(r[\"headers\"]) {",
			named:       cookieScopeResponses("protected-first", []string{"socket-text"}, cookieScopeLines),
		},
		{
			name: "HandshakeUnchecked", file: cookieScopeNet,
			anchor:      "r != nil && g.responseGuarded(r) {",
			replacement: "r != nil && false {",
			named:       cookieScopeResponses("protected-first", []string{"socket-map", "socket-text"}, cookieScopeLines),
		},
		{
			name: "ProtectedDomainOpen", file: cookieScopeNet,
			anchor:      "\treturn cookieLineAmbiguous(line) || g.sevenCookieLine(line)\n",
			replacement: "\treturn cookieLineAmbiguous(line)\n",
			named:       cookieScopeJoin(cookieScopeResponses("protected-first", cookieScopeSurfaces, cookieScopeDomains), cookieScopeRowsOf("HeadersText", "protected-first/lf-protected-domain", "protected-first/cr-protected-domain")),
		},
		{
			name: "AmbiguousOpen", file: cookieScopeNet,
			anchor:      "\treturn cookieLineAmbiguous(line) || g.sevenCookieLine(line)\n",
			replacement: "\treturn g.sevenCookieLine(line)\n",
			named:       cookieScopeJoin(cookieScopeResponses("protected-first", cookieScopeSurfaces, cookieScopeAmbiguous), cookieScopeRowsOf("HeadersText", "protected-first/lf-ambiguous")),
		},
		{
			name: "ResponseEventOpen", file: cookieScopeNet,
			anchor:      "\t\t\tif g.responseGuarded(r) {\n\t\t\t\treturn true, stripCookieResponse(r), nil",
			replacement: "\t\t\tif false {\n\t\t\t\treturn true, stripCookieResponse(r), nil",
			named:       cookieScopeResponses("protected-first", []string{"response"}, cookieScopeLines),
		},
		{
			name: "RedirectOpen", file: cookieScopeNet,
			anchor:      "\t\t\tif !g.responseGuarded(redirect) {\n",
			replacement: "\t\t\tif true {\n",
			named:       cookieScopeResponses("protected-first", []string{"redirect"}, cookieScopeLines),
		},
		{
			name: "ResponseExtraOpen", file: cookieScopeNet,
			anchor:      "\tif !marked && !g.responseGuarded(p) && !g.partitionGuarded(p) {\n",
			replacement: "\tif !marked && !g.partitionGuarded(p) {\n",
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
			anchor:      "\t\tcase len(domains) == 0 && g.o.CookieDomain(host), slices.ContainsFunc(domains, g.o.CookieDomain):\n",
			replacement: "\t\tcase false && (len(domains) == 0 && g.o.CookieDomain(host) || slices.ContainsFunc(domains, g.o.CookieDomain)):\n",
			named:       cookieScopeFetch(append(append([]string{}, cookieScopeFetchDom...), cookieScopeFetchHost...)),
		},
		{
			name: "FetchHostOnlyForwarded", file: cookieScopePlant,
			anchor:      "\t\tcase len(domains) == 0 && g.o.CookieDomain(host), slices.ContainsFunc(domains, g.o.CookieDomain):\n",
			replacement: "\t\tcase slices.ContainsFunc(domains, g.o.CookieDomain):\n",
			named:       cookieScopeFetch(cookieScopeFetchHost),
		},
		{
			name: "FetchDomainForwarded", file: cookieScopePlant,
			anchor:      "\t\tcase len(domains) == 0 && g.o.CookieDomain(host), slices.ContainsFunc(domains, g.o.CookieDomain):\n",
			replacement: "\t\tcase len(domains) == 0 && g.o.CookieDomain(host), false && slices.ContainsFunc(domains, g.o.CookieDomain):\n",
			named:       cookieScopeFetch(cookieScopeFetchDom),
		},
		{
			name: "FetchHostlessForwarded", file: cookieScopePlant,
			anchor:      "\t\tcase len(domains) == 0 && host == \"\":\n",
			replacement: "\t\tcase false:\n",
			named:       cookieScopeFetch([]string{"host-only-hostless"}),
		},
		{
			name: "FetchRefusalText", file: cookieScopePlant,
			anchor:      "\t\t\treturn refusedCookies\n",
			replacement: "\t\t\treturn refusedPlant\n",
			named:       cookieScopeFetch(append(append([]string{}, cookieScopeFetchDom...), cookieScopeFetchHost...)),
		},
		{
			name: "FetchHostMissing", file: cookieScopePlant,
			anchor:      "\thost := protect.Host(url)\n",
			replacement: "\thost := protect.Host(\"\")\n",
			named:       cookieScopeJoin(cookieScopeFetch(append([]string{"second-header"}, cookieScopeFetchHost...)), cookieScopeCross("TestCookieScopeFetch/ordinary", []string{"host-only", "deletion", "empty-domain", "zone-sibling-host-only"}, cookieScopePlants)),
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

func cookieScopeOverlay(t *testing.T, root, scratch, file, source string) string {
	t.Helper()
	replace := map[string]string{filepath.Join(root, cookieScopeTest): filepath.Join(root, cookieScopeFixture)}
	if file != "" {
		replace[filepath.Join(root, file)] = cookieScopeTempFile(t, scratch, "source-*.go", []byte(source))
	}
	data, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		t.Fatal(err)
	}
	return cookieScopeTempFile(t, scratch, "overlay-*.json", data)
}

func cookieScopeChild(t *testing.T, root, overlay string) (string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, "go", "test", "-count=1", "-overlay", overlay, "-v", "-run", cookieScopeRun, "./internal/caps/cdp")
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
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	mutations := cookieScopeMutations()
	sources := make([]string, len(mutations))
	for i, mutation := range mutations {
		sources[i], err = cookieScopeApply(root, mutation)
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("checked %d mutation anchors", len(mutations))
	scratch := t.TempDir()
	output, code := cookieScopeChild(t, root, cookieScopeOverlay(t, root, scratch, "", ""))
	baseline := cookieScopeParse(output)
	if code != 0 || len(baseline) != cookieScopeRows {
		t.Fatalf("guard rows: %d rows, exit %d\n%s", len(baseline), code, output)
	}
	for row, status := range baseline {
		if status != "PASS" {
			t.Fatalf("%s: got %s, want PASS\n%s", row, status, output)
		}
	}
	for i, mutation := range mutations {
		t.Run(mutation.name, func(t *testing.T) {
			output, code := cookieScopeChild(t, root, cookieScopeOverlay(t, root, scratch, mutation.file, sources[i]))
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
