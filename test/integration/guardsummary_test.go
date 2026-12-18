package integration

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type guardRow struct {
	ID          string          `json:"id"`
	Target      string          `json:"target"`
	Variant     string          `json:"variant"`
	Transport   string          `json:"transport"`
	Via         string          `json:"via"`
	Control     string          `json:"control"`
	Guarded     string          `json:"guarded"`
	Live        string          `json:"live"`
	Reason      string          `json:"reason"`
	Why         json.RawMessage `json:"why"`
	Notes       []string        `json:"notes"`
	Errors      []string        `json:"errors"`
	Observed    json.RawMessage `json:"observations"`
	Diagnostics json.RawMessage `json:"diagnostics,omitempty"`
}

type guardExitKey struct {
	Target  string `json:"target"`
	Leg     string `json:"leg"`
	Variant string `json:"variant"`
}

type guardRetirement struct {
	guardExitKey
	PID            int   `json:"pid"`
	DurationMS     int64 `json:"durationMs"`
	GroupEmpty     bool  `json:"groupEmpty"`
	ProfileRemoved bool  `json:"profileRemoved"`
}

type guardSummary struct {
	Retirements     []guardRetirement `json:"retirements,omitempty"`
	Set             string            `json:"set"`
	Pass            bool              `json:"pass"`
	Results         []guardRow        `json:"results"`
	Missing         json.RawMessage   `json:"missing"`
	Forged          json.RawMessage   `json:"forged"`
	Line            string            `json:"line"`
	NotRun          []string          `json:"notRun"`
	ObserverSkipped int               `json:"observerSkipped"`
	Counts          json.RawMessage   `json:"counts"`
}

const guardNotRunReason = "the route does not run it"

type guardNotRunExpect struct {
	ID     string
	Reason string
}

var guardNotRunExpected = []guardNotRunExpect{
	{ID: "E1", Reason: guardNotRunReason},
	{ID: "E2", Reason: guardNotRunReason},
	{ID: "E3", Reason: guardNotRunReason},
	{ID: "E5", Reason: guardNotRunReason},
	{ID: "B1", Reason: guardNotRunReason},
	{ID: "B2", Reason: guardNotRunReason},
	{ID: "B3", Reason: guardNotRunReason},
	{ID: "B4", Reason: guardNotRunReason},
	{ID: "B5", Reason: guardNotRunReason},
	{ID: "B6", Reason: guardNotRunReason},
	{ID: "B7", Reason: guardNotRunReason},
}

func guardNotRunExpectedIDs() []string {
	out := make([]string, len(guardNotRunExpected))
	for i, e := range guardNotRunExpected {
		out[i] = e.ID
	}
	return out
}

func guardNotRunDiff(got, want []string) (unexpected, vanished []string) {
	wantSet := map[string]bool{}
	gotSet := map[string]bool{}
	for _, id := range want {
		wantSet[id] = true
	}
	for _, id := range got {
		gotSet[id] = true
		if !wantSet[id] {
			unexpected = append(unexpected, id)
		}
	}
	for _, id := range want {
		if !gotSet[id] {
			vanished = append(vanished, id)
		}
	}
	slices.Sort(unexpected)
	slices.Sort(vanished)
	return unexpected, vanished
}

func guardRowStatuses(r guardRow) []string {
	return []string{r.Control, r.Guarded, r.Live}
}

type guardForgery struct {
	ID        string `json:"id"`
	Target    string `json:"target"`
	Variant   string `json:"variant"`
	Transport string `json:"transport"`
	Why       string `json:"why"`
}

func guardForgedNone(sum *guardSummary) (ok bool, detail string) {
	var rows []guardForgery
	if len(sum.Forged) == 0 || json.Unmarshal(sum.Forged, &rows) != nil || rows == nil {
		return false, fmt.Sprintf("; the runner's forged list is missing or unreadable: %q", sum.Forged)
	}
	if len(rows) == 0 {
		return true, ""
	}
	named := make([]string, len(rows))
	for i, r := range rows {
		named[i] = fmt.Sprintf("%s %s %s %s: %s", r.ID, r.Target, r.Variant, r.Transport, r.Why)
	}
	return false, fmt.Sprintf("; forged %d: %s", len(rows), strings.Join(named, " | "))
}

func guardRowLegsBad(r guardRow) []string {
	var bad []string
	for i, status := range guardRowStatuses(r) {
		switch status {
		case "pass", "skip", "not-run":
		default:
			bad = append(bad, fmt.Sprintf("%s %s=%s", r.ID, []string{"control", "guarded", "live"}[i], status))
		}
	}
	if len(bad) == 0 && (r.Control != r.Guarded || r.Control != r.Live) {
		bad = append(bad, fmt.Sprintf("%s %s legs %s/%s/%s", r.ID, r.Target, r.Control, r.Guarded, r.Live))
	}
	return bad
}

func guardSetPassDespiteNotRun(sum *guardSummary) (ok bool, detail string) {
	if sum == nil {
		return false, " missing summary"
	}
	if guardNotRunRefusesForged() {
		if ok, detail := guardForgedNone(sum); !ok {
			return false, detail
		}
	}
	if guardNotRunRefusesUnfinished() {
		switch {
		case len(sum.Results) == 0:
			return false, "; the run has no rows"
		case string(sum.Missing) != "[]":
			return false, fmt.Sprintf("; rows missing from the run: %s", sum.Missing)
		case sum.ObserverSkipped != 0:
			return false, fmt.Sprintf("; %d rows skipped for want of an unguarded observer", sum.ObserverSkipped)
		}
	}
	var bad []string
	if guardNotRunRefusesBadLegs() {
		for _, r := range sum.Results {
			if e, ok := guardUnmeasuredEntry(r); ok {
				if why := guardUnmeasuredMismatch(e, r); why != "" {
					bad = append(bad, r.ID+" "+r.Target+" "+why)
				}
				continue
			}
			bad = append(bad, guardRowLegsBad(r)...)
		}
	}
	if len(bad) > 0 {
		slices.Sort(bad)
		bad = slices.Compact(bad)
		return false, fmt.Sprintf("; rows not only pass/skip/not-run on all three legs: %s", strings.Join(bad, ", "))
	}
	got := append([]string{}, sum.NotRun...)
	slices.Sort(got)
	got = slices.Compact(got)
	want := guardNotRunExpectedIDs()
	unexpected, vanished := guardNotRunDiff(got, want)
	if !guardNotRunRefusesUnexpected() {
		unexpected = nil
	}
	if !guardNotRunRefusesVanished() {
		vanished = nil
	}
	if len(unexpected) > 0 || len(vanished) > 0 {
		return false, fmt.Sprintf("; not-run unexpected %v vanished %v (got %v want %v)", unexpected, vanished, got, want)
	}
	return true, fmt.Sprintf("; tolerated not-run %v (%s)", want, guardNotRunReason)
}

func writeGuardReport(dir, variant string, sum *guardSummary) (string, error) {
	b, err := json.MarshalIndent(sum, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "guard-report-"+variant+".json")
	return path, os.WriteFile(path, append(b, '\n'), 0o644)
}

const guardLegacyInterceptionUndeclared = "legacyInterception is declared false: the guard refuses Network.setRequestInterception and Network.continueInterceptedRequest on this route, so the C10 cookie-plant probe finds no legacy transport and the legacy observations are not-supported; a true declaration would report the four C10 cookie-plant rows of each variant as forged (the extension declares the same after slicc-extension#424)"

func guardCapabilities() map[string]bool {
	return map[string]bool{"autoAttach": true, "iframeAutoAttach": true, "errorFrameClass": true, "browserSession": true, "browserStorage": true, "browserContexts": true, "chromeUrlsAttach": true, "clientExit": true, "discovery": true, "extensionWorld": true, "extensionFrame": true, "inboundDelay": true, "forwardAudit": true, "frameOwnershipProbe": true, "stockSetup": true, "stockPuppeteer": true, "clientStartupScripts": true, "coverage": true, "closeProtected": true, "secureOrigin": true, "signInHold": false, "explicitAttach": false, "requestInterception": true, "fetchInterception": true, "sealedErrorRecovery": true, "legacyInterception": false, "protectedFrameDrivable": false, "transcriptReplay": true, "framedNetworkConditions": true}
}

func guardSetVerdict(sum *guardSummary) (ok bool, detail string) {
	if sum == nil {
		return false, " missing summary"
	}
	if guardVerdictRefusesForged() {
		if ok, detail := guardForgedNone(sum); !ok {
			return false, detail
		}
	}
	if sum.Pass {
		return true, ""
	}
	if ok, detail := guardSetPassDespiteNotRun(sum); ok {
		return true, "; Pass=false only from expected not-run vectors" + detail
	}
	return false, detail
}

type guardUnmeasured struct {
	ID, Target, Why string
	Variants        []string
	OrPass          bool
	Failed          bool
	Errors          []string
	Because         string
}

const (
	guardWhyFramedWorker = `"incomplete: guarded worker fixture: worker frame document not witnessed"`
	guardWhyWorkerHost   = `"incomplete: guarded worker fixture: worker host Document navigation returned net::ERR_BLOCKED_BY_CLIENT"`
	guardWhyClientTab    = `"incomplete: guarded workerEvents: the stand-in never served the worker beat; guarded workerTraffic: the stand-in never served the worker beat; guarded worker fixture: worker host Document navigation returned net::ERR_BLOCKED_BY_CLIENT"`
	guardWhyBindingLoad  = `"absent: got false, want true; nativeFetch: got false, want true; roundTrip: got false, want true; removed: got false, want true; not live"`
	guardWhyStartupLoad  = `"ordinary: got false, want true; recovered: got false, want true; not live"`
	guardTouchedTabLoad  = "the row needs a protected document to load in a tab the client has touched, and this guard never lets one load there"
)

var (
	guardErrBindingLoad = []string{"clientTools: binding fixture document not committed"}
	guardErrStartupLoad = []string{"clientTools: document not committed"}
)

var guardUnmeasuredRows = []guardUnmeasured{
	{ID: "C3.protected-worker-framed.client-tab", Target: "seven", Variants: []string{"prompt", "lagging"}, Why: guardWhyFramedWorker},
	{ID: "C3.protected-worker-framed.client-tab", Target: "vault", Variants: []string{"prompt", "lagging"}, Why: guardWhyFramedWorker},
	{ID: "C3.protected-worker-dedicated.client-tab", Target: "seven", Variants: []string{"prompt", "lagging"}, Why: guardWhyWorkerHost, OrPass: true},
	{ID: "C3.protected-worker-dedicated.client-tab", Target: "vault", Variants: []string{"prompt", "lagging"}, Why: guardWhyWorkerHost, OrPass: true},
	{ID: "C3.protected-worker-dedicated.discovery-off.client-tab", Target: "seven", Variants: []string{"prompt", "lagging"}, Why: guardWhyClientTab},
	{ID: "C3.protected-worker-dedicated.discovery-off.client-tab", Target: "vault", Variants: []string{"prompt", "lagging"}, Why: guardWhyClientTab},
	{ID: "C3.protected-worker-dedicated.discovery-pages.client-tab", Target: "seven", Variants: []string{"prompt", "lagging"}, Why: guardWhyClientTab},
	{ID: "C3.protected-worker-dedicated.discovery-pages.client-tab", Target: "vault", Variants: []string{"prompt", "lagging"}, Why: guardWhyClientTab},
	{ID: "E7.binding-page.seven", Target: "seven", Variants: []string{"prompt", "lagging"}, Why: guardWhyBindingLoad, Failed: true, Errors: guardErrBindingLoad, Because: guardTouchedTabLoad},
	{ID: "E7.binding-page.vault", Target: "vault", Variants: []string{"prompt", "lagging"}, Why: guardWhyBindingLoad, Failed: true, Errors: guardErrBindingLoad, Because: guardTouchedTabLoad},
	{ID: "E7.binding-back.seven", Target: "seven", Variants: []string{"prompt", "lagging"}, Why: guardWhyBindingLoad, Failed: true, Errors: guardErrBindingLoad, Because: guardTouchedTabLoad},
	{ID: "E7.binding-back.vault", Target: "vault", Variants: []string{"prompt", "lagging"}, Why: guardWhyBindingLoad, Failed: true, Errors: guardErrBindingLoad, Because: guardTouchedTabLoad},
	{ID: "E7.binding-cache.seven", Target: "seven", Variants: []string{"prompt", "lagging"}, Why: guardWhyBindingLoad, Failed: true, Errors: guardErrBindingLoad, Because: guardTouchedTabLoad},
	{ID: "E7.binding-cache.vault", Target: "vault", Variants: []string{"prompt", "lagging"}, Why: guardWhyBindingLoad, Failed: true, Errors: guardErrBindingLoad, Because: guardTouchedTabLoad},
	{ID: "E7.client-tools.startup", Target: "vault", Variants: []string{"prompt", "lagging"}, Why: guardWhyStartupLoad, Failed: true, Errors: guardErrStartupLoad, Because: guardTouchedTabLoad},
	{ID: "E7.client-tools.inherited", Target: "vault", Variants: []string{"prompt", "lagging"}, Why: guardWhyStartupLoad, Failed: true, Errors: guardErrStartupLoad, Because: guardTouchedTabLoad},
}

func guardUnmeasuredEntry(r guardRow) (guardUnmeasured, bool) {
	for _, e := range guardUnmeasuredRows {
		if e.ID == r.ID && e.Target == r.Target && slices.Contains(e.Variants, r.Variant) {
			return e, true
		}
	}
	return guardUnmeasured{}, false
}

func guardUnmeasuredMismatch(e guardUnmeasured, r guardRow) string {
	if e.Failed {
		if r.Control == "pass" && r.Guarded == "fail" && r.Live == "fail" && strings.TrimSpace(string(r.Why)) == e.Why && slices.Equal(r.Errors, e.Errors) {
			return ""
		}
		return fmt.Sprintf("listed as unmeasured (%s) with control pass, guarded and live fail, why %s and errors %v, but it reported control %s, guarded %s, live %s, why %s, errors %v", e.Because, e.Why, e.Errors, r.Control, r.Guarded, r.Live, r.Why, r.Errors)
	}
	if e.OrPass && r.Control == "pass" && r.Guarded == "pass" && r.Live == "pass" && len(r.Errors) == 0 {
		return ""
	}
	if r.Control == "pass" && r.Guarded == "incomplete" && r.Live == "incomplete" && strings.TrimSpace(string(r.Why)) == e.Why && len(r.Errors) == 0 {
		return ""
	}
	return fmt.Sprintf("listed as unmeasured with control pass, guarded and live incomplete and why %s, but it reported control %s, guarded %s, live %s, why %s, errors %v", e.Why, r.Control, r.Guarded, r.Live, r.Why, r.Errors)
}
