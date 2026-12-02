package tui

import (
	"fmt"
	"io"
	"runtime"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

type LeaseButton struct{ ID, Key, Label string }

type LeasePanel struct {
	Step                             int
	Title, Body, Code, Field, Insert string
	Secret, Color                    bool
	Buttons                          []LeaseButton
	Validate                         func(string) error
	Deadline                         time.Time
	DeadlineLabel, Default           string
	Observe                          func() (detail string, done bool, err error)
	Poll                             func() (ended bool, err error)
}

type leaseTick time.Time
type leasePoll struct {
	detail string
	ended  bool
	err    error
}
type leaseClick int

type leasePanelModel struct {
	cfg                          LeasePanel
	st                           styles
	input                        textinput.Model
	width, height, scroll, focus int
	status, action, detail       string
	now                          time.Time
	wantClipboard                bool
}

func newLeasePanel(c LeasePanel) leasePanelModel {
	in := textinput.New()
	in.Prompt = "› "
	in.Placeholder = c.Field
	in.CharLimit = 8192
	if c.Secret {
		in.EchoMode = textinput.EchoPassword
	}
	if c.Field != "" {
		in.SetValue(c.Insert)
		in.Focus()
	}
	in.SetWidth(48)
	return leasePanelModel{cfg: c, st: newStyles(c.Color, true), input: in, width: 76, focus: -1, now: time.Now()}
}

func RunLeasePanel(c LeasePanel, in io.Reader, out io.Writer) (action, value string, err error) {
	m, err := tea.NewProgram(newLeasePanel(c), tea.WithInput(in), tea.WithOutput(out)).Run()
	if err != nil {
		return "", "", err
	}
	end := m.(leasePanelModel)
	return end.action, end.input.Value(), nil
}

func nextLeaseTick() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg { return leaseTick(t) })
}
func (m leasePanelModel) Init() tea.Cmd {
	var cmds []tea.Cmd
	if m.cfg.Color {
		cmds = append(cmds, tea.RequestBackgroundColor)
	}
	if !m.cfg.Deadline.IsZero() || m.cfg.Poll != nil || m.cfg.Observe != nil {
		cmds = append(cmds, nextLeaseTick())
	}
	return tea.Batch(cmds...)
}
func (m leasePanelModel) finish(action string) (tea.Model, tea.Cmd) {
	m.action = action
	return m, tea.Quit
}
func (m leasePanelModel) press(i int) (tea.Model, tea.Cmd) {
	if i < 0 || i >= len(m.cfg.Buttons) {
		return m, nil
	}
	id := m.cfg.Buttons[i].ID
	m.focus = i
	switch id {
	case "copy":
		m.status = "Copy requested. You can also select the code with your terminal."
		return m, tea.SetClipboard(m.cfg.Code)
	case "paste":
		m.focus = -1
		m.wantClipboard = true
		m.status = "Use your terminal’s Paste if clipboard access is unavailable."
		return m, tea.ReadClipboard
	case "verify":
		if m.cfg.Validate != nil {
			if err := m.cfg.Validate(m.input.Value()); err != nil {
				m.focus = -1
				m.status = err.Error()
				m.input.SetValue("")
				return m, nil
			}
		}
	}
	return m.finish(id)
}
func (m leasePanelModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch v := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = max(12, v.Width-2)
		m.height = v.Height
		m.input.SetWidth(max(10, min(68, m.width-4)))
		return m, nil
	case tea.BackgroundColorMsg:
		m.st = newStyles(m.cfg.Color, v.IsDark())
		return m, nil
	case leaseClick:
		return m.press(int(v))
	case leaseTick:
		m.now = time.Time(v)
		if !m.cfg.Deadline.IsZero() && !m.now.Before(m.cfg.Deadline) {
			return m.finish("expired")
		}
		if observe := m.cfg.Observe; observe != nil {
			return m, func() tea.Msg {
				detail, done, err := observe()
				return leasePoll{detail: detail, ended: done, err: err}
			}
		}
		if m.cfg.Poll != nil {
			poll := m.cfg.Poll
			return m, func() tea.Msg { ended, err := poll(); return leasePoll{ended: ended, err: err} }
		}
		return m, nextLeaseTick()
	case leasePoll:
		m.detail = v.detail
		if v.err != nil {
			return m.finish("unknown")
		}
		if v.ended {
			return m.finish("ended")
		}
		return m, nextLeaseTick()
	case tea.MouseWheelMsg:
		switch v.Button {
		case tea.MouseWheelDown:
			m.scroll += 3
		case tea.MouseWheelUp:
			m.scroll = max(0, m.scroll-3)
		}
		return m, nil
	case tea.ClipboardMsg:
		if !m.wantClipboard || m.cfg.Field == "" {
			return m, nil
		}
		m.wantClipboard = false
		return m.paste(v.Content)
	case tea.PasteMsg:
		if m.cfg.Field != "" {
			return m.paste(v.Content)
		}
		return m, nil
	case tea.KeyPressMsg:
		return m.key(v)
	}
	return m, nil
}
func (m leasePanelModel) key(v tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := v.String()
	if action := clipboardAction(key); action != "" {
		for i, b := range m.cfg.Buttons {
			if b.ID == action {
				return m.press(i)
			}
		}
	}
	switch key {
	case "esc", "ctrl+c":
		return m.finish("cancel")
	case "pgdown":
		m.scroll += max(1, m.height-2)
		return m, nil
	case "pgup":
		m.scroll = max(0, m.scroll-max(1, m.height-2))
		return m, nil
	case "tab", "down":
		m.focus = (m.focus + 1) % len(m.cfg.Buttons)
		return m, nil
	case "shift+tab", "up":
		if m.focus <= 0 {
			m.focus = len(m.cfg.Buttons) - 1
		} else {
			m.focus--
		}
		return m, nil
	case "enter":
		if m.focus >= 0 {
			return m.press(m.focus)
		}
		for i, b := range m.cfg.Buttons {
			if m.cfg.Field != "" && b.ID == "verify" || m.cfg.Step == 2 && m.cfg.Default == b.ID {
				return m.press(i)
			}
		}
		return m, nil
	}
	for i, b := range m.cfg.Buttons {
		if b.Key != "" && key == b.Key {
			return m.press(i)
		}
	}
	if m.cfg.Field != "" {
		m.focus = -1
		m.status = ""
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(v)
		return m, cmd
	}
	return m, nil
}
func clipboardAction(key string) string {
	switch key {
	case "super+c", "ctrl+shift+c":
		return "copy"
	case "super+v", "ctrl+shift+v", "ctrl+v":
		return "paste"
	}
	return ""
}

func (m leasePanelModel) paste(s string) (tea.Model, tea.Cmd) {
	s = strings.TrimSpace(s)
	if len(s) > 8192 || strings.ContainsAny(s, "\x00\r\n\x1b") {
		m.status = "Paste one pairing value, without extra lines."
		return m, nil
	}
	m.focus = -1
	m.input.SetValue(s)
	m.status = "Inserted into the input buffer; not submitted."
	return m, nil
}
func (m leasePanelModel) hint() string {
	if !m.cfg.Secret {
		return "Click  ·  Tab and Enter  ·  Esc to close"
	}
	paste := "Ctrl+Shift+V"
	if runtime.GOOS == "darwin" {
		paste = "⌘V"
	}
	return paste + " to paste  ·  Enter to verify  ·  Tab for actions  ·  Esc to cancel"
}

func (m leasePanelModel) View() tea.View {
	st := m.st
	names := []string{"Browser", "Pair", "Review", "Live"}
	var steps []string
	for i, n := range names {
		if i+1 == m.cfg.Step {
			n = st.cursor.Render(fmt.Sprintf("%d %s", i+1, n))
		} else if i+1 < m.cfg.Step {
			n = st.good.Render("✓ " + n)
		} else {
			n = st.faint.Render(n)
		}
		steps = append(steps, n)
	}
	var lines []string
	add := func(s string) {
		lines = append(lines, strings.Split(lipgloss.NewStyle().Width(m.width).Render(s), "\n")...)
	}
	add(st.section.Render("SLICC  /  BROWSER LEASE"))
	add(strings.Join(steps, "   "))
	add("")
	add(st.title.Render(m.cfg.Title))
	add(m.cfg.Body)
	if m.detail != "" {
		add(st.accent.Render(m.detail))
	}
	if m.cfg.Code != "" {
		add(st.accent.Render(m.cfg.Code))
	}
	if m.cfg.Field != "" {
		add("")
		add(st.title.Render(m.cfg.Field))
		add(m.input.View())
	}
	if !m.cfg.Deadline.IsZero() {
		d := max(0, int(m.cfg.Deadline.Sub(m.now).Seconds()))
		label := "Access remaining"
		if m.cfg.Step == 3 {
			label = "Review window remaining"
		}
		if m.cfg.DeadlineLabel != "" {
			label = m.cfg.DeadlineLabel
		}
		add(fmt.Sprintf("%s: %d:%02d", label, d/60, d%60))
	}
	add("")
	type hit struct{ y, w, i int }
	var hits []hit
	for i, b := range m.cfg.Buttons {
		prefix := "  "
		style := st.accent
		if i == m.focus {
			prefix = "› "
			style = st.selected
		}
		s := prefix + "[ " + b.Label + " ]"
		if b.Key != "" {
			s += "  " + b.Key
		}
		y := len(lines)
		text := style.MaxWidth(m.width).Render(s)
		lines = append(lines, text)
		hits = append(hits, hit{y, lipgloss.Width(text), i})
	}
	add("")
	if m.status != "" {
		add(st.warn.Render(m.status))
	}
	add(st.faint.Render(m.hint()))
	offset, visible := 0, len(lines)
	if m.height > 1 && len(lines) > m.height {
		visible = m.height - 1
		offset = min(m.scroll, len(lines)-visible)
		lines = append(append([]string(nil), lines[offset:offset+visible]...), st.faint.Render("PgUp/PgDn or scroll for more"))
	}
	v := tea.NewView(strings.Join(lines, "\n"))
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	v.OnMouse = func(msg tea.MouseMsg) tea.Cmd {
		click, ok := msg.(tea.MouseClickMsg)
		if !ok || click.Button != tea.MouseLeft {
			return nil
		}
		for _, h := range hits {
			if click.Y >= 0 && click.Y < visible && click.Y+offset == h.y && click.X >= 0 && click.X < h.w {
				return func() tea.Msg { return leaseClick(h.i) }
			}
		}
		return nil
	}
	return v
}
