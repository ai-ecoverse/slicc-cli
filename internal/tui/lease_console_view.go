package tui

import (
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

var consoleSteps = [...]string{"Browser", "Link", "Trust", "Request", "Access"}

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

func human(d time.Duration) string {
	d = d.Round(time.Second)
	h, mnt, s := int(d.Hours()), int(d.Minutes())%60, int(d.Seconds())%60
	switch {
	case h > 0 && mnt > 0:
		return fmt.Sprintf("%d h %d min", h, mnt)
	case h > 0:
		return fmt.Sprintf("%d h", h)
	case mnt > 0 && s > 0:
		return fmt.Sprintf("%d min %d s", mnt, s)
	case mnt > 0:
		return fmt.Sprintf("%d min", mnt)
	}
	return fmt.Sprintf("%d s", s)
}

func shortID(s string) string {
	if len(s) <= 16 {
		return s
	}
	return s[:8] + "…" + s[len(s)-6:]
}

func size(n int) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.1f kB", float64(n)/1024)
}

func site(u string) string { return strings.TrimPrefix(u, "https://") }

var scopeWords = map[string]string{
	"read":     "open pages and read what they show",
	"interact": "click, type and fill in forms",
	"eval":     "run its own JavaScript in the page",
	"storage":  "read cookies and site storage",
}

func scopeWord(name, fallback string) string {
	if w := scopeWords[name]; w != "" {
		return w
	}
	return fallback
}

func siteKind(k string) string {
	switch k {
	case "origin":
		return "whole site"
	case "exact":
		return "this page only"
	case "path-prefix":
		return "pages under this path"
	}
	return k
}

func (m consoleModel) step() int {
	switch m.s.Phase {
	case PhaseBrowser:
		return 0
	case PhaseLink, PhaseConnecting:
		return 1
	case PhaseTrust:
		return 2
	case PhaseActive:
		return 4
	case PhaseWaiting, PhaseReview:
		return 3
	}
	if m.s.Lease != nil {
		return 4
	}
	return -1
}

func (m consoleModel) steps() string {
	st := m.st
	cur := m.step()
	parts := make([]string, len(consoleSteps))
	for i, name := range consoleSteps {
		switch {
		case cur < 0:
			parts[i] = st.faint.Render(name)
		case i < cur:
			parts[i] = st.good.Render("✓ " + name)
		case i == cur:
			parts[i] = st.title.Render("● " + name)
		default:
			parts[i] = st.faint.Render("○ " + name)
		}
	}
	return "  " + strings.Join(parts, st.faint.Render(" ─ "))
}

func (m consoleModel) header() string {
	st := m.st
	host := strings.TrimPrefix(strings.TrimPrefix(m.s.Origin, "https://"), "http://")
	right := st.faint.Render(host + " · thread " + shortID(m.s.Thread))
	return spread(m.width, st.title.Render("slicc")+st.faint.Render(" · browser lease"), right)
}

const (
	turnHere = iota
	turnAgent
	turnWait
	turnActive
)

func (m consoleModel) chip(kind int) string {
	label := map[int]string{turnHere: "YOUR TURN", turnAgent: "YOUR AGENT", turnWait: "WAITING", turnActive: "ACTIVE"}[kind]
	if !m.cfg.Color {
		return "[" + label + "]"
	}
	colors := map[int][2]string{turnHere: {"#1b1b1b", "#e5a50a"}, turnAgent: {"#ffffff", "#3a7bd5"}, turnWait: {"#e6e6e6", "#4b5263"}, turnActive: {"#ffffff", "#2e8b46"}}[kind]
	return lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(colors[0])).Background(lipgloss.Color(colors[1])).Render(" " + label + " ")
}

func (m consoleModel) banner(kind int, text, right string) []string {
	left := "  " + m.chip(kind) + " " + m.st.title.Render(text)
	if right == "" {
		return []string{left}
	}
	return []string{spread(m.width, left, right)}
}

func (m consoleModel) spinner() string {
	frames := []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
	return frames[int(m.now.UnixMilli()/250)%len(frames)]
}

func (m consoleModel) hint(s string) string { return "  " + m.st.faint.Render(s) }

type part struct {
	body []string
	keys [][2]string
	rows []int
}

func (p *part) add(lines ...string) { p.body = append(p.body, lines...) }

func (p *part) row(line string) {
	p.rows = append(p.rows, len(p.body))
	p.body = append(p.body, line)
}

func (m consoleModel) markRow(on, cur bool, label, value, tail string) string {
	st := m.st
	mark := span{st.faint, "○ "}
	if on {
		mark = span{st.good, "● "}
	}
	spans := []span{mark, {st.title, label}}
	if value != "" {
		spans = []span{mark, {st.title, fmt.Sprintf("%-9s", label)}, {lipgloss.NewStyle(), " " + value}}
	}
	if tail != "" {
		spans = append(spans, span{st.faint, "   " + tail})
	}
	return lipgloss.NewStyle().MaxWidth(m.width).Render(st.rowOf(m.width, m.cfg.Color, cur, spans...))
}

func (m consoleModel) scopeList(p *part, scopes []ConsoleScope, on func(int) bool, off string) {
	st := m.st
	sites := false
	for i, sc := range scopes {
		if sc.Kind == "site" && !sites {
			sites = true
			p.add("  " + st.section.Render("Sites"))
		}
		if sc.Kind == "can" && (i == 0 || scopes[i-1].Kind != "can") {
			p.add("  " + st.section.Render("Access"))
		}
		cur := i == m.cursor
		if sc.Kind == "site" {
			tail := siteKind(sc.Detail)
			if !on(i) {
				tail = off
			}
			p.row(m.markRow(on(i), cur, site(sc.Name), "", tail))
			continue
		}
		tail := ""
		switch {
		case sc.Fixed:
			tail = "always included"
		case !on(i):
			tail = off
		}
		p.row(m.markRow(on(i), cur, sc.Name, scopeWord(sc.Name, sc.Detail), tail))
	}
}

func (m consoleModel) browserPart(c *ConsoleCard) part {
	var p part
	p.add(m.banner(turnHere, "Choose the browser the agent will use", "")...)
	p.add(m.hint("The agent works in a new tab of this browser, with its signed-in accounts."), "")
	if len(c.Sessions) == 0 {
		p.add("  No running browser was found. Press " + m.st.key.Render("m") + " to type its debugging address.")
	}
	for i, ss := range c.Sessions {
		p.row(lipgloss.NewStyle().MaxWidth(m.width).Render(m.st.rowOf(m.width, m.cfg.Color, i == m.cursor, span{m.st.title, ss.Name}, span{m.st.faint, "   " + hostPort(ss.Endpoint)})))
	}
	if len(c.Sessions) > 0 {
		p.keys = [][2]string{{"↑↓", "move"}, {"↵", "use this browser"}, {"m", "type an address"}}
	} else {
		p.keys = [][2]string{{"m", "type an address"}}
	}
	return p
}

func (m consoleModel) linkPart() part {
	st := m.st
	var p part
	p.add(m.banner(turnAgent, "Link this terminal to your agent", "")...)
	p.add(m.hint("Nothing to press here. This screen moves on by itself once it is linked."), "")
	p.add("  In the thread's "+st.title.Render("Browser session")+" dialog, paste this fingerprint", "  and choose "+st.title.Render("Link terminal")+":", "")
	p.add("    "+st.accent.Render(m.s.Broker), "")
	wait := st.faint.Render(m.spinner()) + " Waiting for the link"
	if !m.s.LinkUntil.IsZero() {
		wait += st.faint.Render(" · " + clock(m.s.LinkUntil.Sub(m.now)) + " left to link")
	}
	p.add("  " + wait)
	if m.s.LinkNote != "" {
		p.add(m.hint(m.s.LinkNote))
	}
	p.keys = [][2]string{{"y", "copy fingerprint"}}
	return p
}

func (m consoleModel) connectPart(c *ConsoleCard) part {
	var p part
	p.add(m.banner(turnAgent, "Link this terminal to your agent", "")...)
	p.add("", "  Paste this fingerprint in the thread's Browser session dialog, then press c:", "", "    "+m.st.accent.Render(c.Pin))
	p.keys = [][2]string{{"c", "connect"}, {"d", "cancel"}}
	return p
}

func (m consoleModel) trustPart(c *ConsoleCard) part {
	st := m.st
	var p part
	p.add(m.banner(turnHere, "Is this the thread you linked?", st.faint.Render(clock(c.Until.Sub(m.now))+" left"))...)
	p.add(m.hint("Trusting lets it send requests. You still approve each one."), "")
	p.add("  The inbox dialog shows this requester fingerprint. Check that it matches:", "")
	p.add("    " + st.accent.Render(c.Requester))
	p.keys = [][2]string{{"o", "yes, for now"}, {"r", "yes, and remember"}, {"d", "no, disconnect"}}
	return p
}

func (m consoleModel) reviewPart(c *ConsoleCard) part {
	st := m.st
	var p part
	p.add(m.banner(turnHere, "The agent asks for browser access", st.faint.Render("answer within "+clock(c.Until.Sub(m.now))))...)
	where := ""
	if m.s.Browser != "" {
		where = " in " + m.s.Browser
	}
	p.add(m.hint("For "+human(c.TTL)+where+"."), m.hint("Leave out anything the task doesn't need with space, then press a."), "")
	m.scopeList(&p, c.Scopes, func(i int) bool { return i < len(m.picks) && m.picks[i] }, "left out")
	p.add("", m.hint("Sites run their own scripts with your accounts. You can change or end access later."))
	p.keys = [][2]string{{"↑↓", "move"}, {"space", "include / leave out"}, {"a", "approve"}, {"d", "deny"}}
	return p
}

func (m consoleModel) bar(left, total time.Duration) string {
	const n = 16
	if total <= 0 {
		return ""
	}
	full := min(max(int(float64(n)*float64(max(left, 0))/float64(total)), 0), n)
	tone := m.st.good
	switch {
	case left < time.Minute:
		tone = m.st.bad
	case left < 5*time.Minute:
		tone = m.st.warn
	}
	return tone.Render(strings.Repeat("█", full)) + m.st.faint.Render(strings.Repeat("░", n-full))
}

func (m consoleModel) activePart(l *ConsoleLease) part {
	st := m.st
	var p part
	left := l.Exp.Sub(m.now)
	timer := st.title.Render(clock(left)+" left") + "  " + m.bar(left, l.Exp.Sub(l.Granted))
	switch {
	case m.edit:
		p.add(m.banner(turnHere, "Change what the agent may do", timer)...)
		p.add(m.hint("Changes apply at once."), "")
		m.scopeList(&p, l.Scopes, func(i int) bool { return l.Scopes[i].On }, "not granted")
		p.keys = [][2]string{{"↑↓", "move"}, {"space", "grant / take away"}, {"w", "whole site"}, {"x", "remove site"}, {"+", "add site"}, {"esc", "done"}}
		return p
	case len(l.Asks) > 0:
		p.add(m.banner(turnHere, "The agent asks for more access", timer)...)
		p.add(m.hint("It keeps what it has while you decide."), "")
		for i, a := range l.Asks {
			mark := "  ◌ "
			if i == 0 {
				mark = "  " + st.accent.Render("▶ ")
			}
			text := a.Text
			if w := scopeWords[a.Text]; w != "" {
				text += st.faint.Render(": " + w)
			}
			p.add(mark + text)
		}
		p.add("")
		p.keys = [][2]string{{"y", "allow"}, {"n", "decline"}}
	default:
		p.add(m.banner(turnActive, "The agent can use the browser", timer)...)
		p.add(m.hint("Nothing to do. Watch what it runs below, change its access, or end it."), "")
		p.keys = [][2]string{{"e", "+5 min"}, {"E", "+1 h"}, {"s", "change access"}, {"r", "end access"}}
		if !l.Mutable {
			p.keys = [][2]string{{"r", "end access"}}
		}
	}
	var sites, granted, missing []string
	for _, sc := range l.Scopes {
		switch {
		case sc.Kind == "site":
			sites = append(sites, site(sc.Name))
		case sc.On:
			granted = append(granted, sc.Name)
		default:
			missing = append(missing, sc.Name)
		}
	}
	p.add(st.field("sites", strings.Join(sites, ", ")))
	access := strings.Join(granted, " · ")
	if len(missing) > 0 {
		access += st.faint.Render("   not: " + strings.Join(missing, ", "))
	}
	p.add(st.field("access", access))
	return p
}

func (m consoleModel) waitPart(text, hint string) part {
	var p part
	p.add(m.banner(turnWait, m.spinner()+" "+text, "")...)
	if hint != "" {
		p.add(m.hint(hint))
	}
	return p
}

func (m consoleModel) history(room int, title string) []string {
	st := m.st
	h := m.s.History
	if len(h) == 0 || room < 3 {
		return nil
	}
	b := []string{"", st.sectionLine(title, fmt.Sprintf("%d so far", len(h)))}
	for _, r := range h[max(0, len(h)-(room-2)):] {
		out := st.good.Render(r.Outcome)
		switch {
		case r.Outcome == "queued":
			out = st.warn.Render("asked")
		case r.Outcome != "ok" && r.Outcome != "granted":
			out = st.bad.Render(r.Outcome)
		}
		if r.Size > 0 && r.Outcome == "ok" {
			out += st.faint.Render(" · " + size(r.Size))
		}
		detail := ansi.Truncate(site(r.Detail), max(8, m.width-36), "…")
		if detail != "" {
			detail += "  "
		}
		b = append(b, fmt.Sprintf("  %s  %s %s%s", st.faint.Render(r.At.Format("15:04:05")), st.title.Render(fmt.Sprintf("%-9s", r.Op)), detail, out))
	}
	return b
}

func (m consoleModel) lastNote() string {
	n := m.s.Notes
	if len(n) == 0 {
		return ""
	}
	x := n[len(n)-1]
	text := m.st.faint.Render(x.At.Format("15:04:05") + "  " + x.Text)
	switch x.Level {
	case NoteGood:
		text = m.st.faint.Render(x.At.Format("15:04:05")+"  ") + m.st.good.Render(x.Text)
	case NoteWarn:
		text = m.st.faint.Render(x.At.Format("15:04:05")+"  ") + m.st.warn.Render(x.Text)
	case NoteBad:
		text = m.st.faint.Render(x.At.Format("15:04:05")+"  ") + m.st.bad.Render(x.Text)
	}
	return "  " + text
}

func (m consoleModel) detailLines() []string {
	st := m.st
	s := m.s
	b := []string{"", st.sectionLine("DETAILS", "? to hide and show the history again")}
	b = append(b, st.field("thread", s.Thread))
	b = append(b, st.field("label", s.Label))
	if s.Requester != "" {
		b = append(b, st.field("requester", s.Requester+st.faint.Render("  "+s.Trust)))
	}
	if s.Broker != "" {
		b = append(b, st.field("broker", s.Broker))
	}
	if s.Endpoint != "" {
		b = append(b, st.field("browser", s.Browser+st.faint.Render("  "+s.Endpoint)))
	}
	if l := s.Lease; l != nil {
		b = append(b, st.field("lease", l.ID+st.faint.Render("  until "+l.Exp.Format("15:04:05"))))
		b = append(b, st.field("holder", l.Holder))
	}
	return b
}

func (m consoleModel) part() part {
	if c := m.s.Card; c != nil {
		switch c.Kind {
		case "browser":
			return m.browserPart(c)
		case "connect":
			return m.connectPart(c)
		case "trust":
			return m.trustPart(c)
		case "lease":
			return m.reviewPart(c)
		}
	}
	if l := m.s.Lease; l != nil {
		return m.activePart(l)
	}
	switch m.s.Phase {
	case PhaseLink:
		return m.linkPart()
	case PhaseConnecting:
		return m.waitPart("Connecting to the inbox", "")
	case PhaseWaiting:
		return m.waitPart("Waiting for the agent to ask for access", "Nothing to do. Leave this terminal open; you'll approve each request here.")
	case PhaseReview:
		return m.waitPart("Opening the request", "")
	}
	return m.waitPart("Starting", "")
}

type screen struct {
	lines   []string
	visible func(row int) bool
}

func (m consoleModel) render() screen {
	st := m.st
	top := []string{m.header(), m.steps(), ""}
	p := m.part()
	main := p.body
	var extra []string
	switch {
	case m.details:
		extra = m.detailLines()
	case m.s.Lease != nil && !m.edit:
		extra = m.history(max(3, m.height-len(top)-len(main)-7), "WHAT THE AGENT RAN")
	case m.s.Phase == PhaseWaiting && len(m.s.History) > 0:
		extra = m.history(5, "EARLIER THIS SESSION")
	}
	var bottom []string
	if m.entry != "" {
		label := "Browser address"
		if m.entry == "site" {
			label = "Add a site"
		}
		bottom = append(bottom, "", st.sectionLine(label, "↵ save · esc cancel"), "  "+m.input.View())
	}
	switch {
	case m.status != "":
		tone := st.warn
		if m.bad {
			tone = st.bad
		}
		bottom = append(bottom, "", "  "+tone.Render(m.status))
	case m.s.Card == nil:
		if n := m.lastNote(); n != "" {
			bottom = append(bottom, "", n)
		}
	}
	keys := append(p.keys, [2]string{"?", "details"}, [2]string{"q", "quit"})
	bottom = append(bottom, "")
	bottom = append(bottom, m.keyLines(keys)...)
	sc := screen{visible: func(int) bool { return true }}
	if m.height <= 0 {
		sc.lines = concat(top, main, extra, bottom)
		return sc.clip(m.width)
	}
	avail := m.height - len(top) - len(bottom)
	if len(main) <= avail {
		if len(main)+len(extra) > avail {
			extra = extra[:max(0, avail-len(main))]
		}
		sc.lines = concat(top, main, extra, bottom)
		return sc.clip(m.width)
	}
	n := max(1, avail-2)
	from := 0
	if m.cursor >= 0 && m.cursor < len(p.rows) {
		from = min(max(0, p.rows[m.cursor]-n/2), len(main)-n)
	}
	rows := p.rows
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

func (m consoleModel) keyLines(keys [][2]string) []string {
	if line := m.st.keyBar(keys...); m.width <= 0 || lipgloss.Width(line) <= m.width {
		return []string{line}
	}
	for cut := len(keys) - 1; cut > 0; cut-- {
		if lipgloss.Width(m.st.keyBar(keys[:cut]...)) <= m.width {
			return []string{m.st.keyBar(keys[:cut]...), m.st.keyBar(keys[cut:]...)}
		}
	}
	return []string{m.st.keyBar(keys...)}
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

func LeaseFarewell(commands int, reason string, color bool) string {
	st := newStyles(color, true)
	head := st.title.Render("slicc") + st.faint.Render(" · browser lease ended")
	what := "You quit. The agent has no browser access."
	if reason != "" {
		what = "Stopped: " + reason + ". The agent has no browser access."
	}
	ran := fmt.Sprintf("It ran %d commands this session.", commands)
	if commands == 1 {
		ran = "It ran 1 command this session."
	}
	return head + "\n  " + what + "\n  " + st.faint.Render(ran)
}
