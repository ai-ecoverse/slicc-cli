package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/cdp"
)

func serveStockPuppeteer(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.Path != "/vendor/puppeteer-core-browser.js" {
		return false
	}
	http.ServeFile(w, r, filepath.Join("..", "..", "node_modules", "puppeteer-core", "lib", "es5-iife", "puppeteer-core-browser.js"))
	return true
}

func historyRestoreChromeFixture(t *testing.T) *httptest.Server {
	t.Helper()
	files := http.FileServer(http.Dir(filepath.Join("testdata", "link")))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if serveStockPuppeteer(w, r) {
			return
		}
		_, port, _ := strings.Cut(r.Host, ":")
		frame := "http://frame.other.test:" + port + "/inner"
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/seven-framed":
			_, _ = fmt.Fprintf(w, `<!doctype html><body><script type="module" src="/page.js"></script><iframe src="%s"></iframe>`, frame)
		case "/seven-host":
			_, _ = fmt.Fprint(w, `<!doctype html><body><script type="module" src="/page.js"></script>`)
			if r.URL.Query().Has("restore-order") {
				_, _ = fmt.Fprint(w, `<script>addEventListener("pageshow", e => { if (e.persisted) console.info("history-pageshow-persisted") })</script>`)
			}
		case "/seven-marked":
			_, _ = fmt.Fprint(w, `<!doctype html><html><head><title>HS_B2_MARKER_7f3a9c title</title></head><body><!-- HS_B2_MARKER_7f3a9c comment --><p id="marked" data-mark="HS_B2_MARKER_7f3a9c">HS_B2_MARKER_7f3a9c text</p></body></html>`)
		case "/ordinary":
			_, _ = fmt.Fprint(w, `<!doctype html><body><p id="ordinary">ordinary</p>`)
		case "/inner":
			_, _ = fmt.Fprint(w, `<!doctype html><body><p id="inner">inner</p>`)
		default:
			w.Header().Del("Content-Type")
			files.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

var historyRestoreURLLike = regexp.MustCompile(`(?i)(https?://|chrome-error:|blob:|data:)`)

func historyRestoreNeutralGuardLines(raw string) []string {
	var out []string
	for _, line := range strings.Split(raw, "\n") {
		if !strings.Contains(line, "cdp:") {
			continue
		}
		if historyRestoreURLLike.MatchString(line) {
			continue
		}
		out = append(out, line)
	}
	return out
}

func historyRestoreInterestingGuardLine(line string) bool {
	keys := []string{
		"stream", "holding", "history confirm", "history hold", "deadline", "attachSeq=", "readSeq=",
		"unresolved-owner", "secondReads", "protecting", "detaching", "browser-endpoints-denied",
		"refusing", "refused",
	}
	for _, k := range keys {
		if strings.Contains(line, k) {
			return true
		}
	}
	return false
}

func historyRestoreIDPrefix(id string) string {
	if len(id) <= 8 {
		return id
	}
	return id[:8]
}

func historyRestoreEventTargetID(ev cdp.Event) string {
	var params struct {
		TargetInfo struct {
			TargetID string `json:"targetId"`
			Type     string `json:"type"`
		} `json:"targetInfo"`
		TargetID string `json:"targetId"`
		Frame    struct {
			ID string `json:"id"`
		} `json:"frame"`
		SessionID string `json:"sessionId"`
	}
	_ = json.Unmarshal(ev.Params, &params)
	switch {
	case params.TargetInfo.TargetID != "":
		return params.TargetInfo.TargetID
	case params.TargetID != "":
		return params.TargetID
	case params.Frame.ID != "":
		return params.Frame.ID
	default:
		return ""
	}
}

func historyRestoreRequireChrome(t *testing.T) {
	t.Helper()
	if findChrome() == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("step=chrome: CI Chrome required")
		}
		t.Skip(harnessChromeNotice)
	}
}

func historyRestoreChromeStep(t *testing.T) func(string, error) {
	t.Helper()
	return func(name string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("step=%s: %v", name, err)
		}
	}
}

type hrChromeTimedEvt struct {
	src    string
	method string
	id     string
	ms     int64
}

type hrChromeHoldStats struct {
	held            int
	unresolvedHeld  int
	secondReads     int
	deadlineHolds   int
	deadlineByKind  map[string]int
	resolveWaitMs   []string
	deliveredAttach int
	deliveredRead   int
	readsPerHold    []string
}

func historyRestoreParseHoldStats(neutral []string) hrChromeHoldStats {
	s := hrChromeHoldStats{deadlineByKind: map[string]int{}}
	attachSeqRe := regexp.MustCompile(`attachSeq=(\d+)`)
	readSeqRe := regexp.MustCompile(`readSeq=(\d+)`)
	readSeqsRe := regexp.MustCompile(`readSeqs=(\[[^\]]*\])`)
	secondReadsRe := regexp.MustCompile(`secondReads=(\d+)`)
	for _, line := range neutral {
		if strings.Contains(line, "holding a child of a history-locked page") || strings.Contains(line, "holding an explicit attach of a child of a history-locked page") {
			s.held++
		}
		if strings.Contains(line, "holding unresolved-owner child") {
			s.unresolvedHeld++
			s.held++
		}
		if strings.Contains(line, "history confirm reissued after stale in-flight read") {
			s.secondReads++
		}
		if strings.Contains(line, "reached deadline") || strings.Contains(line, "reached its deadline") {
			s.deadlineHolds++
		}
		if strings.Contains(line, "history hold delivered") || strings.Contains(line, "history hold hidden") {
			am := attachSeqRe.FindStringSubmatch(line)
			rm := readSeqRe.FindStringSubmatch(line)
			rs := readSeqsRe.FindStringSubmatch(line)
			sr := secondReadsRe.FindStringSubmatch(line)
			if len(am) == 2 && len(rm) == 2 {
				var attachSeq, readSeq int
				_, _ = fmt.Sscanf(am[1], "%d", &attachSeq)
				_, _ = fmt.Sscanf(rm[1], "%d", &readSeq)
				readSeqs := ""
				holdSecondReads := ""
				if len(rs) == 2 {
					readSeqs = rs[1]
				}
				if len(sr) == 2 {
					holdSecondReads = sr[1]
				}
				s.readsPerHold = append(s.readsPerHold, fmt.Sprintf("attachSeq=%d readSeq=%d readSeqs=%s secondReads=%s delivered=%t", attachSeq, readSeq, readSeqs, holdSecondReads, strings.Contains(line, "history hold delivered")))
				if strings.Contains(line, "history hold delivered") {
					s.deliveredAttach = attachSeq
					s.deliveredRead = readSeq
				}
			}
		}
		if strings.Contains(line, "unresolved-owner child reached deadline") {
			kind := "unknown"
			if i := strings.Index(line, "kind="); i >= 0 {
				rest := line[i+5:]
				if j := strings.IndexByte(rest, ' '); j >= 0 {
					kind = rest[:j]
				} else {
					kind = rest
				}
			}
			s.deadlineByKind[kind]++
		}
		if strings.Contains(line, "unresolved-owner child resolved") && strings.Contains(line, "waitedMs=") {
			if i := strings.Index(line, "waitedMs="); i >= 0 {
				s.resolveWaitMs = append(s.resolveWaitMs, strings.TrimSpace(line[i+len("waitedMs="):]))
			}
		}
	}
	return s
}

func historyRestoreLogOrdered(t *testing.T, events []hrChromeTimedEvt) {
	t.Helper()
	for _, ev := range events {
		if ev.src == "guard" {
			t.Logf("ordered +%dms src=guard line=%s", ev.ms, ev.method)
			continue
		}
		t.Logf("ordered +%dms src=%s method=%s targetIdPrefix=%s", ev.ms, ev.src, ev.method, ev.id)
	}
}

func TestCDPHistoryRestoreChromeSafetyRestoredProtected(t *testing.T) {
	historyRestoreRequireChrome(t)
	fixture := historyRestoreChromeFixture(t)
	port := fixture.URL[strings.LastIndexByte(fixture.URL, ':')+1:]
	seven := "http://seven.protected.test:" + port
	ordinary := "http://page.ordinary.test:" + port
	frameHost := "http://frame.other.test:" + port
	b := launchBrowserOn(t, 0,
		"--site-per-process",
		"--enable-features=BackForwardCache",
		"--disable-features=BackForwardCacheMemoryControls",
		"--unsafely-treat-insecure-origin-as-secure="+seven,
		"--host-resolver-rules=MAP *.test 127.0.0.1",
	)
	step := historyRestoreChromeStep(t)
	host, err := b.tryOpenPage(t, seven+"/seven-framed")
	step("open-protected-framed", err)
	deadline := time.Now().Add(15 * time.Second)
	var childIDs []string
	for time.Now().Before(deadline) {
		var res struct {
			TargetInfos []struct {
				TargetID string `json:"targetId"`
				Type     string `json:"type"`
				URL      string `json:"url"`
			} `json:"targetInfos"`
		}
		listCtx, listCancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := b.client.Call(listCtx, "", "Target.getTargets", map[string]any{}, &res)
		listCancel()
		if err == nil {
			childIDs = childIDs[:0]
			for _, info := range res.TargetInfos {
				if info.Type == "iframe" && strings.HasPrefix(info.URL, frameHost) {
					childIDs = append(childIDs, info.TargetID)
				}
			}
			if len(childIDs) > 0 {
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if len(childIDs) == 0 {
		t.Fatalf("step=list-third-party-iframe: protected page never grew a third-party iframe")
	}
	t.Logf("step=list-third-party-iframe observer=unguarded count=%d", len(childIDs))
	childSet := map[string]bool{}
	for _, id := range childIDs {
		childSet[id] = true
	}
	linkHost, err := b.tryOpenPage(t, seven+"/seven-host")
	step("open-seven-host", err)
	env := &linkEnv{t: t, b: b, origin: seven, p: linkHost}
	env.a = startAttach(t, "--cdp", b.endpoint, "--origin", seven, "--name", "history-restore-chrome-safety")
	env.waitUp("")
	var hello struct {
		Browsers []helloBrowser `json:"browsers"`
	}
	env.p.eval("linkTest.ready()", &hello)
	if len(hello.Browsers) != 1 {
		t.Fatalf("step=linkTest.ready: browsers count=%d", len(hello.Browsers))
	}
	browser := hello.Browsers[0].ID
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	step("navigate-ordinary", host.session.Call(ctx, "Page.navigate", map[string]any{"url": ordinary + "/ordinary"}, nil))
	time.Sleep(500 * time.Millisecond)
	var create struct {
		TargetID string `json:"targetId"`
	}
	step("observer-create-about-blank", b.client.Call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank"}, &create))
	observerSession, err := b.client.Attach(ctx, create.TargetID)
	step("observer-attach-about-blank", err)
	t.Cleanup(func() { b.closeTarget(create.TargetID) })
	var hist struct {
		CurrentIndex int `json:"currentIndex"`
		Entries      []struct {
			ID  int    `json:"id"`
			URL string `json:"url"`
		} `json:"entries"`
	}
	if err := host.session.Call(ctx, "Page.getNavigationHistory", map[string]any{}, &hist); err != nil {
		t.Fatalf("step=getNavigationHistory: %v", err)
	}
	var sevenEntry int
	for _, e := range hist.Entries {
		if strings.HasPrefix(e.URL, seven) {
			sevenEntry = e.ID
			break
		}
	}
	if sevenEntry == 0 {
		t.Fatalf("step=find-protected-history-entry: protected entry missing from navigation history entries=%d", len(hist.Entries))
	}
	if err := observerSession.Call(ctx, "Target.activateTarget", map[string]any{"targetId": host.target}, nil); err != nil {
		t.Logf("step=observer-activate: err=%v", err)
	}

	_ = host.session.Call(ctx, "Page.enable", nil, nil)
	_ = b.client.Call(ctx, "", "Target.setDiscoverTargets", map[string]any{"discover": true}, nil)
	sub := b.client.Subscribe()
	defer sub.Close()
	var (
		mu     sync.Mutex
		events []hrChromeTimedEvt
	)
	restoreAt := time.Now()
	seenGuard := map[string]bool{}
	stopWatch := make(chan struct{})
	var watchWG sync.WaitGroup
	watchWG.Add(2)
	go func() {
		defer watchWG.Done()
		for {
			select {
			case <-stopWatch:
				return
			case ev, ok := <-sub.Events():
				if !ok {
					return
				}
				switch ev.Method {
				case "Page.frameNavigated", "Target.attachedToTarget", "Target.targetInfoChanged":
				default:
					continue
				}
				id := historyRestoreEventTargetID(ev)
				interesting := ev.Method == "Page.frameNavigated" || childSet[id] || id == host.target
				if !interesting {
					var tip struct {
						TargetInfo struct {
							Type string `json:"type"`
							URL  string `json:"url"`
						} `json:"targetInfo"`
					}
					_ = json.Unmarshal(ev.Params, &tip)
					if tip.TargetInfo.Type == "iframe" && strings.HasPrefix(tip.TargetInfo.URL, frameHost) {
						interesting = true
						if id != "" {
							childSet[id] = true
						}
					}
				}
				if !interesting {
					continue
				}
				ms := time.Since(restoreAt).Milliseconds()
				mu.Lock()
				events = append(events, hrChromeTimedEvt{src: "observer=unguarded", method: ev.Method, id: historyRestoreIDPrefix(id), ms: ms})
				mu.Unlock()
			}
		}
	}()
	go func() {
		defer watchWG.Done()
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopWatch:
				return
			case <-ticker.C:
				ms := time.Since(restoreAt).Milliseconds()
				for _, line := range historyRestoreNeutralGuardLines(guardLines(env.a)) {
					if !historyRestoreInterestingGuardLine(line) {
						continue
					}
					mu.Lock()
					if seenGuard[line] {
						mu.Unlock()
						continue
					}
					seenGuard[line] = true
					events = append(events, hrChromeTimedEvt{src: "guard", method: line, id: "", ms: ms})
					mu.Unlock()
				}
			}
		}
	}()

	step("navigateToHistoryEntry", host.session.Call(ctx, "Page.navigateToHistoryEntry", map[string]any{"entryId": sevenEntry}, nil))
	time.Sleep(800 * time.Millisecond)
	close(stopWatch)
	watchWG.Wait()

	neutral := historyRestoreNeutralGuardLines(guardLines(env.a))
	t.Logf("neutral guard line count after restore attempt: %d", len(neutral))
	for _, line := range neutral {
		t.Logf("guard: %s", line)
	}
	stats := historyRestoreParseHoldStats(neutral)
	for _, row := range stats.readsPerHold {
		t.Logf("hold release seqs: %s", row)
	}
	t.Logf("held children count from guard log: %d unresolvedHeld=%d secondReads=%d deadlineHolds=%d resolveWaitMs=%v deadlineByKind=%v", stats.held, stats.unresolvedHeld, stats.secondReads, stats.deadlineHolds, stats.resolveWaitMs, stats.deadlineByKind)
	live := requireRestoredFrameAccess(t, env, b, host.target, browser, seven, frameHost, true)
	mu.Lock()
	ordered := append([]hrChromeTimedEvt(nil), events...)
	mu.Unlock()
	historyRestoreLogOrdered(t, ordered)
	t.Logf("restored protected page; verified %d current ordinary iframe targets", live)
}

type hrChromeCapture struct {
	mu        sync.Mutex
	childSet  map[string]bool
	seenGuard map[string]bool
	events    []hrChromeTimedEvt
	phaseAt   time.Time
}

func newHrChromeCapture(phaseAt time.Time) *hrChromeCapture {
	return &hrChromeCapture{
		childSet:  map[string]bool{},
		seenGuard: map[string]bool{},
		phaseAt:   phaseAt,
	}
}

func (c *hrChromeCapture) noteChild(id string) {
	if id == "" {
		return
	}
	c.mu.Lock()
	c.childSet[id] = true
	c.mu.Unlock()
}

func (c *hrChromeCapture) noteObserver(method, id string) {
	c.mu.Lock()
	c.events = append(c.events, hrChromeTimedEvt{src: "observer=unguarded", method: method, id: historyRestoreIDPrefix(id), ms: time.Since(c.phaseAt).Milliseconds()})
	c.mu.Unlock()
}

func (c *hrChromeCapture) noteClient(method, id string, ms int64) {
	c.mu.Lock()
	c.events = append(c.events, hrChromeTimedEvt{src: "client=guarded", method: method, id: historyRestoreIDPrefix(id), ms: ms})
	c.mu.Unlock()
}

func (c *hrChromeCapture) noteGuardLines(raw string) {
	ms := time.Since(c.phaseAt).Milliseconds()
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, line := range historyRestoreNeutralGuardLines(raw) {
		if !historyRestoreInterestingGuardLine(line) || c.seenGuard[line] {
			continue
		}
		c.seenGuard[line] = true
		c.events = append(c.events, hrChromeTimedEvt{src: "guard", method: line, id: "", ms: ms})
	}
}

func (c *hrChromeCapture) snapshot() []hrChromeTimedEvt {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]hrChromeTimedEvt(nil), c.events...)
}

func TestCDPHistoryRestoreChromeCaptureRace(t *testing.T) {
	c := newHrChromeCapture(time.Now())
	var wg sync.WaitGroup
	for i := 0; i < 64; i++ {
		wg.Add(3)
		go func(i int) {
			defer wg.Done()
			c.noteChild(fmt.Sprintf("child-%d", i%8))
		}(i)
		go func(i int) {
			defer wg.Done()
			c.noteObserver("Target.attachedToTarget", fmt.Sprintf("child-%d", i%8))
		}(i)
		go func(i int) {
			defer wg.Done()
			c.noteGuardLines("cdp: holding a child of a history-locked page attachSeq=" + fmt.Sprintf("%d", i))
		}(i)
	}
	wg.Wait()
	if len(c.snapshot()) == 0 {
		t.Fatal("step=capture-race: expected captured events")
	}
}

type hrChromeLockedOrdinaryResult struct {
	sevenEntry int
	host       *page
	env        *linkEnv
	b          *chromeProc
	browser    string
	frameHost  string
	seven      string
	ordinary   string
	ctx        context.Context
}

func historyRestoreChromeLockedOrdinaryExplicit(t *testing.T) *hrChromeLockedOrdinaryResult {
	t.Helper()
	historyRestoreRequireChrome(t)
	fixture := historyRestoreChromeFixture(t)
	port := fixture.URL[strings.LastIndexByte(fixture.URL, ':')+1:]
	seven := "http://seven.protected.test:" + port
	ordinary := "http://page.ordinary.test:" + port
	frameHost := "http://frame.other.test:" + port
	b := launchBrowserOn(t, 0,
		"--site-per-process",
		"--enable-features=BackForwardCache",
		"--disable-features=BackForwardCacheMemoryControls",
		"--unsafely-treat-insecure-origin-as-secure="+seven,
		"--host-resolver-rules=MAP *.test 127.0.0.1",
	)
	step := historyRestoreChromeStep(t)
	host, err := b.tryOpenPage(t, seven+"/seven-host")
	step("open-protected-host", err)
	linkHost, err := b.tryOpenPage(t, seven+"/seven-host")
	step("open-seven-link-host", err)
	env := &linkEnv{t: t, b: b, origin: seven, p: linkHost}
	env.a = startAttach(t, "--cdp", b.endpoint, "--origin", seven, "--name", "history-restore-chrome-locked-ordinary-explicit")
	env.waitUp("")
	var hello struct {
		Browsers []helloBrowser `json:"browsers"`
	}
	env.p.eval("linkTest.ready()", &hello)
	if len(hello.Browsers) != 1 {
		t.Fatalf("step=linkTest.ready: browsers count=%d", len(hello.Browsers))
	}
	browser := hello.Browsers[0].ID
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	t.Cleanup(cancel)

	step("page-enable-host-unguarded", host.session.Call(ctx, "Page.enable", nil, nil))
	step("runtime-enable-host-unguarded", host.session.Call(ctx, "Runtime.enable", nil, nil))
	step("navigate-ordinary-unguarded", host.session.Call(ctx, "Page.navigate", map[string]any{"url": ordinary + "/ordinary"}, nil))
	loadDeadline := time.Now().Add(15 * time.Second)
	var hrefOut struct {
		Result struct {
			Value string `json:"value"`
		} `json:"result"`
	}
	for time.Now().Before(loadDeadline) {
		if err := host.session.Call(ctx, "Runtime.evaluate", map[string]any{"expression": "location.href", "returnByValue": true}, &hrefOut); err == nil && strings.HasPrefix(hrefOut.Result.Value, ordinary) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err := host.session.Call(ctx, "Runtime.evaluate", map[string]any{"expression": "location.href", "returnByValue": true}, &hrefOut); err != nil || !strings.HasPrefix(hrefOut.Result.Value, ordinary) {
		t.Fatalf("step=wait-ordinary-document: href=%q err=%v", hrefOut.Result.Value, err)
	}
	t.Logf("step=wait-ordinary-document ok hrefLen=%d", len(hrefOut.Result.Value))

	phaseAt := time.Now()
	cap := newHrChromeCapture(phaseAt)
	stopWatch := make(chan struct{})
	var watchWG sync.WaitGroup
	watchWG.Add(1)
	go func() {
		defer watchWG.Done()
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopWatch:
				return
			case <-ticker.C:
				cap.noteGuardLines(guardLines(env.a))
			}
		}
	}()

	baseOpts := map[string]any{
		"browser":        browser,
		"ordinaryPrefix": ordinary,
		"sevenPrefix":    seven,
		"frameURL":       frameHost + "/inner",
		"framePrefix":    frameHost,
		"lockSettleMs":   1000,
		"findWaitMs":     15000,
		"callTimeoutMs":  90000,
	}
	type hrExplicitProbe struct {
		Steps []struct {
			Name  string `json:"name"`
			At    int64  `json:"at"`
			OK    bool   `json:"ok"`
			Error string `json:"error"`
		} `json:"steps"`
		HostAttachError string   `json:"hostAttachError"`
		HostAttached    bool     `json:"hostAttached"`
		PageSession     string   `json:"pageSession"`
		BeforeIframes   []string `json:"beforeIframes"`
		LockEngaged     bool     `json:"lockEngaged"`
		ChildID         string   `json:"childId"`
		ExplicitAttach  struct {
			OK        bool   `json:"ok"`
			Error     string `json:"error"`
			SessionID string `json:"sessionId"`
			AskedAt   int64  `json:"askedAt"`
			RepliedAt int64  `json:"repliedAt"`
			ReplyMs   int64  `json:"replyMs"`
		} `json:"explicitAttach"`
		ChildEvaluate struct {
			OK    bool   `json:"ok"`
			Error string `json:"error"`
			Value string `json:"value"`
		} `json:"childEvaluate"`
		ElapsedMs int64 `json:"elapsedMs"`
	}
	logSteps := func(probe hrExplicitProbe) {
		for _, s := range probe.Steps {
			if s.OK {
				t.Logf("step=%s ok at+%dms", s.Name, s.At)
			} else {
				t.Logf("step=%s refused at+%dms err=%q", s.Name, s.At, s.Error)
			}
		}
	}
	failUnexpectedSteps := func(names ...string) func(hrExplicitProbe) {
		want := map[string]bool{}
		for _, n := range names {
			want[n] = true
		}
		return func(o hrExplicitProbe) {
			for _, s := range o.Steps {
				if s.OK || !want[s.Name] {
					continue
				}
				close(stopWatch)
				watchWG.Wait()
				t.Fatalf("step=%s: %s", s.Name, s.Error)
			}
		}
	}
	runOpen := func(hostTarget string) hrExplicitProbe {
		opts := map[string]any{}
		for k, v := range baseOpts {
			opts[k] = v
		}
		opts["hostTarget"] = hostTarget
		t.Logf("step=guarded-explicit-open hostTargetPrefix=%s", historyRestoreIDPrefix(hostTarget))
		var raw rawJSON
		env.p.evalWithin("linkTest.historyRestoreLockedOrdinaryExplicitOpen("+jsArgs(opts)+")", &raw, 60*time.Second)
		var probe hrExplicitProbe
		if err := json.Unmarshal(raw, &probe); err != nil {
			t.Fatalf("step=guarded-explicit-open-parse: %v raw=%s", err, raw)
		}
		logSteps(probe)
		return probe
	}
	runLockProbe := func() hrExplicitProbe {
		t.Logf("step=guarded-lock-engaged-probe")
		var raw rawJSON
		env.p.evalWithin("linkTest.historyRestoreLockedOrdinaryExplicitLockProbe("+jsArgs(baseOpts)+")", &raw, 30*time.Second)
		var probe hrExplicitProbe
		if err := json.Unmarshal(raw, &probe); err != nil {
			t.Fatalf("step=guarded-lock-engaged-parse: %v raw=%s", err, raw)
		}
		logSteps(probe)
		return probe
	}
	runAttach := func(before []string) hrExplicitProbe {
		opts := map[string]any{}
		for k, v := range baseOpts {
			opts[k] = v
		}
		opts["beforeIframes"] = before
		t.Logf("step=guarded-explicit-attach")
		var raw rawJSON
		env.p.evalWithin("linkTest.historyRestoreLockedOrdinaryExplicitAttach("+jsArgs(opts)+")", &raw, 90*time.Second)
		var probe hrExplicitProbe
		if err := json.Unmarshal(raw, &probe); err != nil {
			t.Fatalf("step=guarded-explicit-attach-parse: %v raw=%s", err, raw)
		}
		logSteps(probe)
		return probe
	}
	confirmOrdinaryUnguarded := func() {
		loadDeadline = time.Now().Add(15 * time.Second)
		for time.Now().Before(loadDeadline) {
			if err := host.session.Call(ctx, "Runtime.evaluate", map[string]any{"expression": "location.href", "returnByValue": true}, &hrefOut); err == nil && strings.HasPrefix(hrefOut.Result.Value, ordinary) {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if err := host.session.Call(ctx, "Runtime.evaluate", map[string]any{"expression": "location.href", "returnByValue": true}, &hrefOut); err != nil || !strings.HasPrefix(hrefOut.Result.Value, ordinary) {
			close(stopWatch)
			watchWG.Wait()
			t.Fatalf("step=unguarded-confirm-ordinary-href: href=%q err=%v", hrefOut.Result.Value, err)
		}
		t.Logf("step=unguarded-confirm-ordinary-href ok hrefLen=%d", len(hrefOut.Result.Value))
	}
	findSevenEntryUnguarded := func() int {
		var hist struct {
			CurrentIndex int `json:"currentIndex"`
			Entries      []struct {
				ID  int    `json:"id"`
				URL string `json:"url"`
			} `json:"entries"`
		}
		if err := host.session.Call(ctx, "Page.getNavigationHistory", nil, &hist); err != nil {
			close(stopWatch)
			watchWG.Wait()
			t.Fatalf("step=unguarded-getNavigationHistory: %v", err)
		}
		t.Logf("step=unguarded-getNavigationHistory ok entries=%d", len(hist.Entries))
		for _, e := range hist.Entries {
			if strings.HasPrefix(e.URL, seven) {
				return e.ID
			}
		}
		return 0
	}
	injectIframeUnguarded := func() {
		expr := fmt.Sprintf(`(() => { const f = document.createElement('iframe'); f.src = %q; document.body.appendChild(f); return true; })()`, frameHost+"/inner")
		var out struct {
			Result struct {
				Value bool `json:"value"`
			} `json:"result"`
		}
		if err := host.session.Call(ctx, "Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true}, &out); err != nil || !out.Result.Value {
			close(stopWatch)
			watchWG.Wait()
			t.Fatalf("step=unguarded-inject-iframe: err=%v value=%t", err, out.Result.Value)
		}
		t.Logf("step=unguarded-inject-iframe ok")
	}

	t.Logf("step=guarded-explicit-attach-run path=after-seven-lock hostTargetPrefix=%s", historyRestoreIDPrefix(host.target))
	open := runOpen(host.target)
	usedPreSeven := false
	failOpenUnexpected := failUnexpectedSteps("guarded-setDiscoverTargets", "guarded-page-enable", "guarded-runtime-enable", "guarded-getTargets-before")
	if open.HostAttachError != "" {
		t.Logf("step=guarded-attach-host: refused after history-lock err=%q; falling back to pre-seven attach", open.HostAttachError)
		usedPreSeven = true
		preHost, err := b.tryOpenPage(t, ordinary+"/ordinary")
		step("open-ordinary-pre-seven", err)
		host = preHost
		open = runOpen(host.target)
		if open.HostAttachError != "" {
			close(stopWatch)
			watchWG.Wait()
			t.Fatalf("step=guarded-attach-host: refused even on ordinary before seven err=%q", open.HostAttachError)
		}
		failOpenUnexpected(open)
		step("navigate-seven-after-pre-attach", host.session.Call(ctx, "Page.navigate", map[string]any{"url": seven + "/seven-host"}, nil))
		time.Sleep(500 * time.Millisecond)
		step("navigate-ordinary-after-seven", host.session.Call(ctx, "Page.navigate", map[string]any{"url": ordinary + "/ordinary"}, nil))
	} else {
		failOpenUnexpected(open)
	}
	if !open.HostAttached && open.HostAttachError == "" {
		close(stopWatch)
		watchWG.Wait()
		t.Fatalf("step=guarded-explicit-open: open did not attach host and reported no attach refusal")
	}

	confirmOrdinaryUnguarded()
	sevenEntry := findSevenEntryUnguarded()
	if sevenEntry == 0 {
		close(stopWatch)
		watchWG.Wait()
		t.Fatalf("step=find-protected-history-entry: seven entry missing")
	}
	t.Logf("step=find-protected-history-entry id=%d", sevenEntry)

	lock := runLockProbe()
	lockOK := false
	var lockErr string
	for _, s := range lock.Steps {
		if s.Name == "guarded-lock-engaged" {
			lockOK = s.OK
			lockErr = s.Error
			break
		}
	}
	if !lockOK {
		close(stopWatch)
		watchWG.Wait()
		t.Fatalf("step=guarded-lock-engaged: want history-refused Runtime.evaluate on locked ordinary host; got ok=%t err=%q", lockOK, lockErr)
	}
	t.Logf("step=guarded-lock-engaged ok refused err=%q", lockErr)

	before := append([]string(nil), open.BeforeIframes...)
	injectIframeUnguarded()
	probe := runAttach(before)
	close(stopWatch)
	watchWG.Wait()
	cap.noteGuardLines(guardLines(env.a))
	t.Logf("step=path usedPreSeven=%t", usedPreSeven)

	for _, s := range probe.Steps {
		if s.OK {
			continue
		}
		switch s.Name {
		case "guarded-discover-iframe", "guarded-explicit-attach-iframe", "guarded-explicit-attach", "guarded-child-evaluate":
			t.Fatalf("step=%s: %s", s.Name, s.Error)
		}
	}
	if probe.ChildID == "" {
		t.Fatalf("step=guarded-discover-iframe: no child id")
	}
	if !probe.ExplicitAttach.OK || probe.ExplicitAttach.SessionID == "" {
		t.Fatalf("step=guarded-explicit-attach-iframe: refused err=%q — STOP: explicit attach impossible on locked ordinary in this harness", probe.ExplicitAttach.Error)
	}
	t.Logf("step=guarded-explicit-attach-iframe ok replyMs=%d askedAt=%d repliedAt=%d sessionPrefix=%s", probe.ExplicitAttach.ReplyMs, probe.ExplicitAttach.AskedAt, probe.ExplicitAttach.RepliedAt, historyRestoreIDPrefix(probe.ExplicitAttach.SessionID))
	if !probe.ChildEvaluate.OK {
		t.Fatalf("step=guarded-child-evaluate: %s", probe.ChildEvaluate.Error)
	}
	t.Logf("step=guarded-child-evaluate ok valueLen=%d", len(probe.ChildEvaluate.Value))
	requireNoIframeHistoryHold(t, env.a, probe.ChildID, probe.ExplicitAttach.SessionID)
	cap.noteChild(probe.ChildID)
	cap.noteClient("Target.attachToTarget", probe.ChildID, probe.ExplicitAttach.RepliedAt)

	historyRestoreLogOrdered(t, cap.snapshot())

	return &hrChromeLockedOrdinaryResult{
		sevenEntry: sevenEntry,
		host:       host,
		env:        env,
		b:          b,
		browser:    browser,
		frameHost:  frameHost,
		seven:      seven,
		ordinary:   ordinary,
		ctx:        ctx,
	}
}

func TestCDPHistoryRestoreChromeOrdinaryIframeExplicitAttach(t *testing.T) {
	r := historyRestoreChromeLockedOrdinaryExplicit(t)
	historyRestoreChromeLockedOrdinaryRestoreCheck(t, r)
}

func historyRestoreChromeLockedOrdinaryRestoreCheck(t *testing.T, r *hrChromeLockedOrdinaryResult) {
	t.Helper()
	if err := r.host.session.Call(r.ctx, "Page.navigateToHistoryEntry", map[string]any{"entryId": r.sevenEntry}, nil); err != nil {
		t.Fatal(err)
	}
	requireRestoredFrameAccess(t, r.env, r.b, r.host.target, r.browser, r.seven, r.frameHost, false)
}

func requireRestoredFrameAccess(t *testing.T, env *linkEnv, b *chromeProc, parent, browser, protected, ordinaryFrame string, requireFrame bool) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var ids []string
	for {
		var list struct {
			TargetInfos []struct{ TargetID, Type, URL string }
		}
		if err := b.client.Call(ctx, "", "Target.getTargets", nil, &list); err != nil {
			t.Fatal(err)
		}
		restored := false
		ids = nil
		for _, info := range list.TargetInfos {
			if info.TargetID == parent && strings.HasPrefix(info.URL, protected+"/") {
				restored = true
			}
			if info.Type == "iframe" && strings.HasPrefix(info.URL, ordinaryFrame+"/") {
				ids = append(ids, info.TargetID)
			}
		}
		if restored && (!requireFrame || len(ids) > 0) {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("browser did not report the restored parent and expected frames")
		case <-time.After(100 * time.Millisecond):
		}
	}
	rows := guardedTargetAccess(t, env, browser, append(ids, parent))
	if r := rows[parent]; r.Attach.OK || r.Attach.Error != refusedText {
		t.Fatalf("restored protected parent not refused: %+v", r)
	}
	for _, id := range ids {
		rows.requireOrdinary(t, id)
	}
	return len(ids)
}

func hrBuildHoldRemovedBinary(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatalf("step=mutant-root: %v", err)
	}
	dir := t.TempDir()
	name := "slicc"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	out := filepath.Join(dir, name)
	replacePath := filepath.Join(dir, "replace.json")
	replacements := map[string]string{
		filepath.Join(root, "internal/caps/cdp/history_restore_switches.go"): filepath.Join(root, "test/integration/testdata/historyrestore/mutation_hold_removed.go"),
	}
	data, err := json.Marshal(map[string]any{"Replace": replacements})
	if err != nil {
		t.Fatalf("step=mutant-replace-marshal: %v", err)
	}
	if err := os.WriteFile(replacePath, data, 0600); err != nil {
		t.Fatalf("step=mutant-replace-write: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	buildReplace := "-" + "overlay"
	cmd := exec.CommandContext(ctx, "go", "build", buildReplace, replacePath, "-ldflags", "-X main.version=1.2.3-test-hold-removed", "-o", out, "./cmd/slicc")
	cmd.Dir = root
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("step=mutant-build: %v\n%s", err, output)
	}
	t.Logf("step=mutant-build ok path=%s mutant=mutation_hold_removed.go", out)
	return out
}

func historyChildStats(a *attachProc, id, sid string) hrChromeHoldStats {
	var matching []string
	for _, line := range historyRestoreNeutralGuardLines(a.stderr.String()) {
		fields := strings.Fields(line)
		if slices.Contains(fields, "session="+sid) && (!strings.Contains(line, " target=") || slices.Contains(fields, "target="+id)) {
			matching = append(matching, line)
		}
	}
	return historyRestoreParseHoldStats(matching)
}

func requireNoIframeHistoryHold(t *testing.T, a *attachProc, id, sid string) {
	t.Helper()
	if id == "" || sid == "" {
		t.Fatal("missing iframe or session ID")
	}
	s := historyChildStats(a, id, sid)
	if s.held != 0 || s.deliveredRead != 0 || s.deadlineHolds != 0 {
		t.Fatalf("ordinary iframe %s/%s entered history hold: %+v", id, sid, s)
	}
}

func TestCDPHistoryRestoreChromeEligibleChildHold(t *testing.T) {
	historyChromeEligibleChild(t, true)
}

func TestCDPHistoryRestoreChromeEligibleChildHoldRemoved(t *testing.T) {
	historyRestoreRequireChrome(t)
	t.Setenv("SLICC_TEST_ATTACH_BINARY", hrBuildHoldRemovedBinary(t))
	historyChromeEligibleChild(t, false)
}

func historyChromeEligibleChild(t *testing.T, hold bool) {
	t.Helper()
	env, _ := setupFakeProtectPage(t, func(seven, ordinary string) fakeScript {
		parent := map[string]any{"targetId": "HR-P", "type": "page", "url": ordinary + "/page"}
		child := func(id string) map[string]any {
			return map[string]any{"targetId": id, "type": "other", "url": ordinary + "/child", "parentFrameId": "HR-P"}
		}
		infos := map[string]map[string]any{"HR-P": parent, "HR-A": child("HR-A"), "HR-E": child("HR-E")}
		n := 0
		return func(method string, raw json.RawMessage) (string, []string) {
			var p struct{ TargetID, Name string }
			_ = json.Unmarshal(raw, &p)
			switch method {
			case "Target.getTargets":
				out, _ := json.Marshal(map[string]any{"targetInfos": []any{parent, infos["HR-A"], infos["HR-E"]}})
				return string(out), nil
			case "Target.getTargetInfo":
				out, _ := json.Marshal(map[string]any{"targetInfo": infos[p.TargetID]})
				return string(out), nil
			case "Target.attachToTarget":
				n++
				return fmt.Sprintf(`{"sessionId":"HR-%d"}`, n), nil
			case "Page.getNavigationHistory":
				return fmt.Sprintf(`{"currentIndex":1,"entries":[{"id":1,"url":%q},{"id":2,"url":%q}]}`, seven+"/past", ordinary+"/page"), nil
			case "Page.getFrameTree":
				return fmt.Sprintf(`{"frameTree":{"frame":{"id":"$TARGET","loaderId":"HR-L","url":%q,"securityOrigin":%q}}}`, ordinary+"/page", ordinary), nil
			case "Browser.getHistogram":
				if p.Name == "hr-auto" {
					return "{}", []string{localNestEvent("", "Target.attachedToTarget", map[string]any{"sessionId": "HR-AUTO", "targetInfo": infos["HR-A"], "waitingForDebugger": false})}
				}
			}
			return "{}", nil
		}
	})
	var probe struct {
		Parent   cdpOutcome
		Auto     string
		Explicit targetAccessAnswer
	}
	env.evalJSONWithin(t, "linkTest.protect.historyEligibleChild('chrome-2')", &probe, 30*time.Second)
	if probe.Parent.OK || !strings.Contains(probe.Parent.Error.Message, "history may restore a protected document") || probe.Auto != "HR-AUTO" || !probe.Explicit.OK || probe.Explicit.Result.SessionID == "" {
		t.Fatalf("expected history-refused parent and two delivered eligible sessions: %+v", probe)
	}
	for id, sid := range map[string]string{"HR-A": probe.Auto, "HR-E": probe.Explicit.Result.SessionID} {
		s := historyChildStats(env.a, id, sid)
		if hold {
			if s.held == 0 || s.deliveredAttach == 0 || s.deliveredRead < s.deliveredAttach || s.deadlineHolds != 0 {
				t.Fatalf("eligible %s/%s not delivered on its own confirmation: %+v", id, sid, s)
			}
		} else if s.held != 0 || s.deliveredRead != 0 {
			t.Fatalf("removed hold still observed for %s/%s: %+v", id, sid, s)
		}
	}
}

type rawJSON = json.RawMessage
