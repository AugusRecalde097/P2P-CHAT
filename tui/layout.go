package tui

import (
	"fmt"
	"image/color"
	"strings"

	"charm.land/lipgloss/v2"
)

const (
	minWidth          = 40
	minHeight         = 10
	sidebarBreakpoint = 80
	headerHeight      = 1
	inputHeight       = 3
	footerHeight      = 1
)

// layout contiene la geometría exacta de cada zona para un tamaño de terminal.
type layout struct {
	width, height int
	bodyHeight    int
	mainWidth     int
	sideWidth     int // 0 cuando el panel lateral está colapsado
}

func computeLayout(width, height int) layout {
	l := layout{width: width, height: height}
	l.bodyHeight = max(3, height-headerHeight-inputHeight-footerHeight)
	if width >= sidebarBreakpoint {
		l.sideWidth = min(36, max(26, width*28/100))
	}
	l.mainWidth = width - l.sideWidth
	return l
}

// panelInner devuelve el área útil dentro de un panel (borde + padding de 1).
func panelInner(width, height int) (int, int) {
	return max(1, width-4), max(1, height-2)
}

// truncate recorta una línea (con ANSI) a w columnas visibles.
func truncate(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if lipgloss.Width(s) <= w {
		return s
	}
	return lipgloss.NewStyle().MaxWidth(w).Render(s)
}

// fit recorta o completa con espacios una línea hasta exactamente w columnas.
func fit(s string, w int) string {
	s = truncate(s, w)
	if pad := w - lipgloss.Width(s); pad > 0 {
		s += strings.Repeat(" ", pad)
	}
	return s
}

// renderBox dibuja una caja redondeada de w×h con títulos incrustados en el
// borde superior: ╭─ izquierda ─────── derecha ─╮
func renderBox(left, right string, body []string, w, h int, border color.Color) string {
	bs := lipgloss.NewStyle().Foreground(border)
	innerW, innerH := panelInner(w, h)

	lines := make([]string, 0, h)
	lines = append(lines, topBorder(left, right, w, bs))
	for i := 0; i < innerH; i++ {
		content := ""
		if i < len(body) {
			content = body[i]
		}
		lines = append(lines, bs.Render("│")+" "+fit(content, innerW)+" "+bs.Render("│"))
	}
	lines = append(lines, bs.Render("╰"+strings.Repeat("─", max(0, w-2))+"╯"))
	return strings.Join(lines, "\n")
}

func topBorder(left, right string, w int, bs lipgloss.Style) string {
	if left != "" {
		left = " " + left + " "
	}
	if right != "" {
		right = " " + right + " "
	}
	// ╭ ─ left [fill] right ─ ╮  → 4 columnas fijas + al menos 1 de relleno.
	if 5+lipgloss.Width(left)+lipgloss.Width(right) > w {
		right = ""
	}
	if 5+lipgloss.Width(left) > w {
		left = truncate(left, max(0, w-5))
	}
	fill := max(0, w-4-lipgloss.Width(left)-lipgloss.Width(right))
	return bs.Render("╭─") + left + bs.Render(strings.Repeat("─", fill)) + right + bs.Render("─╮")
}

func splitLines(s string) []string {
	return strings.Split(strings.TrimRight(s, "\n"), "\n")
}

func (m *model) renderHeader() string {
	left := brandStyle.Render("P2P CHAT") +
		dimStyle.Render(" │ ") +
		nickStyle(m.node.ID).Render(m.node.CurrentNick()) +
		mutedStyle.Render(" · ID "+shortID(m.node.ID)) +
		dimStyle.Render(" │ ") +
		mutedStyle.Render("escuchando :"+m.node.Port)

	var badges []string
	switch m.opts.Mode {
	case "dev":
		badges = append(badges, badge("DEV", colorDev))
	case "prod":
		badges = append(badges, badge("PROD", colorProd))
	}
	badges = append(badges, m.soundBadge())
	right := strings.Join(badges, " ")

	gap := m.width - lipgloss.Width(left) - lipgloss.Width(right)
	if gap < 1 {
		left = truncate(left, max(0, m.width-lipgloss.Width(right)-1))
		gap = m.width - lipgloss.Width(left) - lipgloss.Width(right)
	}
	if gap < 1 {
		return fit(left, m.width)
	}
	return left + strings.Repeat(" ", gap) + right
}

func (m *model) soundBadge() string {
	switch m.soundMode {
	case soundAll:
		return secureStyle.Render("🔔 ALL")
	case soundDirect:
		return routedStyle.Render("🔔 DM")
	default:
		return dimStyle.Render("🔕 OFF")
	}
}

func (m *model) renderTabs() string {
	tabs := []struct {
		view  viewKind
		label string
	}{
		{viewChat, "1 Chat"},
		{viewGraph, "2 Red"},
		{viewHelp, "3 Ayuda"},
	}
	parts := make([]string, 0, len(tabs))
	for _, tab := range tabs {
		if tab.view == m.view {
			parts = append(parts, focusStyle.Render("["+tab.label+"]"))
		} else {
			parts = append(parts, dimStyle.Render(tab.label))
		}
	}
	return strings.Join(parts, dimStyle.Render(" · "))
}

func (m *model) mainTitle() string {
	switch m.view {
	case viewGraph:
		return focusStyle.Render("Red / Grafo")
	case viewHelp:
		return focusStyle.Render("Ayuda")
	}
	if m.dmRecipientID == "" {
		return focusStyle.Render("Conversación") + mutedStyle.Render(" (Global)")
	}
	return focusStyle.Render("Conversación") + mutedStyle.Render(" (DM con ") +
		nickStyle(m.dmRecipientID).Render(m.dmRecipientNick) + mutedStyle.Render(")")
}

func (m *model) renderBody(l layout) string {
	innerW, innerH := panelInner(l.mainWidth, l.bodyHeight)

	var content []string
	switch m.view {
	case viewChat:
		if m.isEmptyState() {
			content = splitLines(m.renderOnboarding(innerW, innerH))
		} else {
			content = splitLines(m.history.View())
		}
	default:
		content = splitLines(m.aux.View())
	}

	right := m.renderTabs()
	if l.sideWidth == 0 {
		summary := secureStyle.Render("●") + mutedStyle.Render(fmt.Sprintf(" %d", len(m.peers)))
		if unread := m.totalUnread(); unread > 0 {
			summary += " " + unreadStyle.Render(fmt.Sprintf("✉ %d", unread))
		}
		right = summary + dimStyle.Render(" │ ") + right
	}

	mainBorder := colorBorder
	if m.focus == focusChat {
		mainBorder = colorFocus
	}
	main := renderBox(m.mainTitle(), right, content, l.mainWidth, l.bodyHeight, mainBorder)
	if l.sideWidth == 0 {
		return main
	}

	sideBorder := colorBorder
	if m.focus == focusPeers {
		sideBorder = colorFocus
	}
	sideInnerW, sideInnerH := panelInner(l.sideWidth, l.bodyHeight)
	sideTitle := focusStyle.Render("Conectados") + mutedStyle.Render(fmt.Sprintf(" (%d)", len(m.peers)))
	side := renderBox(sideTitle, "", m.renderPeerLines(sideInnerW, sideInnerH), l.sideWidth, l.bodyHeight, sideBorder)

	mainLines := splitLines(main)
	sideLines := splitLines(side)
	for i := range mainLines {
		if i < len(sideLines) {
			mainLines[i] += sideLines[i]
		}
	}
	return strings.Join(mainLines, "\n")
}

func (m *model) renderInput(l layout) string {
	return renderBox("", "", []string{m.input.View()}, l.width, inputHeight, m.inputBorderColor())
}

func (m *model) renderFooter() string {
	if suggestions := m.visibleSuggestions(); len(suggestions) > 0 {
		current := m.input.CurrentSuggestion()
		parts := make([]string, 0, len(suggestions))
		for _, s := range suggestions {
			if s == current {
				parts = append(parts, focusStyle.Render(strings.TrimSpace(s)))
			} else {
				parts = append(parts, mutedStyle.Render(strings.TrimSpace(s)))
			}
		}
		line := keyStyle.Render("Tab") + dimStyle.Render(" completar · ") +
			keyStyle.Render("↑/↓") + dimStyle.Render(" elegir  ") +
			strings.Join(parts, dimStyle.Render("  "))
		return fit(line, m.width)
	}

	var hints [][2]string
	switch {
	case m.view != viewChat:
		hints = [][2]string{{"Esc", "volver al chat"}, {"PgUp/PgDn", "desplazar"}, {"Alt+1/2/3", "vistas"}, {"Ctrl+C", "salir"}}
	case m.focus == focusPeers:
		hints = [][2]string{{"↑/↓", "elegir peer"}, {"Enter", "abrir DM"}, {"Tab", "foco"}, {"Esc", "volver"}, {"Ctrl+C", "salir"}}
	case m.dmRecipientID != "":
		hints = [][2]string{{"Enter", "enviar DM"}, {"Esc", "chat global"}, {"Tab", "foco"}, {"PgUp/PgDn", "historial"}, {"Alt+1/2/3", "vistas"}, {"Ctrl+C", "salir"}}
	default:
		hints = [][2]string{{"Enter", "enviar"}, {"/", "comandos"}, {"Tab", "foco"}, {"↑/↓", "peers"}, {"PgUp/PgDn", "historial"}, {"Alt+1/2/3", "vistas"}, {"Ctrl+C", "salir"}}
	}
	parts := make([]string, 0, len(hints))
	for _, h := range hints {
		parts = append(parts, keyStyle.Render(h[0])+" "+dimStyle.Render(h[1]))
	}
	return fit(strings.Join(parts, dimStyle.Render("  ·  ")), m.width)
}
