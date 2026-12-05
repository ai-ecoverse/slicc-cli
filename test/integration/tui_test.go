package integration

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/ai-ecoverse/slicc-cli/internal/browser"
	"github.com/ai-ecoverse/slicc-cli/internal/flow"
	"github.com/ai-ecoverse/slicc-cli/internal/tui"
)

func tuiEntries() []browser.Entry {
	eps := []browser.Endpoint{
		{CDP: "http://127.0.0.1:9333", Name: "Brave", Version: "1.84.0", Source: browser.SourceProbe, SevenTabs: []browser.Tab{}},
		{CDP: "http://127.0.0.1:9222", Name: "Google Chrome", Version: "141.0.7390.1", Source: browser.SourceProbe, SevenOpen: true, SevenTabs: []browser.Tab{{ID: "t", URL: "https://lars.sliccy.ai/"}}},
	}
	ins := []browser.Installed{
		{ID: "electron:slack", Name: "Slack", Engine: browser.EngineElectron, Path: "/Applications/Slack.app", Executable: "slack", DebugSupport: browser.DebugUnknown},
		{ID: "chrome-canary", Name: "Google Chrome Canary", Engine: browser.EngineChromium, Version: "143.0.1.0", Path: "/c", Executable: "c", DebugSupport: browser.DebugSupported},
		{ID: "chrome", Name: "Google Chrome", Engine: browser.EngineChromium, Version: "141.0.7390.1", Path: "/g", Executable: "g", DebugSupport: browser.DebugSupported},
		{ID: "electron:claude", Name: "Claude", Engine: browser.EngineElectron, Path: "/Applications/Claude.app", Executable: "claude", DebugSupport: browser.DebugDisabled},
	}
	return browser.Rank(eps, ins)
}

type tuiHarness struct {
	t       *testing.T
	m       tea.Model
	started []tui.Choice
	stopped int
	now     time.Time
}

func newTUI(t *testing.T, profile string) *tuiHarness {
	return newLastTUI(t, profile, browser.Last{})
}

func newLastTUI(t *testing.T, profile string, last browser.Last) *tuiHarness {
	h := &tuiHarness{t: t, now: time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)}
	h.m = tui.New(tui.Config{
		Entries: tuiEntries(),
		Profile: profile,
		Last:    last,
		Profiles: func(e browser.Entry) []string {
			if e.ID == "chrome" {
				return []string{"chrome", "work"}
			}
			return nil
		},
		Start: func(c tui.Choice) { h.started = append(h.started, c) },
		Stop:  func() { h.stopped++ },
		Now:   func() time.Time { return h.now },
	})
	return h
}

func (h *tuiHarness) model() tui.Model { return h.m.(tui.Model) }

func (h *tuiHarness) send(msg tea.Msg) tea.Cmd {
	var cmd tea.Cmd
	h.m, cmd = h.m.Update(msg)
	return cmd
}

func (h *tuiHarness) keys(keys ...string) tea.Cmd {
	var cmd tea.Cmd
	for _, k := range keys {
		var msg tea.KeyPressMsg
		switch k {
		case "up":
			msg = tea.KeyPressMsg{Code: tea.KeyUp}
		case "down":
			msg = tea.KeyPressMsg{Code: tea.KeyDown}
		case "enter":
			msg = tea.KeyPressMsg{Code: tea.KeyEnter}
		case "esc":
			msg = tea.KeyPressMsg{Code: tea.KeyEscape}
		case "space":
			msg = tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}
		case "ctrl+c":
			msg = tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
		default:
			for _, r := range k {
				cmd = h.send(tea.KeyPressMsg{Code: r, Text: string(r)})
			}
			continue
		}
		cmd = h.send(msg)
	}
	return cmd
}

func (h *tuiHarness) view() string { return h.m.View().Content }

func (h *tuiHarness) capLabels() []string {
	var out []string
	for _, l := range strings.Split(h.view(), "\n") {
		f := strings.Fields(strings.TrimPrefix(strings.TrimSpace(l), "\u203a"))
		if len(f) > 1 && (f[0] == "\u25cb" || f[0] == "\u25cf") && slices.Contains([]string{"shell", "kernel", "folders", "jerk"}, f[1]) {
			out = append(out, f[1])
		}
	}
	return out
}

func (h *tuiHarness) capRow(label string) {
	h.t.Helper()
	h.keys("g")
	for range 16 {
		for _, l := range strings.Split(h.view(), "\n") {
			if f := strings.Fields(l); len(f) > 2 && f[0] == "\u203a" && f[2] == label {
				return
			}
		}
		h.keys("down")
	}
	h.t.Fatalf("no capability row %q:\n%s", label, h.view())
}

func (h *tuiHarness) rows() []string {
	var rows []string
	for _, l := range strings.Split(h.view(), "\n")[1:] {
		if strings.Contains(l, "○") || strings.Contains(l, "●") {
			rows = append(rows, l)
		}
	}
	return rows
}

func isQuit(cmd tea.Cmd) bool {
	if cmd == nil {
		return false
	}
	_, ok := cmd().(tea.QuitMsg)
	return ok
}

func TestTUIShowsTheRankingBestFirst(t *testing.T) {
	h := newTUI(t, "")
	rows := h.rows()
	checks := [][]string{
		{"›", "Google Chrome ", "141", "best match", "seven is open", ":9222"},
		{"Brave", ":9333"},
		{"Google Chrome ", `profile "chrome"`},
		{"Google Chrome Canary", `new profile "chrome-canary"`},
	}
	if len(rows) != len(checks) {
		t.Fatalf("rows:\n%s", h.view())
	}
	for i, subs := range checks {
		for _, s := range subs {
			if !strings.Contains(rows[i], s) {
				t.Errorf("row %d %q lacks %q", i, rows[i], s)
			}
		}
	}
	if strings.Contains(rows[1], "best match") || strings.Contains(rows[2], "new profile") {
		t.Errorf("rows:\n%s", h.view())
	}
	v := h.view()
	for _, s := range []string{"choose where seven runs", "2 running · 2 to launch", "Running  attach over CDP", "Launch  in a SLICC profile", "for testing SLICC seven", "▸ 2 Electron apps  extras only · 1 blocks debugging",
		"↵ Links the seven tab in Google Chrome at :9222", "space select", "p profile", "e apps"} {
		if !strings.Contains(v, s) {
			t.Errorf("view lacks %q:\n%s", s, v)
		}
	}
	if strings.Contains(v, "RUNNING") || strings.Contains(v, "LAUNCH") || strings.Index(v, "Running") > strings.Index(v, "Launch") || strings.Index(v, "Launch") > strings.Index(v, "Electron apps") {
		t.Errorf("section order:\n%s", v)
	}
	if strings.Contains(v, "\x1b[") {
		t.Errorf("ANSI codes with color off: %q", v)
	}
	h.keys("e")
	rows = h.rows()
	if len(rows) != 6 || !strings.Contains(rows[4], "Claude") || !strings.Contains(rows[4], "blocks debugging") || !strings.Contains(rows[5], "Slack") || strings.Contains(rows[5], "extra") || !strings.Contains(h.view(), "▾ 2 Electron apps") {
		t.Fatalf("after e:\n%s", h.view())
	}
	h.keys("e")
	if len(h.rows()) != 4 {
		t.Fatalf("e again:\n%s", h.view())
	}
}

func TestTUIEnterGoesWithTheHighlightedRow(t *testing.T) {
	h := newTUI(t, "")
	h.keys("down", "up", "down")
	if cmd := h.keys("enter"); isQuit(cmd) {
		t.Fatal("enter quit")
	}
	if len(h.started) != 1 || len(h.started[0].Entries) != 1 || h.started[0].Entries[0].ID != "cdp:127.0.0.1:9333" {
		t.Fatalf("started %+v", h.started)
	}
	if h.model().Mode() != tui.ModeDashboard {
		t.Fatalf("mode %s", h.model().Mode())
	}
}

func TestTUIEnterOnAFoldOpensIt(t *testing.T) {
	h := newTUI(t, "")
	h.keys("down", "down", "down", "down")
	if !strings.Contains(h.view(), "↵ Shows 2 Electron apps") {
		t.Fatalf("detail on the fold:\n%s", h.view())
	}
	h.keys("enter")
	if len(h.started) != 0 || len(h.rows()) != 6 {
		t.Fatalf("enter on the fold: %+v\n%s", h.started, h.view())
	}
	h.keys("down", "down", "e")
	if len(h.rows()) != 4 || !strings.Contains(h.view(), "↵ Shows 2 Electron apps") {
		t.Fatalf("closing the fold from inside:\n%s", h.view())
	}
}

func TestTUIMultiSelectHostsSevenInTheFirstSelected(t *testing.T) {
	h := newTUI(t, "")
	h.keys("down", "space", "down", "space", "down", "down", "space", "down", "down", "space")
	if got := h.model().Selected(); strings.Join(got, ",") != "cdp:127.0.0.1:9333,chrome,electron:slack" {
		t.Fatalf("selected %v:\n%s", got, h.view())
	}
	rows := h.rows()
	if !strings.Contains(rows[1], "●1") || !strings.Contains(rows[2], "●2") || !strings.Contains(rows[5], "●3") {
		t.Fatalf("rows:\n%s", h.view())
	}
	if !strings.Contains(h.view(), "↵ Opens seven in Brave at :9333 (new tab), with Google Chrome and Slack as extra browsers") {
		t.Errorf("detail:\n%s", h.view())
	}
	if strings.Contains(rows[0], "best match") {
		t.Errorf("best match still shown with a selection: %q", rows[0])
	}
	h.keys("up", "space")
	if h.model().Message() != "" || !strings.Contains(h.view(), "Claude blocks remote debugging, so it can't be picked") || len(h.model().Selected()) != 3 {
		t.Fatalf("selecting Claude: message %q, selected %v\n%s", h.model().Message(), h.model().Selected(), h.view())
	}
	h.keys("up", "up", "up", "space")
	if got := h.model().Selected(); strings.Join(got, ",") != "cdp:127.0.0.1:9333,electron:slack" {
		t.Fatalf("after unselecting chrome: %v", got)
	}
	h.keys("enter")
	if len(h.started) != 1 {
		t.Fatalf("started %+v", h.started)
	}
	ids := []string{}
	for _, e := range h.started[0].Entries {
		ids = append(ids, e.ID)
	}
	if strings.Join(ids, ",") != "cdp:127.0.0.1:9333,electron:slack" {
		t.Fatalf("choice %v", ids)
	}
}

func TestTUIElectronCannotHostSeven(t *testing.T) {
	h := newTUI(t, "")
	h.keys("e", "down", "down", "down", "down", "down", "down", "space", "up", "up", "up", "up", "up", "space", "enter")
	if len(h.started) != 0 || h.model().Mode() != tui.ModePick || !strings.Contains(h.view(), "Electron app and can't host seven") {
		t.Fatalf("started %v, mode %s:\n%s", h.started, h.model().Mode(), h.view())
	}
}

func TestTUIProfileChoice(t *testing.T) {
	h := newTUI(t, "")
	h.keys("p")
	if h.model().Mode() != tui.ModePick || !strings.Contains(h.model().Message(), "profiles are for browsers slicc launches") {
		t.Fatalf("p on an endpoint: mode %s, message %q", h.model().Mode(), h.model().Message())
	}
	h.keys("down", "down", "p")
	if h.model().Mode() != tui.ModeProfile {
		t.Fatalf("mode %s", h.model().Mode())
	}
	v := h.view()
	for _, s := range []string{"profile for Google Chrome", "chrome (default)", "work", "new profile…"} {
		if !strings.Contains(v, s) {
			t.Fatalf("profile view lacks %q:\n%s", s, v)
		}
	}
	h.keys("down", "enter")
	if h.model().ProfileFor("chrome") != "work" || h.model().Mode() != tui.ModePick {
		t.Fatalf("profile %q, mode %s", h.model().ProfileFor("chrome"), h.model().Mode())
	}
	if !strings.Contains(h.rows()[2], `profile "work"`) || !strings.Contains(h.view(), `↵ Opens seven in Google Chrome 141 (SLICC profile "work")`) {
		t.Fatalf("after choosing work:\n%s", h.view())
	}
	h.keys("down", "p", "down", "enter")
	if h.model().Mode() != tui.ModeNewProfile {
		t.Fatalf("mode %s:\n%s", h.model().Mode(), h.view())
	}
	h.keys("bad/name", "enter")
	if h.model().Mode() != tui.ModeNewProfile || !strings.Contains(h.view(), "not a profile name") {
		t.Fatalf("bad name accepted:\n%s", h.view())
	}
	h.keys("esc", "esc")
	if h.model().Mode() != tui.ModePick || h.model().ProfileFor("chrome-canary") != "" {
		t.Fatalf("esc: mode %s, profile %q", h.model().Mode(), h.model().ProfileFor("chrome-canary"))
	}
	h.keys("p", "down", "enter", "canary-test", "enter")
	if h.model().ProfileFor("chrome-canary") != "canary-test" {
		t.Fatalf("new profile %q:\n%s", h.model().ProfileFor("chrome-canary"), h.view())
	}
	if !strings.Contains(h.rows()[3], `new profile "canary-test"`) ||
		!strings.Contains(h.view(), `↵ Opens seven in Google Chrome Canary 143 (create new Google Chrome Canary profile "canary-test" for testing SLICC seven)`) {
		t.Fatalf("after creating canary-test:\n%s", h.view())
	}
	h.keys("up", "space", "down", "space", "enter")
	if len(h.started) != 1 {
		t.Fatalf("started %v", h.started)
	}
	c := h.started[0]
	if c.Profiles["chrome"] != "work" || c.Profiles["chrome-canary"] != "canary-test" || len(c.Entries) != 2 {
		t.Fatalf("choice %+v", c)
	}
}

func TestTUIProfileFlagIsTheDefault(t *testing.T) {
	h := newTUI(t, "work")
	rows := h.rows()
	if !strings.Contains(rows[2], `profile "work"`) || strings.Contains(rows[2], "new profile") || !strings.Contains(rows[3], `new profile "work"`) {
		t.Fatalf("rows:\n%s", h.view())
	}
}

func TestTUIDashboardSaysAnExtraWithoutABrowserSessionWasLeftOut(t *testing.T) {
	h := newTUI(t, "")
	h.keys("down", "down", "enter")
	ev := func(e flow.Event) { h.send(tui.EventMsg(e)) }
	ev(flow.Event{Event: flow.Attached, Browser: "chrome", Name: "Google Chrome", Role: flow.RoleSeven, CDP: "http://127.0.0.1:50000"})
	ev(flow.Event{Event: flow.Attached, Browser: "cdp:127.0.0.1:9333", Name: "Narrow", Role: flow.RoleExtra, CDP: "http://127.0.0.1:9333"})
	ev(flow.Event{Event: flow.BrowserGone, Browser: "cdp:127.0.0.1:9333", Name: "Narrow", Role: flow.RoleExtra, Reason: flow.NoBrowserSession})
	if v := h.view(); !strings.Contains(v, "Narrow isn't listed for cdp: it has no browser session") || strings.Contains(v, "Narrow quit") {
		t.Fatalf("after browser-gone:\n%s", v)
	}
	if v := h.view(); !strings.Contains(v, "extra cdp  unlisted") || strings.Contains(v, "gone") {
		t.Fatalf("the unlisted extra reads as gone:\n%s", v)
	}
	ev(flow.Event{Event: flow.BrowserBack, Browser: "cdp:127.0.0.1:9333", Name: "Narrow", Role: flow.RoleExtra})
	if v := h.view(); strings.Contains(v, "unlisted") {
		t.Fatalf("after browser-back:\n%s", v)
	}
}

func TestTUIDashboardGoneExtraTurnsUnlistedOnRelink(t *testing.T) {
	h := newTUI(t, "")
	h.keys("down", "down", "enter")
	ev := func(e flow.Event) { h.send(tui.EventMsg(e)) }
	ev(flow.Event{Event: flow.Attached, Browser: "chrome", Name: "Google Chrome", Role: flow.RoleSeven, CDP: "http://127.0.0.1:50000"})
	ev(flow.Event{Event: flow.Attached, Browser: "cdp:127.0.0.1:9333", Name: "Brave", Role: flow.RoleExtra, CDP: "http://127.0.0.1:9333"})
	ev(flow.Event{Event: flow.Serving, Caps: []string{"net", "http", "cdp"}})
	ev(flow.Event{Event: flow.Linked, Peer: "seven", Caps: []string{"net", "http", "cdp"}})
	ev(flow.Event{Event: flow.BrowserGone, Browser: "cdp:127.0.0.1:9333", Name: "Brave", Role: flow.RoleExtra})
	if v := h.view(); !strings.Contains(v, "extra cdp  gone") {
		t.Fatalf("after browser-gone:\n%s", v)
	}
	ev(flow.Event{Event: flow.LinkLost, Reason: flow.RelinkReason})
	ev(flow.Event{Event: flow.Serving, Caps: []string{"net", "http"}})
	ev(flow.Event{Event: flow.BrowserGone, Browser: "cdp:127.0.0.1:9333", Name: "Brave", Role: flow.RoleExtra, Reason: flow.NoBrowserSession})
	if v := h.view(); !strings.Contains(v, "extra cdp  unlisted") || strings.Contains(v, "extra cdp  gone") {
		t.Fatalf("the unlisted extra still reads as gone:\n%s", v)
	}
}

func TestTUIDashboardGoneExtraClearsWhenARelinkListsIt(t *testing.T) {
	h := newTUI(t, "")
	h.keys("down", "down", "enter")
	ev := func(e flow.Event) { h.send(tui.EventMsg(e)) }
	ev(flow.Event{Event: flow.Attached, Browser: "chrome", Name: "Google Chrome", Role: flow.RoleSeven, CDP: "http://127.0.0.1:50000"})
	ev(flow.Event{Event: flow.Attached, Browser: "cdp:127.0.0.1:9333", Name: "Brave", Role: flow.RoleExtra, CDP: "http://127.0.0.1:9333"})
	ev(flow.Event{Event: flow.Serving, Caps: []string{"net", "http", "cdp"}})
	ev(flow.Event{Event: flow.Linked, Peer: "seven", Caps: []string{"net", "http", "cdp"}})
	ev(flow.Event{Event: flow.BrowserGone, Browser: "cdp:127.0.0.1:9333", Name: "Brave", Role: flow.RoleExtra})
	if v := h.view(); !strings.Contains(v, "extra cdp  gone") {
		t.Fatalf("after browser-gone:\n%s", v)
	}
	ev(flow.Event{Event: flow.LinkLost, Reason: flow.RelinkReason})
	ev(flow.Event{Event: flow.Serving, Caps: []string{"net", "http", "cdp"}})
	ev(flow.Event{Event: flow.Linked, Peer: "seven", Caps: []string{"net", "http", "cdp"}})
	if v := h.view(); strings.Contains(v, "extra cdp  gone") || strings.Contains(v, "unlisted") {
		t.Fatalf("the relisted extra still reads as gone:\n%s", v)
	}
}

func TestTUIDashboard(t *testing.T) {
	h := newTUI(t, "")
	h.send(tui.NoticeMsg("slicc 9.9.9 is available (you have 1.0.0); run `slicc update`"))
	h.keys("down", "down", "enter")
	if h.model().Mode() != tui.ModeDashboard {
		t.Fatalf("mode %s", h.model().Mode())
	}
	ev := func(e flow.Event) { h.send(tui.EventMsg(e)) }
	ev(flow.Event{Event: flow.Launched, Browser: "chrome", Name: "Google Chrome", Version: "141.0.7390.1", Role: flow.RoleSeven, CDP: "http://127.0.0.1:50000"})
	ev(flow.Event{Event: flow.Attached, Browser: "chrome", Name: "Google Chrome", Version: "141.0.7390.1", Role: flow.RoleSeven, Launched: true, CDP: "http://127.0.0.1:50000"})
	ev(flow.Event{Event: flow.Attached, Browser: "cdp:127.0.0.1:9333", Name: "Brave", Role: flow.RoleExtra, CDP: "http://127.0.0.1:9333"})
	ev(flow.Event{Event: flow.Serving, Caps: []string{"net", "http", "cdp", "ssh"}, Policy: "every public address, this machine, and the local network", Compute: "ssh via bash -c"})
	if !strings.Contains(h.view(), "waiting for seven") {
		t.Fatalf("before an offer:\n%s", h.view())
	}
	ev(flow.Event{Event: flow.Connecting})
	ev(flow.Event{Event: flow.Linked, Peer: "seven", Tab: "https://seven.sliccy.ai/", Caps: []string{"net", "http", "cdp"}, Policy: "every public address, this machine, and the local network"})
	h.now = h.now.Add(3*time.Minute + 12*time.Second)
	for range 3 {
		ev(flow.Event{Event: flow.StreamOpen, Stream: "tcp"})
	}
	ev(flow.Event{Event: flow.StreamDone, Stream: "tcp"})
	ev(flow.Event{Event: flow.StreamOpen, Stream: "cdp"})
	ev(flow.Event{Event: flow.Kernel, Kernel: "http://<port>.kernel.localhost/"})
	v := h.view()
	for _, s := range []string{
		"Google Chrome   141.0", "launched · CDP :50000  hosts seven",
		"Brave", "attached · CDP :9333  extra cdp",
		"https://seven.sliccy.ai/", `linked with "seven" · up 3m12s`,
		"network   net · http · cdp", "policy    every public address",
		"tcp 2 open, 3 total", "cdp 1 open, 1 total", "● kernel  http://<port>.kernel.localhost/",
		"slicc 9.9.9 is available", "● shell   ssh via bash -c", "c capabilities",
	} {
		if !strings.Contains(v, s) {
			t.Fatalf("dashboard lacks %q:\n%s", s, v)
		}
	}
	if got := h.capLabels(); !slices.Equal(got, []string{"shell", "kernel", "folders", "jerk"}) || !strings.Contains(v, "\u25cb jerk    disabled") {
		t.Fatalf("jerk should be the last capability and read disabled, got %v:\n%s", got, v)
	}
	ev(flow.Event{Event: flow.BrowserGone, Browser: "cdp:127.0.0.1:9333", Name: "Brave", Role: flow.RoleExtra})
	if !strings.Contains(h.view(), "extra cdp  gone") {
		t.Fatalf("after browser-gone:\n%s", h.view())
	}
	ev(flow.Event{Event: flow.BrowserBack, Browser: "cdp:127.0.0.1:9333", Name: "Brave", Role: flow.RoleExtra})
	if strings.Contains(h.view(), "extra cdp  gone") || !strings.Contains(h.view(), "Brave is back") {
		t.Fatalf("after browser-back:\n%s", h.view())
	}
	ev(flow.Event{Event: flow.LinkLost, Reason: "page navigated"})
	if !strings.Contains(h.view(), "reconnecting") {
		t.Fatalf("after link-lost:\n%s", h.view())
	}
	if isQuit(h.keys("q")) || h.stopped != 1 || h.model().Mode() != tui.ModeClosing || !strings.Contains(h.view(), "closing…") {
		t.Fatalf("q: stopped %d, mode %s", h.stopped, h.model().Mode())
	}
	h.keys("ctrl+c")
	if h.stopped != 1 {
		t.Fatalf("stop called %d times", h.stopped)
	}
	ev(flow.Event{Event: flow.Closed, Browsers: []string{"chrome"}})
	if cmd := h.send(tui.DoneMsg{}); !isQuit(cmd) {
		t.Fatal("DoneMsg did not quit")
	}
}

func TestTUIQuitBeforeGoing(t *testing.T) {
	h := newTUI(t, "")
	if !isQuit(h.keys("q")) || len(h.started) != 0 {
		t.Fatal("q in the picker did not quit")
	}
	if v := h.view(); strings.TrimSpace(v) != "" {
		t.Fatalf("quitting the picker leaves a frame behind:\n%s", v)
	}
	h = newTUI(t, "")
	if !isQuit(h.keys("ctrl+c")) {
		t.Fatal("ctrl+c in the picker did not quit")
	}
	d := tui.New(tui.Config{})
	if d.Mode() != tui.ModeDiscover || !strings.Contains(d.View().Content, "looking for browsers") {
		t.Fatalf("discover mode %s", d.Mode())
	}
	m, _ := d.Update(tui.EntriesMsg(nil))
	if !strings.Contains(m.View().Content, "no browsers found") {
		t.Fatalf("empty list:\n%s", m.View().Content)
	}
}

func TestTUIScrollsALongList(t *testing.T) {
	h := newTUI(t, "")
	h.keys("e")
	h.send(tea.WindowSizeMsg{Width: 100, Height: 12})
	v := h.view()
	more := regexp.MustCompile(`([↑↓]) \d+ more`)
	if len(h.rows()) >= 6 || len(more.FindAllString(v, -1)) != 1 || !strings.Contains(v, "↓ ") || len(strings.Split(strings.TrimRight(v, "\n"), "\n")) > 12 {
		t.Fatalf("top:\n%s", v)
	}
	h.keys("down", "down", "down", "down", "down", "down")
	rows := h.rows()
	last := rows[len(rows)-1]
	if !strings.Contains(last, "Slack") || !strings.Contains(last, "›") || !regexp.MustCompile(`↑ \d+ more`).MatchString(h.view()) {
		t.Fatalf("bottom:\n%s", h.view())
	}
}

type appliedCaps struct {
	s      tui.Settings
	relink bool
}

func TestTUICapabilities(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "project"), 0o755); err != nil {
		t.Fatal(err)
	}
	h := &tuiHarness{t: t, now: time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)}
	var applied []appliedCaps
	live := false
	h.m = tui.New(tui.Config{
		Entries:     tuiEntries(),
		Start:       func(c tui.Choice) { h.started = append(h.started, c) },
		Stop:        func() { h.stopped++ },
		Now:         func() time.Time { return h.now },
		Settings:    tui.Settings{Jerk: true, Kernel: 80},
		JerkVersion: "0.6.2",
		Runner:      []string{"sh", "-c"},
		CheckRunner: func([]string) error { return nil },
		LiveMounts:  func() bool { return live },
		Apply: func(s tui.Settings, relink bool) tui.Settings {
			applied = append(applied, appliedCaps{s, relink})
			return s
		},
	})
	h.keys("down", "down", "enter")
	h.send(tui.EventMsg(flow.Event{Event: flow.Serving, Caps: []string{"net", "http", "jerk", "jerk-seal", "cdp"}, Policy: "p"}))
	h.keys("c")
	if h.model().Mode() != tui.ModeCaps || !strings.Contains(h.view(), "ALWAYS OFFERED  net · http · cdp") {
		t.Fatalf("c: mode %s\n%s", h.model().Mode(), h.view())
	}
	if got := h.capLabels(); !slices.Equal(got, []string{"shell", "kernel", "jerk"}) {
		t.Fatalf("THIS MACHINE should read shell, kernel, jerk, got %v:\n%s", got, h.view())
	}
	h.capRow("shell")
	h.keys("space", "a", dir+"/project:proj:ro", "enter")
	v := h.view()
	for _, s := range []string{"+ shell sh -c", "+ folder proj", "applying relinks seven", "read-only"} {
		if !strings.Contains(v, s) {
			t.Fatalf("pending lacks %q:\n%s", s, v)
		}
	}
	h.keys("s")
	if len(applied) != 1 || !applied[0].relink || strings.Join(applied[0].s.Shell, " ") != "sh -c" ||
		len(applied[0].s.Folders) != 1 || applied[0].s.Folders[0].Name != "proj" || !applied[0].s.Folders[0].ReadOnly ||
		applied[0].s.Folders[0].Path != filepath.Join(dir, "project") || !applied[0].s.Jerk || applied[0].s.Kernel != 80 {
		t.Fatalf("first apply %+v", applied)
	}
	if h.model().Mode() != tui.ModeDashboard || !strings.Contains(h.view(), "relinking") {
		t.Fatalf("after s: mode %s\n%s", h.model().Mode(), h.view())
	}
	live = true
	h.keys("c")
	h.capRow("proj")
	h.keys("r")
	if !strings.Contains(h.view(), "applies live") {
		t.Fatalf("read-only toggle on a shared folder should apply live:\n%s", h.view())
	}
	h.keys("s")
	if len(applied) != 2 || applied[1].relink || applied[1].s.Folders[0].ReadOnly {
		t.Fatalf("live apply %+v", applied)
	}
	h.keys("c")
	h.capRow("proj")
	h.keys("x", "esc")
	if !strings.Contains(h.view(), "apply these changes?") {
		t.Fatalf("esc with pending changes:\n%s", h.view())
	}
	h.keys("n")
	if h.model().Mode() != tui.ModeDashboard || len(applied) != 2 {
		t.Fatalf("n should discard: mode %s, %d applies", h.model().Mode(), len(applied))
	}
	h.keys("c")
	h.capRow("kernel")
	h.keys("enter")
	h.send(tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
	h.keys("abc", "enter")
	if !strings.Contains(h.view(), `"abc" is not a port`) {
		t.Fatalf("bad port:\n%s", h.view())
	}
	h.keys("esc", "esc")
	if h.model().Mode() != tui.ModeDashboard {
		t.Fatalf("esc twice: mode %s", h.model().Mode())
	}
	h.keys("m", dir+"/nope", "enter")
	if !strings.Contains(h.view(), "is not an existing folder") || h.model().Mode() != tui.ModeCaps {
		t.Fatalf("m with a missing folder:\n%s", h.view())
	}
}

func TestTUIDashboardKeepsRelinkingOnItsOwnBye(t *testing.T) {
	h := newTUI(t, "")
	h.keys("down", "down", "enter")
	h.send(tui.EventMsg(flow.Event{Event: flow.Linked, Peer: "seven", Caps: []string{"net"}}))
	h.send(tui.EventMsg(flow.Event{Event: flow.LinkLost, Reason: flow.RelinkReason}))
	if v := h.view(); !strings.Contains(v, "relinking") || strings.Contains(v, "reconnecting") {
		t.Fatalf("after its own relink bye:\n%s", v)
	}
}

func TestTUIRunnerKeepsArgumentBoundaries(t *testing.T) {
	h := &tuiHarness{t: t, now: time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)}
	var applied []tui.Settings
	h.m = tui.New(tui.Config{
		Entries:     tuiEntries(),
		Start:       func(c tui.Choice) { h.started = append(h.started, c) },
		Now:         func() time.Time { return h.now },
		Settings:    tui.Settings{Shell: []string{"bash", "-c", "echo foo"}},
		CheckRunner: func([]string) error { return nil },
		Apply: func(s tui.Settings, _ bool) tui.Settings {
			applied = append(applied, s)
			return s
		},
	})
	h.keys("down", "down", "enter", "c")
	h.capRow("shell")
	h.keys("enter")
	if !strings.Contains(h.view(), `bash -c 'echo foo'`) {
		t.Fatalf("the runner editor:\n%s", h.view())
	}
	h.keys("enter")
	if strings.Contains(h.view(), "PENDING") {
		t.Fatalf("an unchanged runner shows as a change:\n%s", h.view())
	}
	h.capRow("kernel")
	h.keys("space", "s")
	if len(applied) != 1 || !slices.Equal(applied[0].Shell, []string{"bash", "-c", "echo foo"}) {
		t.Fatalf("applied %+v", applied)
	}
}

func newCapsTUI(t *testing.T, s tui.Settings, live bool, apply func(tui.Settings, bool) tui.Settings) *tuiHarness {
	h := &tuiHarness{t: t, now: time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)}
	h.m = tui.New(tui.Config{
		Entries:     tuiEntries(),
		Start:       func(c tui.Choice) { h.started = append(h.started, c) },
		Now:         func() time.Time { return h.now },
		Settings:    s,
		CheckRunner: func([]string) error { return nil },
		LiveMounts:  func() bool { return live },
		Apply:       apply,
	})
	h.keys("down", "down", "enter", "c")
	return h
}

func (h *tuiHarness) recent() []string {
	var out []string
	for _, l := range strings.Split(h.view(), "\n") {
		if t, ok := strings.CutPrefix(strings.TrimSpace(l), "12:00:00"); ok {
			out = append(out, strings.TrimSpace(t))
		}
	}
	return out
}

func TestTUICapabilitiesLogWhatWasApplied(t *testing.T) {
	dir := t.TempDir()
	folder := func(name string, off bool) tui.Folder {
		return tui.Folder{Path: filepath.Join(dir, name), Name: name, Off: off}
	}
	refuse := func(names ...string) func(tui.Settings, bool) tui.Settings {
		return func(s tui.Settings, _ bool) tui.Settings {
			s.Folders = slices.Clone(s.Folders)
			for i, f := range s.Folders {
				if slices.Contains(names, f.Name) {
					s.Folders[i].Off = true
				}
			}
			return s
		}
	}
	for _, c := range []struct {
		name    string
		s       tui.Settings
		live    bool
		refused []string
		rows    []string
		want    []string
	}{
		{"live", tui.Settings{Folders: []tui.Folder{folder("a", false), folder("b", true), folder("c", true)}}, true, []string{"b"}, []string{"b", "c"}, []string{"live: + folder c"}},
		{"nothing live", tui.Settings{Folders: []tui.Folder{folder("a", false), folder("b", true)}}, true, []string{"b"}, []string{"b"}, nil},
		{"relinking", tui.Settings{Kernel: 80, Folders: []tui.Folder{folder("b", true)}}, false, []string{"b"}, []string{"kernel", "b"}, []string{"relinking seven: - kernel"}},
		{"relinking for nothing", tui.Settings{Folders: []tui.Folder{folder("b", true)}}, false, []string{"b"}, []string{"b"}, []string{"relinking seven"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newCapsTUI(t, c.s, c.live, refuse(c.refused...))
			for _, r := range c.rows {
				h.capRow(r)
				h.keys("space")
			}
			h.keys("s")
			if h.model().Mode() != tui.ModeDashboard {
				t.Fatalf("after s: mode %s\n%s", h.model().Mode(), h.view())
			}
			if got := h.recent(); !slices.Equal(got, c.want) {
				t.Fatalf("recent %q, want %q:\n%s", got, c.want, h.view())
			}
		})
	}
}

func TestTUIFolderEditorKeepsAnUnchangedFolder(t *testing.T) {
	data := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(data, 0o755); err != nil {
		t.Fatal(err)
	}
	h := newCapsTUI(t, tui.Settings{Folders: []tui.Folder{{Path: data, Name: "ro"}}}, true, func(s tui.Settings, _ bool) tui.Settings { return s })
	h.capRow("ro")
	h.keys("enter")
	if !strings.Contains(h.view(), string(filepath.Separator)+"data:ro") {
		t.Fatalf("the folder editor:\n%s", h.view())
	}
	h.keys("enter")
	if v := h.view(); !strings.Contains(v, "nothing pending") || !strings.Contains(v, "ro       read-write") {
		t.Fatalf("confirming a writable folder named ro unchanged:\n%s", v)
	}
	h.keys("s")
	if !strings.Contains(h.view(), "nothing to apply") {
		t.Fatalf("s after an unchanged edit:\n%s", h.view())
	}
	h.capRow("ro")
	h.keys("enter", ":ro", "enter")
	if v := h.view(); !strings.Contains(v, "1 change pending") || !strings.Contains(v, "folder ro read-only") {
		t.Fatalf("adding :ro to a writable folder named ro:\n%s", v)
	}
}

func newEntriesTUI(t *testing.T, entries []browser.Entry) *tuiHarness {
	h := &tuiHarness{t: t, now: time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)}
	h.m = tui.New(tui.Config{
		Entries: entries,
		Start:   func(c tui.Choice) { h.started = append(h.started, c) },
		Stop:    func() { h.stopped++ },
		Now:     func() time.Time { return h.now },
	})
	return h
}

func TestTUIOffersTheDefaultBrowserRow(t *testing.T) {
	o := browser.Options{ProfilesDir: t.TempDir()}
	chrome := browser.Installed{ID: "chrome", Name: "Google Chrome", Engine: browser.EngineChromium, Version: "155.0.1.2", Path: "/g", Executable: "g", DebugSupport: browser.DebugSupported}

	t.Run("first and the best match when slicc would fall back", func(t *testing.T) {
		h := newEntriesTUI(t, flow.WithPair(o, browser.Rank(nil, []browser.Installed{chrome})))
		rows := h.rows()
		if len(rows) != 2 || !strings.Contains(rows[0], "Default browser") || !strings.Contains(rows[0], "best match") || !strings.Contains(rows[0], "no cdp") || strings.Contains(rows[1], "best match") {
			t.Fatalf("rows:\n%s", h.view())
		}
		v := h.view()
		for _, s := range []string{"Pair  seven in your everyday browser, linked over loopback without cdp", "↵ Opens seven in your default browser and pairs it over loopback (no cdp: slicc controls no browser)"} {
			if !strings.Contains(v, s) {
				t.Errorf("view lacks %q:\n%s", s, v)
			}
		}
		if strings.Index(v, "Pair") > strings.Index(v, "Launch") {
			t.Errorf("section order:\n%s", v)
		}
		h.keys("enter")
		if len(h.started) != 1 || len(h.started[0].Entries) != 1 || h.started[0].Entries[0].ID != flow.PairID || h.model().Mode() != tui.ModeDashboard {
			t.Fatalf("started %+v, mode %s", h.started, h.model().Mode())
		}
		h.send(tui.EventMsg(flow.Event{Event: flow.Serving, Caps: []string{"net"}, Policy: "local"}))
		h.send(tui.EventMsg(flow.Event{Event: flow.Pairing, URL: "https://seven.sliccy.ai/#slicc-pair=17117.x.y"}))
		v = h.view()
		for _, s := range []string{"Default browser  paired over loopback · no cdp  hosts seven", "pairing   https://seven.sliccy.ai/#slicc-pair=17117.x.y", "waiting for seven", "↵ new pairing URL", "y copy it"} {
			if !strings.Contains(v, s) {
				t.Errorf("dashboard lacks %q:\n%s", s, v)
			}
		}
		if strings.Contains(v, "BROWSERS") || strings.Contains(v, "c capabilities") {
			t.Errorf("dashboard offers what pairing can't:\n%s", v)
		}
		h.send(tui.EventMsg(flow.Event{Event: flow.Linked, Peer: "seven"}))
		if v = h.view(); strings.Contains(v, "#slicc-pair=") || !strings.Contains(v, "↵ for a URL to pair another seven") {
			t.Errorf("linked dashboard:\n%s", v)
		}
	})

	t.Run("after the browsers slicc can control otherwise", func(t *testing.T) {
		entries := flow.WithPair(o, tuiEntries())
		if entries[0].ID == flow.PairID {
			t.Fatalf("pair first with endpoints: %v", ids(entries))
		}
		h := newEntriesTUI(t, entries)
		rows := h.rows()
		if len(rows) != 5 || !strings.Contains(rows[0], "best match") || !strings.Contains(rows[4], "Default browser") || strings.Contains(rows[4], "best match") {
			t.Fatalf("rows:\n%s", h.view())
		}
	})

	t.Run("never with other browsers", func(t *testing.T) {
		h := newEntriesTUI(t, flow.WithPair(o, browser.Rank(nil, []browser.Installed{chrome})))
		h.keys("space", "down", "space", "enter")
		if len(h.started) != 0 || !strings.Contains(h.model().Message(), "can't go with other browsers") {
			t.Fatalf("started %+v, message %q", h.started, h.model().Message())
		}
	})
}

func TestTUIShowsARunningSixProfile(t *testing.T) {
	chrome := browser.Installed{ID: "chrome", Name: "Google Chrome", Engine: browser.EngineChromium, Version: "155.0.1.2", Path: "/g", Executable: "g", DebugSupport: browser.DebugSupported}
	running := browser.SixProfileEntry(browser.Six{Dir: filepath.Join(t.TempDir(), "six"), Label: "six"}, &chrome)
	running.Endpoint = &browser.Endpoint{CDP: "http://127.0.0.1:9222", Six: true, SevenOpen: true}
	idle := browser.SixProfileEntry(browser.Six{Dir: filepath.Join(t.TempDir(), "six-5711"), Label: "six:5711", Port: 5711}, &chrome)
	h := newEntriesTUI(t, append(browser.Rank(nil, []browser.Installed{chrome}), running, idle))
	rows := h.rows()
	if len(rows) != 3 || !strings.Contains(rows[1], "running") || !strings.Contains(rows[1], "seven is open") || !strings.Contains(rows[1], "Google Chrome 155 at :9222") || strings.Contains(rows[2], "running") {
		t.Fatalf("rows:\n%s", h.view())
	}
	h.keys("down")
	if v := h.view(); !strings.Contains(v, "↵ Links the seven tab in SLICC profile six, running in Google Chrome 155 at :9222") {
		t.Fatalf("detail:\n%s", v)
	}
	h.keys("enter")
	if len(h.started) != 1 || h.started[0].Entries[0].ID != "six" {
		t.Fatalf("started %+v", h.started)
	}
}
