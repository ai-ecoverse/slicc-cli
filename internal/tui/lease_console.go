package tui

import (
	"context"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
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

const (
	PhaseStarting   = "starting"
	PhaseBrowser    = "browser"
	PhaseLink       = "link"
	PhaseConnecting = "connecting"
	PhaseTrust      = "trust"
	PhaseWaiting    = "waiting"
	PhaseReview     = "review"
	PhaseActive     = "active"
)

type ConsoleState struct {
	Phase                 string
	Origin, Thread, Label string
	Requester, Trust      string
	Broker, Browser       string
	Endpoint              string
	LinkUntil, LinkTry    time.Time
	LinkNote              string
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
	edit, details bool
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
	for _, f := range []*string{&s.Phase, &s.Origin, &s.Thread, &s.Label, &s.Requester, &s.Trust, &s.Broker, &s.Browser, &s.Endpoint, &s.LinkNote} {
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
		m.ticket, m.cursor, m.entry, m.status, m.bad, m.confirm = ticket, 0, "", "", false, ""
		m.input.Blur()
		m.input.SetValue("")
		m.picks, m.seen = nil, nil
		if c := m.s.Card; c != nil {
			for _, sc := range c.Scopes {
				m.picks = append(m.picks, sc.On)
			}
		}
	}
	if m.s.Lease == nil && m.edit {
		m.edit, m.cursor = false, 0
		if m.entry == "site" {
			m.entry = ""
			m.input.Blur()
			m.input.SetValue("")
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
	if l := m.s.Lease; l != nil && m.edit {
		return len(l.Scopes)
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
	return m.confirm == what && m.now.Sub(m.confirmAt) < 4*time.Second
}

func (m consoleModel) arm(what, prompt string) consoleModel {
	m.confirm, m.confirmAt, m.status, m.bad = what, m.now, prompt, false
	return m
}

func (m consoleModel) entryKey(v tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch v.String() {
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

func (m consoleModel) key(v tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	k := v.String()
	if k == "ctrl+c" {
		m = m.act(ConsoleAction{Kind: "quit"})
		return m, tea.Quit
	}
	if m.entry != "" {
		return m.entryKey(v)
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
	case "?":
		m.details = !m.details
		return m, nil
	case "q":
		if m.confirmed("quit") {
			m = m.act(ConsoleAction{Kind: "quit"})
			return m, tea.Quit
		}
		prompt := "Press q again to quit."
		if m.s.Lease != nil {
			prompt = "Press q again to quit. That ends the agent's access now."
		}
		return m.arm("quit", prompt), nil
	}
	if c := m.s.Card; c != nil {
		return m.cardKey(c, k)
	}
	if l := m.s.Lease; l != nil {
		return m.leaseKey(l, k)
	}
	if m.s.Phase == PhaseLink && k == "y" && m.s.Broker != "" {
		m.status, m.bad = "Copied the fingerprint. If nothing was copied, select it with the mouse.", false
		return m, tea.SetClipboard(m.s.Broker)
	}
	return m, nil
}

func (m consoleModel) answer(value string) consoleModel {
	return m.act(ConsoleAction{Kind: "answer", Value: value, Picks: append([]bool(nil), m.picks...)})
}

func (m consoleModel) cardKey(c *ConsoleCard, k string) (tea.Model, tea.Cmd) {
	switch c.Kind {
	case "connect":
		switch k {
		case "c":
			return m.answer("connect"), nil
		case "d", "esc":
			return m.answer("deny"), nil
		}
	case "trust":
		switch k {
		case "o":
			return m.answer("once"), nil
		case "r":
			return m.answer("remember"), nil
		case "d", "esc":
			return m.answer("deny"), nil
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
				m.status, m.bad = "Some of the request is still below. Scroll down with ↓ to see all of it, then press a.", true
				return m, nil
			}
			return m.answer("approve"), nil
		case "d":
			return m.answer("deny"), nil
		}
	}
	return m, nil
}

func (m consoleModel) leaseKey(l *ConsoleLease, k string) (tea.Model, tea.Cmd) {
	if m.edit {
		return m.editKey(l, k)
	}
	switch k {
	case "y", "n":
		if len(l.Asks) > 0 {
			return m.act(ConsoleAction{Kind: "ask", ID: l.Asks[0].ID, Approve: k == "y"}), nil
		}
	case "e", "E":
		if !l.Mutable {
			m.status, m.bad = "This requester can't follow a new deadline.", true
			return m, nil
		}
		secs := 300
		if k == "E" {
			secs = 3600
		}
		return m.act(ConsoleAction{Kind: "extend", Seconds: secs}), nil
	case "s":
		if !l.Mutable {
			m.status, m.bad = "This requester can't follow access changes; end it with r instead.", true
			return m, nil
		}
		m.edit, m.cursor, m.status = true, 0, ""
		return m, nil
	case "r":
		if m.confirmed("revoke") {
			m.confirm = ""
			return m.act(ConsoleAction{Kind: "revoke"}), nil
		}
		return m.arm("revoke", "Press r again to end the agent's access now."), nil
	}
	return m, nil
}

func (m consoleModel) editKey(l *ConsoleLease, k string) (tea.Model, tea.Cmd) {
	switch k {
	case "esc", "s", "enter":
		m.edit, m.cursor, m.status = false, 0, ""
		return m, nil
	case "space", " ", "x", "w":
		if m.cursor >= len(l.Scopes) {
			return m, nil
		}
		kind := map[string]string{"space": "toggle", " ": "toggle", "x": "remove", "w": "widen"}[k]
		return m.act(ConsoleAction{Kind: kind, Index: m.cursor}), nil
	case "+", "a":
		m.entry = "site"
		m.input.Placeholder = "https://example.com or an exact https URL"
		m.status, m.bad = "", false
		return m, m.input.Focus()
	}
	return m, nil
}
