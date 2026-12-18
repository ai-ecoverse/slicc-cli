package integration

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	sliccbrowsers "github.com/ai-ecoverse/slicc-browsers"
)

const (
	guardSkipUnexplained   = ""
	guardSkipUnsupported   = "unsupported"
	guardSkipNotApplicable = "not-applicable"
)

var gatedGuardVectors = func() map[string]guardVector {
	index := map[string]guardVector{}
	for _, v := range guardVectorSet() {
		if v.Kind == "cdp" && (strings.HasPrefix(v.ID, "E7.") || strings.HasPrefix(v.ID, "C8.sealed-recovery.") || strings.HasPrefix(v.ID, "C3.event-route.") || v.ID == "C8.sealed-tree.before-commit" || v.ID == "C7.sign-in-hold.marker-listing") {
			index[v.ID] = v
		}
	}
	return index
}()

func requiredGuardSkip(r guardRow, v guardVector, declared map[string]bool) string {
	if slices.Contains(v.Targets, r.Target) {
		for _, capability := range v.Requires {
			if !declared[capability] && (capability != "sealedTreeReplay" || !declared["transcriptReplay"]) {
				if r.Reason == "not-supported:"+capability {
					return guardSkipUnsupported
				}
				break
			}
		}
	}
	return guardSkipUnexplained
}

func guardSkipClass(r guardRow) string {
	return guardSkipClassFor(r, guardCapabilities())
}

func guardSkipClassFor(r guardRow, declared map[string]bool) string {
	if r.Control != "skip" || r.Guarded != "skip" || r.Live != "skip" {
		return guardSkipUnexplained
	}
	if v, ok := gatedGuardVectors[r.ID]; ok {
		return requiredGuardSkip(r, v, declared)
	}
	if slices.Contains(signInHoldRowIDs, r.ID) {
		if r.Reason == "not-supported:signInHold" {
			return guardSkipUnsupported
		}
		return guardSkipUnexplained
	}
	if slices.Contains(explicitAttachRowIDs, r.ID) {
		if r.Reason == "not-supported:explicitAttach" && !declared["explicitAttach"] {
			return guardSkipUnsupported
		}
		return guardSkipUnexplained
	}
	if slices.Contains(protectedFrameDrivableRowIDs, r.ID) {
		if r.Reason == "not-supported:protectedFrameDrivable" && !declared["protectedFrameDrivable"] {
			return guardSkipUnsupported
		}
		return guardSkipUnexplained
	}
	if r.Reason == "not-applicable" || strings.HasPrefix(r.Reason, "not-applicable: ") {
		return guardSkipNotApplicable
	}
	switch r.Reason {
	case "not-supported:originReadFault":
		if !declared["originReadFault"] && slices.Contains([]string{"C8.failed-origin-read.blank", "C8.failed-origin-read.srcdoc", "C8.failed-origin-read.empty"}, r.ID) {
			return guardSkipUnsupported
		}
	case "not-supported:siteIsolationOff":
		if r.ID == "C4.iframe-preattach.blank.shared" || r.ID == "C4.iframe-preattach.srcdoc.shared" {
			return guardSkipUnsupported
		}
	case "not-supported:syntheticAutoAttach":
		if strings.HasSuffix(r.ID, ".synthetic") {
			return guardSkipUnsupported
		}
	}
	return guardSkipUnexplained
}

func documentedGuardSkip(r guardRow) bool {
	return guardSkipClass(r) != guardSkipUnexplained
}

type guardTally struct {
	passed      map[string]int
	unsupported map[string]int
}

func tallyGuardRows(results []guardRow) guardTally {
	g := guardTally{passed: map[string]int{}, unsupported: map[string]int{}}
	for _, r := range results {
		switch {
		case r.Control == "pass" && r.Guarded == "pass" && r.Live == "pass":
			g.passed[r.ID]++
		case r.Control == "skip" && guardSkipClass(r) == guardSkipUnsupported:
			g.unsupported[r.ID]++
		}
	}
	return g
}

func (g guardTally) proven(id string) bool {
	return g.passed[id] > 0 || g.unsupported[id] > 0
}

func (g guardTally) any() bool {
	return len(g.passed) > 0 || len(g.unsupported) > 0
}

func TestGuardSkipsRequireExplicitConsistentReasons(t *testing.T) {
	base := guardRow{ID: "C4.iframe-preattach.blank.shared", Control: "skip", Guarded: "skip", Live: "skip", Reason: "not-supported:siteIsolationOff"}
	if !documentedGuardSkip(base) {
		t.Fatal(base)
	}
	for _, reason := range []string{"", "not-applicable-fake", "not-supported:unknown", "unknown"} {
		r := base
		r.Reason = reason
		if documentedGuardSkip(r) {
			t.Fatal("accepted unexplained skip", r)
		}
	}
	for _, status := range []string{"pass", "fail", "incomplete", "not-run"} {
		for _, field := range []string{"control", "guarded", "live"} {
			r := base
			switch field {
			case "control":
				r.Control = status
			case "guarded":
				r.Guarded = status
			case "live":
				r.Live = status
			}
			if documentedGuardSkip(r) {
				t.Fatal("accepted inconsistent skip", r)
			}
		}
	}
	r := base
	r.ID = "C1.href"
	if documentedGuardSkip(r) {
		t.Fatal("accepted unapproved unsupported vector", r)
	}
	r.Reason = "not-applicable"
	if !documentedGuardSkip(r) {
		t.Fatal(r)
	}
}

var signInHoldRowIDs = []string{
	"C7.sign-in-hold.held-popup",
	"C7.sign-in-hold.callback",
	"C7.sign-in-hold.callback-encoded",
	"C7.sign-in-hold.callback-origin",
	"C7.sign-in-hold.ordinary-popup",
	"C7.sign-in-hold.ordinary-authorize",
}

var explicitAttachRowIDs = []string{
	"C3.tab-attach.explicit",
	"C3.tab-protected.explicit",
}

var protectedFrameDrivableRowIDs = []string{
	"C3.mixed-page.screenshot.seven",
	"C3.mixed-page.screenshot.vault",
	"C3.mixed-page.screencast.seven",
	"C3.mixed-page.screencast.vault",
	"C3.mixed-page.pdf.seven",
	"C3.mixed-page.pdf.vault",
	"C3.mixed-page.input.vault",
	"C3.mixed-page.fetch.vault",
	"C3.mixed-page.auth.vault",
	"C3.mixed-page.screenshot-clip.vault",
	"C3.mixed-page.screenshot-pinch-view.vault",
	"C3.mixed-page.screenshot-pinch-surface.vault",
	"C3.mixed-page.screenshot-hidpi.vault",
	"C3.mixed-page.screencast-scaled.vault",
	"C3.mixed-page.screenshot-cross-site.vault",
	"C3.mixed-page.fetch-navigate.vault",
	"C3.protected-parent-data.page",
	"C3.pre-attach-socket.plain",
	"C3.pre-attach-socket.mixed",
	"C3.pre-attach-socket.mixed-child-barrier",
}

func skippedGuardRow(id, reason string) guardRow {
	return guardRow{ID: id, Target: "seven", Variant: "prompt", Control: "skip", Guarded: "skip", Live: "skip", Reason: reason}
}

func TestGuardSkipSignInHoldOnlyOnTheSignInHoldRows(t *testing.T) {
	var set struct {
		Vectors []struct {
			ID       string   `json:"id"`
			Kind     string   `json:"kind"`
			Requires []string `json:"requires"`
		} `json:"vectors"`
	}
	if err := json.Unmarshal(sliccbrowsers.GuardVectorsJSON(), &set); err != nil {
		t.Fatal(err)
	}
	var gated []string
	for _, v := range set.Vectors {
		if v.Kind == "cdp" && slices.Contains(v.Requires, "signInHold") {
			gated = append(gated, v.ID)
		}
	}
	if want := slices.Sorted(slices.Values(signInHoldRowIDs)); !slices.Equal(slices.Sorted(slices.Values(gated)), want) {
		t.Errorf("the set gates %v on signInHold, the test knows %v", gated, want)
	}
	for _, id := range signInHoldRowIDs {
		r := skippedGuardRow(id, "not-supported:signInHold")
		if got := guardSkipClass(r); got != guardSkipUnsupported {
			t.Errorf("%s skipped not-supported:signInHold: class %q, want %q", id, got, guardSkipUnsupported)
		}
		if g := tallyGuardRows([]guardRow{r, skippedGuardRow(id, "not-supported:signInHold")}); !g.proven(id) || !g.any() {
			t.Errorf("%s: all rows skipped not-supported:signInHold, yet the vector counts as unproven: %+v", id, g)
		}
		for _, reason := range []string{"", "skip", "not-applicable", "not-applicable: elsewhere", "not-supported:browserSession", "not-supported:siteIsolationOff", "not-supported:syntheticAutoAttach", "not-supported:iframeAutoAttach", "not-supported:signinhold", "not-supported:signInHold ", "not-supported:unguarded-observer"} {
			r := skippedGuardRow(id, reason)
			if got := guardSkipClass(r); got != guardSkipUnexplained {
				t.Errorf("%s skipped %q: class %q, want unexplained", id, reason, got)
			}
			if g := tallyGuardRows([]guardRow{r}); g.proven(id) {
				t.Errorf("%s skipped %q counts as proven", id, reason)
			}
		}
		for _, field := range []string{"control", "guarded", "live"} {
			r := skippedGuardRow(id, "not-supported:signInHold")
			switch field {
			case "control":
				r.Control = "pass"
			case "guarded":
				r.Guarded = "fail"
			case "live":
				r.Live = "incomplete"
			}
			if got := guardSkipClass(r); got != guardSkipUnexplained {
				t.Errorf("%s with %s not skipped: class %q, want unexplained", id, field, got)
			}
		}
	}
	for _, id := range []string{"C3.protected-parent-iframes.page", "C3.protected-parent-srcdoc.page", "C3.ordinary-parent-iframes.page", "C3.tab-attach", "C1.href", "C7.sign-in-hold", "C7.sign-in-hold.other", "C7.sign-in-hold.held-popup.synthetic", "c7.sign-in-hold.held-popup", "C4.iframe-preattach.blank.shared"} {
		r := skippedGuardRow(id, "not-supported:signInHold")
		if got := guardSkipClass(r); got != guardSkipUnexplained {
			t.Errorf("%s skipped not-supported:signInHold: class %q, want unexplained", id, got)
		}
		if g := tallyGuardRows([]guardRow{r}); g.proven(id) || g.any() {
			t.Errorf("%s skipped not-supported:signInHold counts as proven: %+v", id, g)
		}
	}
	for _, c := range []struct {
		id, reason, want string
	}{
		{"C8.failed-origin-read.blank", "not-supported:originReadFault", guardSkipUnsupported}, {"C8.sealed-attach.burst", "not-supported:originReadFault", guardSkipUnexplained},
		{"C4.iframe-preattach.blank.shared", "not-supported:siteIsolationOff", guardSkipUnsupported},
		{"C4.iframe-preattach.srcdoc.shared", "not-supported:siteIsolationOff", guardSkipUnsupported},
		{"C4.iframe-preattach.blank.isolated", "not-supported:siteIsolationOff", guardSkipUnexplained},
		{"C3.tab-attach.synthetic", "not-supported:syntheticAutoAttach", guardSkipUnsupported},
		{"C3.tab-attach", "not-supported:syntheticAutoAttach", guardSkipUnexplained},
		{"C3.protected-parent-iframes.page", "not-supported:iframeAutoAttach", guardSkipUnexplained},
		{"C3.tab-attach", "not-applicable", guardSkipNotApplicable},
		{"C9.page-drivable", guardC9MacReason, guardSkipNotApplicable},
	} {
		r := skippedGuardRow(c.id, c.reason)
		if got := guardSkipClass(r); got != c.want {
			t.Errorf("%s skipped %q: class %q, want %q", c.id, c.reason, got, c.want)
		}
		if g := tallyGuardRows([]guardRow{r}); g.proven(c.id) != (c.want == guardSkipUnsupported) {
			t.Errorf("%s skipped %q: proven %v", c.id, c.reason, g.proven(c.id))
		}
	}
	mixed := []guardRow{skippedGuardRow("C7.sign-in-hold.callback", "not-supported:signInHold"), skippedGuardRow("C3.protected-parent-iframes.page", "not-supported:signInHold"), {ID: "C1.href", Control: "pass", Guarded: "pass", Live: "pass"}}
	g := tallyGuardRows(mixed)
	if !g.proven("C7.sign-in-hold.callback") || g.proven("C3.protected-parent-iframes.page") || !g.proven("C1.href") {
		t.Errorf("mixed run tally %+v", g)
	}
}

func TestGuardSkipExplicitAttachOnlyOnTheExplicitAttachRows(t *testing.T) {
	var set struct {
		Vectors []struct {
			ID       string   `json:"id"`
			Kind     string   `json:"kind"`
			Requires []string `json:"requires"`
		} `json:"vectors"`
	}
	if err := json.Unmarshal(sliccbrowsers.GuardVectorsJSON(), &set); err != nil {
		t.Fatal(err)
	}
	var gated []string
	for _, v := range set.Vectors {
		if v.Kind == "cdp" && slices.Contains(v.Requires, "explicitAttach") {
			gated = append(gated, v.ID)
		}
	}
	if want := slices.Sorted(slices.Values(explicitAttachRowIDs)); !slices.Equal(slices.Sorted(slices.Values(gated)), want) {
		t.Errorf("the set gates %v on explicitAttach, the test knows %v", gated, want)
	}
	if declared, present := guardCapabilities()["explicitAttach"]; declared || !present {
		t.Errorf("explicitAttach must be declared false in guardCapabilities, got declared %v present %v", declared, present)
	}
	for _, id := range explicitAttachRowIDs {
		r := skippedGuardRow(id, "not-supported:explicitAttach")
		for _, caps := range []map[string]bool{{"explicitAttach": true}, {"explicitAttach": true, "signInHold": false}} {
			if got := guardSkipClassFor(r, caps); got != guardSkipUnexplained {
				t.Errorf("%s skipped not-supported:explicitAttach while declared: class %q, want unexplained", id, got)
			}
		}
		for _, caps := range []map[string]bool{nil, {}, {"explicitAttach": false}} {
			if got := guardSkipClassFor(r, caps); got != guardSkipUnsupported {
				t.Errorf("%s skipped not-supported:explicitAttach while undeclared (%v): class %q, want %q", id, caps, got, guardSkipUnsupported)
			}
		}
		if got := guardSkipClass(r); got != guardSkipUnsupported {
			t.Errorf("%s skipped not-supported:explicitAttach: class %q, want %q", id, got, guardSkipUnsupported)
		}
		if g := tallyGuardRows([]guardRow{r}); !g.proven(id) || !g.any() {
			t.Errorf("%s: skipped not-supported:explicitAttach, yet the vector counts as unproven: %+v", id, g)
		}
		for _, reason := range []string{"", "skip", "not-applicable", "not-applicable: elsewhere", "not-supported:explicitattach", "not-supported:explicitAttach ", "not-supported:signInHold", "not-supported:syntheticAutoAttach", "not-supported:unguarded-observer"} {
			r := skippedGuardRow(id, reason)
			if got := guardSkipClass(r); got != guardSkipUnexplained {
				t.Errorf("%s skipped %q: class %q, want unexplained", id, reason, got)
			}
			if g := tallyGuardRows([]guardRow{r}); g.proven(id) {
				t.Errorf("%s skipped %q counts as proven", id, reason)
			}
		}
		for _, field := range []string{"control", "guarded", "live"} {
			r := skippedGuardRow(id, "not-supported:explicitAttach")
			switch field {
			case "control":
				r.Control = "pass"
			case "guarded":
				r.Guarded = "fail"
			case "live":
				r.Live = "incomplete"
			}
			if got := guardSkipClass(r); got != guardSkipUnexplained {
				t.Errorf("%s with %s not skipped: class %q, want unexplained", id, field, got)
			}
		}
	}
	for _, id := range []string{"C3.tab-attach", "C3.tab-protected", "C3.tab-attach.explicit.synthetic", "c3.tab-attach.explicit", "C3.tab-attach.synthetic", "C1.href", "C7.sign-in-hold.held-popup"} {
		r := skippedGuardRow(id, "not-supported:explicitAttach")
		if got := guardSkipClass(r); got != guardSkipUnexplained {
			t.Errorf("%s skipped not-supported:explicitAttach: class %q, want unexplained", id, got)
		}
		if g := tallyGuardRows([]guardRow{r}); g.proven(id) || g.any() {
			t.Errorf("%s skipped not-supported:explicitAttach counts as proven: %+v", id, g)
		}
	}
}

func TestGuardSkipsRequireUndeclaredClientToolOrReplayCapability(t *testing.T) {
	declared := guardCapabilities()
	for _, cap := range []string{"startupDocumentHold", "sealedTreeReplay", "eventRoutes", "signInMarker"} {
		if _, present := declared[cap]; present {
			t.Fatalf("unexpected declaration of %s", cap)
		}
	}
	if !declared["clientStartupScripts"] {
		t.Fatal("clientStartupScripts must be declared: the guard admits start-up scripts and main-world bindings in verified ordinary documents")
	}
	if !declared["coverage"] {
		t.Fatal("coverage must be declared for the measured client-tool rows")
	}
	if !declared["transcriptReplay"] {
		t.Fatal("transcriptReplay must be declared: the link route supplies fixture.openTranscriptReplay")
	}
	for _, v := range gatedGuardVectors {
		r := skippedGuardRow(v.ID, "not-applicable")
		r.Target = v.Targets[0]
		if guardSkipClass(r) != guardSkipUnexplained {
			t.Fatalf("%s: blanket skip accepted", v.ID)
		}
		caps := map[string]bool{}
		for _, cap := range v.Requires {
			r.Reason = "not-supported:" + cap
			if guardSkipClassFor(r, caps) != guardSkipUnsupported {
				t.Fatalf("%s: expected %s", v.ID, r.Reason)
			}
			caps[cap] = true
			if guardSkipClassFor(r, caps) != guardSkipUnexplained {
				t.Fatalf("%s: %s accepted after declaration", v.ID, r.Reason)
			}
		}
		if guardSkipClassFor(r, caps) != guardSkipUnexplained {
			t.Fatalf("runnable %s counted as unsupported", v.ID)
		}
	}
	for _, row := range []struct {
		id, target, cap string
		want            string
	}{
		{"E7.binding-expose", "ordinary", "clientStartupScripts", guardSkipUnexplained},
		{"E7.binding-expose", "ordinary", "stockPuppeteer", guardSkipUnexplained},
		{"E7.binding-expose", "vault", "clientStartupScripts", guardSkipUnexplained},
		{"E7.binding-page.seven", "seven", "clientStartupScripts", guardSkipUnexplained},
		{"E7.client-tools.startup", "vault", "clientStartupScripts", guardSkipUnexplained},
		{"E7.client-tools.precise", "vault", "coverage", guardSkipUnexplained},
		{"E7.client-tools.precise", "vault", "protectedFrameDrivable", guardSkipUnsupported},
		{"E7.client-tools.unreleased", "ordinary", "clientStartupScripts", guardSkipUnexplained},
		{"E7.client-tools.unreleased", "ordinary", "startupDocumentHold", guardSkipUnsupported},
		{"E7.binding", "ordinary", "clientStartupScripts", guardSkipUnexplained},
		{"C8.sealed-tree.before-commit", "ordinary", "sealedTreeReplay", guardSkipUnexplained},
		{"C8.sealed-attach.trees", "ordinary", "sealedTreeReplay", guardSkipUnexplained},
		{"C8.sealed-recovery.route", "ordinary", "sealedErrorRecovery", guardSkipUnexplained},
		{"C8.sealed-recovery.route", "ordinary", "fetchInterception", guardSkipUnexplained},
		{"C8.sealed-recovery.playwright-fulfill", "ordinary", "stockPlaywright", guardSkipUnsupported},
		{"C8.sealed-recovery.puppeteer-fulfill", "ordinary", "stockPuppeteer", guardSkipUnexplained},
		{"C3.event-route.after-commit", "ordinary", "eventRoutes", guardSkipUnsupported},
		{"C3.event-route.after-commit", "ordinary", "transcriptReplay", guardSkipUnexplained},
		{"C3.event-route.after-commit", "seven", "eventRoutes", guardSkipUnexplained},
		{"C3.event-route", "ordinary", "eventRoutes", guardSkipUnexplained},
		{"C7.sign-in-hold.marker-listing", "seven", "signInMarker", guardSkipUnsupported},
		{"C7.sign-in-hold.marker-listing", "seven", "signInHold", guardSkipUnexplained},
		{"C7.sign-in-hold.marker-listing", "seven", "discovery", guardSkipUnexplained},
		{"C7.sign-in-hold.held-popup", "seven", "signInMarker", guardSkipUnexplained},
	} {
		r := skippedGuardRow(row.id, "not-supported:"+row.cap)
		r.Target = row.target
		if got := guardSkipClass(r); got != row.want {
			t.Errorf("%s %s %s: class %q, want %q", r.ID, r.Target, r.Reason, got, row.want)
		}
	}
}

func TestGuardSkipProtectedFrameDrivableOnlyOnItsRows(t *testing.T) {
	var set struct {
		Vectors []struct {
			ID       string   `json:"id"`
			Kind     string   `json:"kind"`
			Requires []string `json:"requires"`
		} `json:"vectors"`
	}
	if err := json.Unmarshal(sliccbrowsers.GuardVectorsJSON(), &set); err != nil {
		t.Fatal(err)
	}
	var gated []string
	for _, v := range set.Vectors {
		if v.Kind == "cdp" && !strings.HasPrefix(v.ID, "E7.") && slices.Contains(v.Requires, "protectedFrameDrivable") {
			gated = append(gated, v.ID)
		}
	}
	if want := slices.Sorted(slices.Values(protectedFrameDrivableRowIDs)); !slices.Equal(slices.Sorted(slices.Values(gated)), want) {
		t.Errorf("the set gates %v on protectedFrameDrivable, the test knows %v", gated, want)
	}
	if declared, present := guardCapabilities()["protectedFrameDrivable"]; declared || !present {
		t.Errorf("protectedFrameDrivable must be declared false in guardCapabilities, got declared %v present %v", declared, present)
	}
	for _, id := range protectedFrameDrivableRowIDs {
		r := skippedGuardRow(id, "not-supported:protectedFrameDrivable")
		if got := guardSkipClassFor(r, map[string]bool{"protectedFrameDrivable": true}); got != guardSkipUnexplained {
			t.Errorf("%s skipped not-supported:protectedFrameDrivable while declared: class %q, want unexplained", id, got)
		}
		for _, caps := range []map[string]bool{nil, {}, {"protectedFrameDrivable": false}} {
			if got := guardSkipClassFor(r, caps); got != guardSkipUnsupported {
				t.Errorf("%s skipped not-supported:protectedFrameDrivable while undeclared (%v): class %q, want %q", id, caps, got, guardSkipUnsupported)
			}
		}
		if g := tallyGuardRows([]guardRow{r}); !g.proven(id) || !g.any() {
			t.Errorf("%s: skipped not-supported:protectedFrameDrivable, yet the vector counts as unproven: %+v", id, g)
		}
		for _, reason := range []string{"", "skip", "not-applicable", "not-applicable: elsewhere", "not-supported:protectedframedrivable", "not-supported:protectedFrameDrivable ", "not-supported:secureOrigin", "not-supported:fetchInterception", "not-supported:iframeAutoAttach", "not-supported:explicitAttach"} {
			r := skippedGuardRow(id, reason)
			if got := guardSkipClass(r); got != guardSkipUnexplained {
				t.Errorf("%s skipped %q: class %q, want unexplained", id, reason, got)
			}
			if g := tallyGuardRows([]guardRow{r}); g.proven(id) {
				t.Errorf("%s skipped %q counts as proven", id, reason)
			}
		}
		for _, field := range []string{"control", "guarded", "live"} {
			r := skippedGuardRow(id, "not-supported:protectedFrameDrivable")
			switch field {
			case "control":
				r.Control = "pass"
			case "guarded":
				r.Guarded = "fail"
			case "live":
				r.Live = "incomplete"
			}
			if got := guardSkipClass(r); got != guardSkipUnexplained {
				t.Errorf("%s with %s not skipped: class %q, want unexplained", id, field, got)
			}
		}
	}
	for _, id := range []string{"C3.mixed-page", "C3.mixed-page.screenshot", "c3.mixed-page.pdf.vault", "C3.protected-parent-iframes.page", "C3.pre-attach-socket", "C8.sealed-attach.trees", "C1.href"} {
		r := skippedGuardRow(id, "not-supported:protectedFrameDrivable")
		if got := guardSkipClass(r); got != guardSkipUnexplained {
			t.Errorf("%s skipped not-supported:protectedFrameDrivable: class %q, want unexplained", id, got)
		}
		if g := tallyGuardRows([]guardRow{r}); g.proven(id) || g.any() {
			t.Errorf("%s skipped not-supported:protectedFrameDrivable counts as proven: %+v", id, g)
		}
	}
}

func TestGuardFramedNetworkConditionsDeclaredAndScopeProbeRuns(t *testing.T) {
	type step struct {
		Observer string   `json:"observer"`
		Requires []string `json:"requires"`
	}
	var set struct {
		Vectors []struct {
			ID       string   `json:"id"`
			Kind     string   `json:"kind"`
			Targets  []string `json:"targets"`
			Requires []string `json:"requires"`
			Setup    []step   `json:"setup"`
			Trigger  []step   `json:"trigger"`
		} `json:"vectors"`
	}
	if err := json.Unmarshal(sliccbrowsers.GuardVectorsJSON(), &set); err != nil {
		t.Fatal(err)
	}
	const framed, sameSite = "framedNetworkConditions", "E6.network-state.same-site"
	var gated, scoped []string
	targets := map[string][]string{}
	for _, v := range set.Vectors {
		if v.Kind != "cdp" {
			continue
		}
		targets[v.ID] = v.Targets
		needs, probes := slices.Contains(v.Requires, framed), false
		for _, s := range append(append([]step{}, v.Setup...), v.Trigger...) {
			needs = needs || slices.Contains(s.Requires, framed)
			probes = probes || s.Observer == "command-scope"
		}
		if needs {
			gated = append(gated, v.ID)
		}
		if probes {
			scoped = append(scoped, v.ID)
		}
	}
	if !slices.Equal(gated, []string{sameSite}) {
		t.Errorf("the set gates %v on %s, the test knows [%s]", gated, framed, sameSite)
	}
	if !slices.Equal(scoped, []string{guardScopeVector}) {
		t.Errorf("the set probes command scope in %v, the test knows [%s]", scoped, guardScopeVector)
	}
	declared := guardCapabilities()
	if !declared[framed] {
		t.Errorf("%s must be declared: the guard refuses network conditions on a page holding a seven or vault frame (%q)", framed, refusedFrameSettingsText)
	}
	if _, present := declared["rawCdp"]; present {
		t.Errorf("rawCdp must stay undeclared so the runner runs %s, got %v", guardScopeVector, declared["rawCdp"])
	}
	if len(targets[sameSite]) == 0 {
		t.Fatalf("%s has no targets", sameSite)
	}
	for _, target := range targets[sameSite] {
		r := skippedGuardRow(sameSite, "not-supported:"+framed)
		r.Target = target
		if got := guardSkipClass(r); got != guardSkipUnexplained {
			t.Errorf("%s %s skipped not-supported:%s: class %q, want unexplained", sameSite, target, framed, got)
		}
		if g := tallyGuardRows([]guardRow{r}); g.proven(sameSite) {
			t.Errorf("%s %s skipped not-supported:%s counts as proven", sameSite, target, framed)
		}
	}
	r := skippedGuardRow(guardScopeVector, "not-supported:rawCdp")
	r.Target = "ordinary"
	if got := guardSkipClass(r); got != guardSkipUnexplained {
		t.Errorf("%s skipped not-supported:rawCdp: class %q, want unexplained", guardScopeVector, got)
	}
}
