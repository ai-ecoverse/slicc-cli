package tui

import (
	"fmt"
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

type leasePickRow int

func (m Model) leasePickView() tea.View {
	lines := strings.Split(m.header(), "\n")
	lines = append(lines, "Use the session signed in to the page. Nothing is shared yet.", "")
	top := len(lines)
	var rows []line
	for i, it := range m.items() {
		label := ""
		if it.entry < 0 {
			label = m.foldRow(i, it.group)
		} else {
			e := m.entries[it.entry]
			name := displayName(e)
			if e.Endpoint.UserDataDir != "" {
				name += " · " + filepath.Base(e.Endpoint.UserDataDir)
			}
			label = "  " + name + "   " + m.st.faint.Render(hostPort(e.Endpoint.CDP))
			if i == m.cursor {
				label = m.st.cursor.Render("› "+name) + "   " + m.st.faint.Render(hostPort(e.Endpoint.CDP))
			}
		}
		rows = append(rows, line{text: lipgloss.NewStyle().MaxWidth(max(15, m.width)).Render(label), at: i})
	}
	available := max(1, m.height-top-4)
	start := min(max(0, m.cursor-available/2), max(0, len(rows)-available))
	shown := rows[start:min(start+available, len(rows))]
	for _, r := range shown {
		lines = append(lines, r.text)
	}
	lines = append(lines, "", m.st.key.Render("[m] Enter an address manually"), m.st.faint.Render("↑↓ move · Enter or click to choose · Esc cancel"))
	if len(shown) < len(rows) {
		lines = append(lines, fmt.Sprintf("%d sessions/rows · scroll with ↑↓", len(rows)))
	}
	v := tea.NewView(strings.Join(lines, "\n"))
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	v.OnMouse = func(msg tea.MouseMsg) tea.Cmd {
		c, ok := msg.(tea.MouseClickMsg)
		if !ok || c.Button != tea.MouseLeft {
			return nil
		}
		y := c.Y - top
		if y >= 0 && y < len(shown) {
			return func() tea.Msg { return leasePickRow(shown[y].at) }
		}
		if y == len(shown)+1 && c.X < 29 {
			return func() tea.Msg { return tea.KeyPressMsg{Code: 'm', Text: "m"} }
		}
		return nil
	}
	return v
}
