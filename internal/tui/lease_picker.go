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
	lines = append(lines, "", m.sectionLine("Running", "choose the session signed in to the page"))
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
			label = m.rowOf(i == m.cursor, span{m.st.faint, "○ "}, span{m.st.title, name}, span{m.st.faint, "   " + hostPort(e.Endpoint.CDP)})
		}
		rows = append(rows, line{text: lipgloss.NewStyle().MaxWidth(max(15, m.width)).Render(label), at: i})
	}
	available := max(1, m.height-top-4)
	start := min(max(0, m.cursor-available/2), max(0, len(rows)-available))
	shown := rows[start:min(start+available, len(rows))]
	for _, r := range shown {
		lines = append(lines, r.text)
	}
	manual := m.keyBar([2]string{"m", "Enter an address manually"})
	lines = append(lines, "", manual, m.keyBar([2]string{"↑↓", "move"}, [2]string{"↵", "choose"}, [2]string{"click", "choose"}, [2]string{"esc", "cancel"}))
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
		if y == len(shown)+1 && c.X >= 0 && c.X < lipgloss.Width(manual) {
			return func() tea.Msg { return tea.KeyPressMsg{Code: 'm', Text: "m"} }
		}
		return nil
	}
	return v
}
