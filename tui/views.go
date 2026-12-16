package tui

import (
	"strings"

	"p2p-chat/ui"
)

// setView cambia el contenido del panel principal sin tocar el historial.
func (m *model) setView(v viewKind) {
	m.view = v
	switch v {
	case viewGraph:
		m.aux.SetContent(m.graphContent())
		m.aux.GotoTop()
	case viewHelp:
		m.aux.SetContent(helpContent())
		m.aux.GotoTop()
	case viewChat:
		if m.dmRecipientID != "" {
			delete(m.unread, m.dmRecipientID)
		}
		m.refreshHistory(true)
	}
}

func (m *model) graphContent() string {
	infos := make([]ui.PeerInfo, 0, len(m.peers))
	for _, p := range m.peers {
		infos = append(infos, ui.PeerInfo{Nick: p.Nick, Connected: p.Connected, Known: p.Known})
	}

	var b strings.Builder
	b.WriteString(mutedStyle.Render(ui.RenderNetwork(m.node.CurrentNick(), infos)))
	b.WriteString("\n\n")
	b.WriteString(sectionStyle.Render("RUTAS"))
	b.WriteString("\n")
	if len(m.peers) == 0 {
		b.WriteString(dimStyle.Render("Sin rutas conocidas. Usá /connect ip:port."))
		return b.String()
	}
	for _, p := range m.peers {
		name := nickStyle(p.ID).Render(p.Nick) + " " + dimStyle.Render(shortID(p.ID))
		if p.Connected {
			security := routedStyle.Render("sin clave de sesión")
			if p.Encrypted {
				security = secureStyle.Render("🔒 AES-GCM")
			}
			b.WriteString(secureStyle.Render("●") + " " + name + dimStyle.Render(" · directo · ") + security + "\n")
			continue
		}
		via := p.NextHopNick
		if via == "" {
			via = "?"
		}
		b.WriteString(routedStyle.Render("↗") + " " + name + dimStyle.Render(" · vía ") + textStyle.Render(via) +
			dimStyle.Render(" · "+hopsLong(p)+" · ") + routedStyle.Render("cifrado salto a salto") + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

func helpContent() string {
	row := func(cmd, desc string) string {
		return keyStyle.Render(fit(cmd, 26)) + mutedStyle.Render(desc)
	}
	lines := []string{
		sectionStyle.Render("COMANDOS"),
		row("/connect ip:port", "Conectarse a otro nodo"),
		row("/peers", "Listar peers conocidos con su estado"),
		row("/msg <id|nick> <texto>", "Abrir DM y enviar un mensaje privado"),
		row("/broadcast <texto>", "Enviar a todos (igual que escribir en Global)"),
		row("/nick <nombre>", "Cambiar tu nick"),
		row("/sound all|dm|off|status", "Avisos sonoros de mensajes entrantes"),
		row("/history", "Volver al chat y saltar al final"),
		row("/graph", "Ver la red y las rutas"),
		row("/help", "Esta ayuda"),
		row("/exit", "Salir"),
		"",
		sectionStyle.Render("TECLAS"),
		row("Tab", "Autocompletar comando / alternar foco"),
		row("↑ / ↓", "Elegir peer (input vacío) o sugerencia"),
		row("Enter", "Enviar · abrir DM con el peer elegido"),
		row("Esc", "Volver al chat · salir del DM"),
		row("PgUp / PgDn", "Desplazar historial o vista"),
		row("Alt+1 / Alt+2 / Alt+3", "Chat · Red · Ayuda"),
		row("Ctrl+C", "Salir"),
		"",
		sectionStyle.Render("SEGURIDAD"),
		secureStyle.Render("🔒 AES-GCM") + mutedStyle.Render("      DM a un peer directo con clave de sesión."),
		routedStyle.Render("↗ Salto a salto") + mutedStyle.Render(" DM enrutado: cada tramo va cifrado, pero los"),
		mutedStyle.Render("                nodos intermedios lo ven en claro (no es E2EE)."),
	}
	return strings.Join(lines, "\n")
}
