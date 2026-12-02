package tui

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
)

type LeaseField struct{ Label, Value string }

var leaseSteps = [...]string{"browser", "pair", "review", "live"}

func (st styles) leaseHeader(width, step int) string {
	left := st.title.Render("slicc") + st.faint.Render(" · browser lease")
	right := st.faint.Render(fmt.Sprintf("%d/4 · %s", step, leaseSteps[step-1]))
	return spread(width, left, right)
}

func (m leasePanelModel) fieldLines(label, value string) []string {
	prefix := m.st.field(label, "")
	indent := lipgloss.Width(prefix)
	if m.width-indent < 8 {
		return []string{prefix, "  " + value}
	}
	wrapped := strings.Split(lipgloss.NewStyle().Width(m.width-indent).Render(value), "\n")
	for i, s := range wrapped {
		if i == 0 {
			wrapped[i] = prefix + strings.TrimRight(s, " ")
		} else {
			wrapped[i] = strings.Repeat(" ", indent) + strings.TrimRight(s, " ")
		}
	}
	return wrapped
}

func (m leasePanelModel) summaryLines() []string {
	c, st := m.cfg, m.st
	section := "PAIRING"
	switch c.Step {
	case 1:
		section = "BROWSER"
	case 3:
		section = "REQUEST"
	case 4:
		section = "ACCESS"
	}
	title := c.Title
	if c.Step == 4 {
		title = st.good.Render("● active")
	} else if c.Observe != nil {
		title = st.warn.Render("◌ waiting for requester")
	} else {
		title = st.title.Render(title)
	}
	lines := []string{st.leaseHeader(m.width, c.Step), "", st.sectionLine(section, ""), "  " + title}
	for _, f := range c.Fields {
		lines = append(lines, m.fieldLines(f.Label, f.Value)...)
	}
	if c.Body != "" {
		for _, s := range strings.Split(c.Body, "\n") {
			lines = append(lines, "  "+s)
		}
	}
	if m.detail != "" {
		lines = append(lines, m.fieldLines("link", m.detail)...)
	}
	if c.Code != "" {
		lines = append(lines, m.fieldLines("code", st.accent.Render(c.Code))...)
	}
	if c.Field != "" {
		lines = append(lines, "", st.sectionLine(c.Field, ""), "  "+m.input.View())
	}
	if m.status != "" {
		tone := st.faint
		if m.invalid {
			tone = st.bad
		}
		lines = append(lines, "  "+tone.Render(m.status))
	}
	if !c.Deadline.IsZero() {
		d := max(0, int(c.Deadline.Sub(m.now).Seconds()))
		label := c.DeadlineLabel
		if label == "" {
			label = "Access remaining"
			if c.Step == 3 {
				label = "Review window remaining"
			}
		}
		lines = append(lines, "  "+st.faint.Render(label+":")+fmt.Sprintf(" %d:%02d", d/60, d%60))
	}
	return lines
}

func (m leasePanelModel) actionRow(i int) (string, int) {
	b := m.cfg.Buttons[i]
	key := b.Key
	if key == "enter" {
		key = "↵"
	}
	sp := []span{{m.st.key, fmt.Sprintf("%-2s", key)}, {lipgloss.NewStyle(), "  " + b.Label}}
	return m.st.rowOf(m.width, m.cfg.Color, i == m.focus, sp...), 2 + spansWidth(sp)
}

func (m leasePanelModel) footer() string {
	pairs := [][2]string{{"↑↓/tab", "move"}, {"↵/click", "choose"}, {"esc", "close"}}
	if m.cfg.Secret {
		pairs = append([][2]string{{pasteKey(), "paste"}}, pairs...)
	}
	return m.st.keyBar(pairs...)
}

func LeaseReceipt(state, detail, command string, color, dark bool) string {
	st := newStyles(color, dark)
	mark := st.faint.Render("○ " + state)
	switch state {
	case "active", "approved":
		mark = st.good.Render("● " + state)
	case "expired", "denied":
		mark = st.warn.Render("○ " + state)
	}
	header := st.title.Render("slicc") + st.faint.Render(" · browser lease · ") + mark
	if detail != "" {
		header += "\n" + st.field("access", detail)
	}
	if command != "" {
		header += "\n" + st.field("revoke", command)
	}
	return header
}
