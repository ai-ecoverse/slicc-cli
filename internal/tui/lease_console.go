package tui

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

type ConsoleScope struct {
	Kind   string
	Name   string
	Detail string
	On     bool
	Fixed  bool
}

type ConsoleSession struct{ Name, Endpoint string }

type ConsoleCard struct {
	Ticket    string
	Kind      string
	Until     time.Time
	Pin       string
	Requester string
	Holder    string
	Browser   string
	TTL       time.Duration
	Scopes    []ConsoleScope
	Sessions  []ConsoleSession
}

type ConsoleAsk struct{ ID, Text string }

type ConsoleRecord struct {
	At                  time.Time
	Op, Detail, Outcome string
	Size                int
}

type ConsoleLease struct {
	ID      string
	Holder  string
	Granted time.Time
	Exp     time.Time
	Scopes  []ConsoleScope
	Asks    []ConsoleAsk
	Mutable bool
}

type ConsoleNote struct {
	At    time.Time
	Text  string
	Level int
}

const (
	NoteInfo = iota
	NoteGood
	NoteWarn
	NoteBad
)

type ConsoleState struct {
	Phase                 string
	Origin, Thread, Label string
	Requester, Trust      string
	Broker, Browser       string
	Card                  *ConsoleCard
	Lease                 *ConsoleLease
	History               []ConsoleRecord
	Notes                 []ConsoleNote
	Done                  bool
}

type ConsoleAction struct {
	Kind    string
	Ticket  string
	Value   string
	Picks   []bool
	Index   int
	Seconds int
	Approve bool
	ID      string
}

type LeaseConsole struct {
	State func() ConsoleState
	Act   func(ConsoleAction) (string, bool)
	Color bool
	Now   func() time.Time
}

type consoleTick time.Time

type consoleModel struct {
	cfg           LeaseConsole
	st            styles
	s             ConsoleState
	width, height int
	cursor        int
	picks, seen   []bool
	ticket        string
	input         textinput.Model
	entry         string
	status        string
	bad           bool
	confirm       string
	confirmAt     time.Time
	now           time.Time
}

func RunLeaseConsole(ctx context.Context, c LeaseConsole, in io.Reader, out io.Writer) error {
	_, err := tea.NewProgram(newConsole(c), tea.WithContext(ctx), tea.WithInput(in), tea.WithOutput(out)).Run()
	return err
}

func newConsole(c LeaseConsole) consoleModel {
	if c.Now == nil {
		c.Now = time.Now
	}
	in := textinput.New()
	if !c.Color {
		in.SetStyles(textinput.Styles{})
	}
	in.Prompt = "› "
	in.CharLimit = 2048
	in.SetWidth(56)
	m := consoleModel{cfg: c, st: newStyles(c.Color, true), input: in, width: 78, now: c.Now()}
	m.s = cleanState(c.State())
	m.sync()
	return m
}

func safeText(s string) string {
	if !strings.ContainsFunc(s, unsafeRune) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if unsafeRune(r) {
			b.WriteString(strings.Trim(strconv.QuoteRune(r), "'"))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func unsafeRune(r rune) bool {
	return unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == '\u2028' || r == '\u2029'
}

func cleanScopes(in []ConsoleScope) []ConsoleScope {
	out := make([]ConsoleScope, len(in))
	for i, sc := range in {
		sc.Kind, sc.Name, sc.Detail = safeText(sc.Kind), safeText(sc.Name), safeText(sc.Detail)
		out[i] = sc
	}
	return out
}

func cleanState(s ConsoleState) ConsoleState {
	for _, f := range []*string{&s.Phase, &s.Origin, &s.Thread, &s.Label, &s.Requester, &s.Trust, &s.Broker, &s.Browser} {
		*f = safeText(*f)
	}
	if s.Card != nil {
		c := *s.Card
		c.Pin, c.Requester, c.Holder, c.Browser = safeText(c.Pin), safeText(c.Requester), safeText(c.Holder), safeText(c.Browser)
		c.Scopes = cleanScopes(c.Scopes)
		c.Sessions = slices.Clone(c.Sessions)
		for i := range c.Sessions {
			c.Sessions[i].Name = safeText(c.Sessions[i].Name)
		}
		s.Card = &c
	}
	if s.Lease != nil {
		l := *s.Lease
		l.ID, l.Holder = safeText(l.ID), safeText(l.Holder)
		l.Scopes = cleanScopes(l.Scopes)
		l.Asks = slices.Clone(l.Asks)
		for i := range l.Asks {
			l.Asks[i].Text = safeText(l.Asks[i].Text)
		}
		s.Lease = &l
	}
	s.History = slices.Clone(s.History)
	for i := range s.History {
		r := &s.History[i]
		r.Op, r.Detail, r.Outcome = safeText(r.Op), safeText(r.Detail), safeText(r.Outcome)
	}
	s.Notes = slices.Clone(s.Notes)
	for i := range s.Notes {
		s.Notes[i].Text = safeText(s.Notes[i].Text)
	}
	return s
}

func consoleNext() tea.Cmd {
	return tea.Tick(250*time.Millisecond, func(t time.Time) tea.Msg { return consoleTick(t) })
}

func (m consoleModel) Init() tea.Cmd {
	cmds := []tea.Cmd{consoleNext()}
	if m.cfg.Color {
		cmds = append(cmds, tea.RequestBackgroundColor)
	}
	return tea.Batch(cmds...)
}

func (m *consoleModel) sync() {
	ticket := ""
	if m.s.Card != nil {
		ticket = m.s.Card.Ticket
	}
	if ticket != m.ticket {
		m.ticket, m.cursor, m.entry, m.status, m.bad = ticket, 0, "", "", false
		m.input.Blur()
		m.input.SetValue("")
		m.picks, m.seen = nil, nil
		if c := m.s.Card; c != nil {
			for _, sc := range c.Scopes {
				m.picks = append(m.picks, sc.On)
			}
		}
	}
	if n := m.rows(); m.cursor >= n {
		m.cursor = max(0, n-1)
	}
}

func (m consoleModel) rows() int {
	if c := m.s.Card; c != nil {
		switch c.Kind {
		case "lease":
			return len(c.Scopes)
		case "browser":
			return len(c.Sessions)
		}
		return 0
	}
	if l := m.s.Lease; l != nil {
		return len(l.Scopes) + len(l.Asks)
	}
	return 0
}

func (m consoleModel) act(a ConsoleAction) consoleModel {
	if a.Ticket == "" && m.s.Card != nil {
		a.Ticket = m.s.Card.Ticket
	}
	msg, bad := m.cfg.Act(a)
	m.status, m.bad = safeText(msg), bad
	m.s = cleanState(m.cfg.State())
	m.sync()
	return m
}

func (m consoleModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	next, cmd := m.update(msg)
	if c, ok := next.(consoleModel); ok {
		c.markSeen()
		return c, cmd
	}
	return next, cmd
}

func (m consoleModel) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch v := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = max(20, v.Width-2), v.Height
		m.input.SetWidth(max(10, min(72, m.width-6)))
		return m, nil
	case tea.BackgroundColorMsg:
		m.st = newStyles(m.cfg.Color, v.IsDark())
		return m, nil
	case consoleTick:
		m.now = time.Time(v)
		m.s = cleanState(m.cfg.State())
		m.sync()
		if m.s.Done {
			return m, tea.Quit
		}
		return m, consoleNext()
	case tea.PasteMsg:
		if m.entry != "" {
			var cmd tea.Cmd
			m.input, cmd = m.input.Update(v)
			return m, cmd
		}
		return m, nil
	case tea.KeyPressMsg:
		return m.key(v)
	}
	return m, nil
}

func (m consoleModel) confirmed(what string) bool {
	if m.confirm == what && m.now.Sub(m.confirmAt) < 4*time.Second {
		return true
	}
	return false
}

func (m consoleModel) arm(what, prompt string) consoleModel {
	m.confirm, m.confirmAt, m.status, m.bad = what, m.now, prompt, false
	return m
}

func (m consoleModel) key(v tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	k := v.String()
	if k == "ctrl+c" {
		m = m.act(ConsoleAction{Kind: "quit"})
		return m, tea.Quit
	}
	if m.entry != "" {
		switch k {
		case "esc":
			m.entry = ""
			m.input.Blur()
			m.input.SetValue("")
			m.status = ""
			return m, nil
		case "enter":
			value := strings.TrimSpace(m.input.Value())
			if m.entry == "browser" {
				m = m.answer(value)
			} else {
				m = m.act(ConsoleAction{Kind: m.entry, Value: value})
			}
			if !m.bad {
				m.entry = ""
				m.input.Blur()
				m.input.SetValue("")
			}
			return m, nil
		}
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(v)
		return m, cmd
	}
	switch k {
	case "up", "k", "shift+tab":
		if m.cursor > 0 {
			m.cursor--
		}
		return m, nil
	case "down", "j", "tab":
		if m.cursor < m.rows()-1 {
			m.cursor++
		}
		return m, nil
	case "q":
		if m.confirmed("quit") {
			m = m.act(ConsoleAction{Kind: "quit"})
			return m, tea.Quit
		}
		prompt := "Press q again to disconnect this terminal."
		if m.s.Lease != nil {
			prompt = "Press q again to disconnect; this ends the active lease."
		}
		return m.arm("quit", prompt), nil
	}
	if c := m.s.Card; c != nil {
		return m.cardKey(c, k)
	}
	if l := m.s.Lease; l != nil {
		return m.leaseKey(l, k)
	}
	return m, nil
}

func (m consoleModel) answer(value string) consoleModel {
	return m.act(ConsoleAction{Kind: "answer", Value: value, Picks: append([]bool(nil), m.picks...)})
}

func (m consoleModel) cardKey(c *ConsoleCard, k string) (tea.Model, tea.Cmd) {
	if k == "d" || k == "esc" {
		return m.answer("deny"), nil
	}
	switch c.Kind {
	case "connect":
		if k == "c" {
			return m.answer("connect"), nil
		}
	case "trust":
		switch k {
		case "o":
			return m.answer("once"), nil
		case "r":
			return m.answer("remember"), nil
		}
	case "browser":
		switch k {
		case "enter":
			if m.cursor < len(c.Sessions) {
				return m.answer(c.Sessions[m.cursor].Endpoint), nil
			}
		case "m":
			m.entry = "browser"
			m.input.Placeholder = "http://127.0.0.1:9222"
			m.status, m.bad = "", false
			return m, m.input.Focus()
		}
	case "lease":
		switch k {
		case "space", " ":
			if m.cursor < len(c.Scopes) && !c.Scopes[m.cursor].Fixed {
				m.picks[m.cursor] = !m.picks[m.cursor]
			}
		case "a":
			if slices.Contains(m.seen, false) {
				m.status, m.bad = "Not every requested scope has been on screen yet. Scroll with ↓ to review them all, then press a.", true
				return m, nil
			}
			return m.answer("approve"), nil
		}
	}
	return m, nil
}

func (m consoleModel) leaseKey(l *ConsoleLease, k string) (tea.Model, tea.Cmd) {
	ask := m.cursor - len(l.Scopes)
	switch k {
	case "e", "E":
		if !l.Mutable {
			m.status, m.bad = "This requester can't be told about a new deadline; update it to extend.", true
			return m, nil
		}
		secs := 300
		if k == "E" {
			secs = 3600
		}
		return m.act(ConsoleAction{Kind: "extend", Seconds: secs}), nil
	case "r":
		if m.confirmed("revoke") {
			m.confirm = ""
			return m.act(ConsoleAction{Kind: "revoke"}), nil
		}
		return m.arm("revoke", "Press r again to revoke the lease now."), nil
	case "space", " ", "x", "w":
		if m.cursor >= len(l.Scopes) {
			return m, nil
		}
		if !l.Mutable {
			m.status, m.bad = "This requester can't follow scope changes; revoke the lease instead.", true
			return m, nil
		}
		kind := map[string]string{"space": "toggle", " ": "toggle", "x": "remove", "w": "widen"}[k]
		return m.act(ConsoleAction{Kind: kind, Index: m.cursor}), nil
	case "+", "a":
		if !l.Mutable {
			m.status, m.bad = "This requester can't follow scope changes.", true
			return m, nil
		}
		m.entry = "site"
		m.input.Placeholder = "https://example.com or an exact https URL"
		m.status, m.bad = "", false
		return m, m.input.Focus()
	case "y", "n":
		if ask >= 0 && ask < len(l.Asks) {
			return m.act(ConsoleAction{Kind: "ask", ID: l.Asks[ask].ID, Approve: k == "y"}), nil
		}
	}
	return m, nil
}

func clock(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	s := int(d.Round(time.Second).Seconds())
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
	}
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

func shortID(s string) string {
	if len(s) <= 16 {
		return s
	}
	return s[:8] + "…" + s[len(s)-6:]
}

func (m consoleModel) chip() string {
	st := m.st
	switch {
	case m.s.Done:
		return st.faint.Render("closed")
	case m.s.Lease != nil:
		return st.good.Render("● active")
	case m.s.Card != nil && m.s.Card.Kind == "lease":
		return st.warn.Render("◌ request to review")
	case m.s.Card != nil:
		return st.warn.Render("◌ " + m.s.Phase)
	}
	return st.faint.Render("◌ " + m.s.Phase)
}

func (m consoleModel) bar(left, total time.Duration) string {
	const n = 20
	if total <= 0 {
		return ""
	}
	full := int(float64(n) * float64(max(left, 0)) / float64(total))
	full = min(max(full, 0), n)
	tone := m.st.good
	switch {
	case left < time.Minute:
		tone = m.st.bad
	case left < 5*time.Minute:
		tone = m.st.warn
	}
	return tone.Render(strings.Repeat("█", full)) + m.st.faint.Render(strings.Repeat("░", n-full))
}

func (m consoleModel) scopeRow(sc ConsoleScope, on, cur bool, off string) string {
	st := m.st
	mark := span{st.faint, "○ "}
	if on {
		mark = span{st.good, "● "}
	}
	label := sc.Kind
	if sc.Kind == "can" {
		label = sc.Name
	}
	name := sc.Detail
	if sc.Kind == "site" {
		name = sc.Name
	}
	tail := ""
	if sc.Kind == "site" {
		tail = sc.Detail
	} else if !on {
		tail = off
	}
	spans := []span{mark, {st.title, fmt.Sprintf("%-9s", label)}, {lipgloss.NewStyle(), " " + name}}
	if tail != "" {
		spans = append(spans, span{st.faint, "  " + tail})
	}
	return lipgloss.NewStyle().MaxWidth(m.width).Render(m.st.rowOf(m.width, m.cfg.Color, cur, spans...))
}

func (m consoleModel) requester() []string {
	s, st := m.s, m.st
	var b []string
	b = append(b, st.sectionLine("REQUESTER", ""))
	host := strings.TrimPrefix(strings.TrimPrefix(s.Origin, "https://"), "http://")
	b = append(b, st.field("thread", host+" / "+shortID(s.Thread)+st.faint.Render(" · "+s.Label)))
	if s.Requester != "" {
		id := s.Requester
		if s.Trust != "" {
			id += st.faint.Render(" · " + s.Trust)
		}
		b = append(b, st.field("identity", id))
	}
	if s.Browser != "" {
		b = append(b, st.field("browser", s.Browser))
	}
	return b
}

func (m consoleModel) cardView(c *ConsoleCard) ([]string, [][2]string, []int) {
	st := m.st
	left := clock(c.Until.Sub(m.now))
	var b []string
	var keys [][2]string
	var rows []int
	switch c.Kind {
	case "connect":
		b = append(b, st.sectionLine("LINK THIS TERMINAL", "review closes in "+left))
		b = append(b, st.field("broker", st.accent.Render(c.Pin)))
		b = append(b, "", "  1. In the staff inbox, open this thread's Browser session dialog.",
			"  2. Paste the broker fingerprint above and choose "+st.title.Render("Link terminal")+".",
			"  3. Then press "+st.key.Render("c")+" here. Connecting before linking is refused.")
		keys = [][2]string{{"c", "connect"}, {"d", "cancel"}}
	case "trust":
		b = append(b, st.sectionLine("TRUST THIS REQUESTER", "decide within "+left))
		b = append(b, st.field("JKT", st.accent.Render(c.Requester)))
		b = append(b, "", "  Compare this fingerprint with the one the staff inbox shows.",
			"  "+st.faint.Render("Trust only lets it send requests; each lease still needs your approval."))
		keys = [][2]string{{"o", "trust once"}, {"r", "remember"}, {"d", "reject"}}
	case "browser":
		b = append(b, st.sectionLine("CHOOSE A BROWSER", "the signed-in session the lease will use · "+left))
		if len(c.Sessions) == 0 {
			b = append(b, "  "+st.faint.Render("No running browser sessions found. Press m to enter an address."))
		}
		for i, ss := range c.Sessions {
			rows = append(rows, len(b))
			row := m.st.rowOf(m.width, m.cfg.Color, i == m.cursor, span{st.faint, "○ "}, span{st.title, ss.Name}, span{st.faint, "   " + hostPort(ss.Endpoint)})
			b = append(b, lipgloss.NewStyle().MaxWidth(m.width).Render(row))
		}
		keys = [][2]string{{"↑↓", "move"}, {"↵", "choose"}, {"m", "enter an address"}, {"d", "decline"}}
	case "lease":
		b = append(b, st.sectionLine("REQUEST", "review closes in "+left))
		b = append(b, st.field("holder", c.Holder))
		if c.Browser != "" && c.Browser != m.s.Browser {
			b = append(b, st.field("browser", c.Browser))
		}
		b = append(b, st.field("duration", c.TTL.String()+" from approval"))
		b = append(b, "", st.sectionLine("SCOPES", "space to leave a scope out"))
		for i, sc := range c.Scopes {
			on := i < len(m.picks) && m.picks[i]
			rows = append(rows, len(b))
			b = append(b, m.scopeRow(sc, on, i == m.cursor, "left out"))
		}
		b = append(b, "", "  "+st.faint.Render("An approved site runs its own scripts with your account. Allow only what the task needs."))
		keys = [][2]string{{"↑↓", "move"}, {"space", "toggle"}, {"a", "allow selected"}, {"d", "deny"}}
	}
	return b, keys, rows
}

func (m consoleModel) leaseView(l *ConsoleLease) ([]string, [][2]string, []int) {
	st := m.st
	left := l.Exp.Sub(m.now)
	var b []string
	var rows []int
	b = append(b, st.sectionLine("LEASE", st.faint.Render(l.ID)))
	b = append(b, st.field("expires", l.Exp.Format("15:04:05")+"  "+st.title.Render(clock(left))+" left  "+m.bar(left, l.Exp.Sub(l.Granted))))
	b = append(b, st.field("holder", l.Holder))
	desc := "space grant/revoke · w widen · x remove · + add site"
	if !l.Mutable {
		desc = "fixed for this requester"
	}
	b = append(b, "", st.sectionLine("SCOPES", desc))
	for i, sc := range l.Scopes {
		rows = append(rows, len(b))
		b = append(b, m.scopeRow(sc, sc.On, i == m.cursor, "not granted"))
	}
	if len(l.Asks) > 0 {
		b = append(b, "", st.sectionLine("ASKED FOR", "y approve · n deny"))
		for i, a := range l.Asks {
			cur := len(l.Scopes)+i == m.cursor
			rows = append(rows, len(b))
			row := m.st.rowOf(m.width, m.cfg.Color, cur, span{st.warn, "◌ "}, span{lipgloss.NewStyle(), a.Text})
			b = append(b, lipgloss.NewStyle().MaxWidth(m.width).Render(row))
		}
	}
	keys := [][2]string{{"e", "+5 min"}, {"E", "+1 h"}, {"r", "revoke"}}
	if !l.Mutable {
		keys = [][2]string{{"r", "revoke"}}
	}
	return b, keys, rows
}

func (m consoleModel) historyLines(room int) []string {
	st := m.st
	h := m.s.History
	if len(h) == 0 || room < 2 {
		return nil
	}
	b := []string{"", st.sectionLine("HISTORY", fmt.Sprintf("%d commands", len(h)))}
	start := max(0, len(h)-room)
	for _, r := range h[start:] {
		out := st.good.Render(r.Outcome)
		switch {
		case r.Outcome == "queued":
			out = st.warn.Render(r.Outcome)
		case r.Outcome != "ok" && r.Outcome != "granted":
			out = st.bad.Render(r.Outcome)
		}
		if r.Size > 0 && r.Outcome == "ok" {
			out += st.faint.Render(" · " + size(r.Size))
		}
		detail := r.Detail
		room := max(8, m.width-lipgloss.Width(r.Op)-30)
		detail = ansi.Truncate(detail, room, "…")
		if detail != "" {
			detail += "  "
		}
		b = append(b, fmt.Sprintf("  %s  %s %s%s", st.faint.Render(r.At.Format("15:04:05")), st.title.Render(fmt.Sprintf("%-9s", r.Op)), detail, out))
	}
	return b
}

func size(n int) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.1f kB", float64(n)/1024)
}

func (m consoleModel) notes() []string {
	st := m.st
	n := m.s.Notes
	if len(n) == 0 {
		return nil
	}
	b := []string{"", st.sectionLine("RECENT", "")}
	for _, x := range n[max(0, len(n)-4):] {
		text := x.Text
		switch x.Level {
		case NoteGood:
			text = st.good.Render(text)
		case NoteWarn:
			text = st.warn.Render(text)
		case NoteBad:
			text = st.bad.Render(text)
		}
		b = append(b, "  "+st.faint.Render(x.At.Format("15:04:05"))+"  "+text)
	}
	return b
}

type screen struct {
	lines   []string
	visible func(row int) bool
}

func (m consoleModel) render() screen {
	st := m.st
	right := ""
	if l := m.s.Lease; l != nil {
		right = st.faint.Render(clock(l.Exp.Sub(m.now)) + " left")
	}
	top := []string{spread(m.width, st.title.Render("slicc")+st.faint.Render(" · browser lease · ")+m.chip(), right), ""}
	main := append(m.requester(), "")
	var keys [][2]string
	var body []string
	var rows []int
	switch {
	case m.s.Card != nil:
		body, keys, rows = m.cardView(m.s.Card)
	case m.s.Lease != nil:
		body, keys, rows = m.leaseView(m.s.Lease)
	case m.s.Phase == "waiting for requests":
		body = []string{st.sectionLine("WAITING", ""), "  Waiting for the next request from this thread. Nothing is approved automatically."}
	default:
		body = []string{st.sectionLine(strings.ToUpper(m.s.Phase), ""), "  " + st.faint.Render("…")}
	}
	for i := range rows {
		rows[i] += len(main)
	}
	main = append(main, body...)
	var bottom []string
	if m.entry != "" {
		label := "Browser address"
		if m.entry == "site" {
			label = "Add a site"
		}
		bottom = append(bottom, "", st.sectionLine(label, "↵ save · esc cancel"), "  "+m.input.View())
	}
	if m.status != "" {
		tone := st.faint
		if m.bad {
			tone = st.bad
		}
		bottom = append(bottom, "", "  "+tone.Render(m.status))
	}
	bottom = append(bottom, "", st.keyBar(append(keys, [2]string{"q", "disconnect"})...))
	sc := screen{visible: func(int) bool { return true }}
	if m.height <= 0 {
		sc.lines = concat(top, main, m.historyLines(8), m.notes(), bottom)
		return sc.clip(m.width)
	}
	avail := m.height - len(top) - len(bottom)
	if len(main) <= avail {
		rest := avail - len(main)
		tail := m.notes()
		if len(tail) > rest {
			tail = nil
		}
		sc.lines = concat(top, main, m.historyLines(rest-len(tail)-2), tail, bottom)
		return sc.clip(m.width)
	}
	n := max(1, avail-2)
	from := 0
	if m.cursor >= 0 && m.cursor < len(rows) {
		from = min(max(0, rows[m.cursor]-n/2), len(main)-n)
	}
	sc.visible = func(r int) bool { return r >= 0 && r < len(rows) && rows[r] >= from && rows[r] < from+n }
	above, below := "", ""
	if from > 0 {
		above = "  " + st.warn.Render(fmt.Sprintf("↑ %d more lines above", from))
	}
	if left := len(main) - from - n; left > 0 {
		below = "  " + st.warn.Render(fmt.Sprintf("↓ %d more lines below · ↑↓ to scroll", left))
	}
	sc.lines = concat(top, []string{above}, main[from:from+n], []string{below}, bottom)
	return sc.clip(m.width)
}

func concat(parts ...[]string) []string {
	var out []string
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func (sc screen) clip(width int) screen {
	for i, l := range sc.lines {
		if width > 0 && lipgloss.Width(l) > width {
			sc.lines[i] = ansi.Truncate(l, width, "")
		}
	}
	return sc
}

func (m *consoleModel) markSeen() {
	c := m.s.Card
	if c == nil || c.Kind != "lease" {
		m.seen = nil
		return
	}
	if len(m.seen) != len(c.Scopes) {
		m.seen = make([]bool, len(c.Scopes))
	}
	if m.height <= 0 {
		return
	}
	sc := m.render()
	for i := range m.seen {
		if sc.visible(i) {
			m.seen[i] = true
		}
	}
}

func (m consoleModel) View() tea.View {
	v := tea.NewView(strings.Join(m.render().lines, "\n"))
	v.AltScreen = true
	return v
}
