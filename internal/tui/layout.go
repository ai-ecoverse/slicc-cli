package tui

import (
	"charm.land/lipgloss/v2"
	"fmt"
	"strings"
)

func spread(width int, left, right string) string {
	gap := 4
	if width > 0 {
		gap = max(width-lipgloss.Width(left)-lipgloss.Width(right)-1, 4)
	}
	return left + strings.Repeat(" ", gap) + right
}

func (st styles) sectionLine(label, desc string) string {
	s := "  " + st.section.Render(label)
	if desc != "" {
		s += "  " + st.faint.Render(desc)
	}
	return s
}

func (st styles) field(label, value string) string {
	return fmt.Sprintf("  %s %s", st.faint.Render(fmt.Sprintf("%-9s", label)), value)
}

func (st styles) keyBar(pairs ...[2]string) string {
	parts := make([]string, 0, len(pairs))
	for _, p := range pairs {
		parts = append(parts, st.key.Render(p[0])+" "+st.faint.Render(p[1]))
	}
	return "  " + strings.Join(parts, "   ")
}

func (st styles) rowOf(width int, color, cur bool, spans ...span) string {
	base := lipgloss.NewStyle()
	if cur {
		base = st.row
	}
	s := "  "
	if cur {
		s = "› "
		if color {
			s = st.cursor.Inherit(base).Render("▌") + base.Render(" ")
		}
	}
	for _, sp := range spans {
		s += sp.st.Inherit(base).Render(sp.text)
	}
	if cur && width > 0 && color {
		s += base.Render(strings.Repeat(" ", max(width-lipgloss.Width(s), 0)))
	}
	return s
}
