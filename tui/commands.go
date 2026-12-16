package tui

import (
	"fmt"
	"net"
	"strings"

	"p2p-chat/node"

	tea "charm.land/bubbletea/v2"
)

// baseCommands es la lista de comandos que se ofrece al autocompletar.
// El espacio final indica que el comando espera argumentos.
var baseCommands = []string{
	"/connect ",
	"/peers",
	"/msg ",
	"/broadcast ",
	"/nick ",
	"/sound ",
	"/history",
	"/graph",
	"/help",
	"/exit",
}

var soundSuggestions = []string{"/sound all", "/sound dm", "/sound off", "/sound status"}

func (m *model) submit() tea.Cmd {
	line := strings.TrimSpace(m.input.Value())
	m.input.Reset()
	if line == "" {
		return nil
	}

	if !strings.HasPrefix(line, "/") {
		if m.dmRecipientID != "" {
			m.sendDirect(m.dmRecipientID, line)
		} else {
			m.sendBroadcast(line)
		}
		return nil
	}

	command, args := splitFirst(line)
	switch command {
	case "/exit":
		return tea.Quit
	case "/help":
		m.setView(viewHelp)
	case "/graph":
		m.setView(viewGraph)
	case "/connect":
		fields := strings.Fields(args)
		if len(fields) != 1 {
			m.addSystemRecord("Uso: /connect ip:port")
			return nil
		}
		host, port, err := net.SplitHostPort(fields[0])
		if err != nil {
			m.addSystemRecord("Formato inválido: usá /connect ip:port")
			return nil
		}
		if port == m.node.Port && (host == "127.0.0.1" || host == "localhost" || host == "::1") {
			m.addSystemRecord("No podés conectarte a tu propio puerto.")
			return nil
		}
		m.addSystemRecord(fmt.Sprintf("Conectando a %s…", fields[0]))
		return connectCmd(m.node, fields[0])
	case "/msg":
		target, text := splitFirst(args)
		if target == "" || text == "" {
			m.addSystemRecord("Uso: /msg <id|nick> <mensaje>")
			return nil
		}
		id, ok := m.resolvePeer(target)
		if !ok {
			m.addSystemRecord("Peer no encontrado: " + target)
			return nil
		}
		if peer, known := m.peerByID(id); known {
			m.openDirect(peer)
		}
		m.sendDirect(id, text)
	case "/broadcast":
		if args == "" {
			m.addSystemRecord("Uso: /broadcast <mensaje>")
			return nil
		}
		m.sendBroadcast(args)
	case "/nick":
		if args == "" {
			m.addSystemRecord("Uso: /nick <nuevoNick>")
			return nil
		}
		m.node.UpdateNick(args)
	case "/peers":
		peers := m.node.ListPeers()
		if len(peers) == 0 {
			m.addSystemRecord("No hay peers conocidos.")
		} else {
			m.addSystemRecord("Peers conocidos:\n" + strings.Join(peers, "\n"))
		}
	case "/history":
		m.setView(viewChat)
		m.history.GotoBottom()
	case "/sound":
		switch strings.ToLower(args) {
		case "all", "on":
			m.soundMode = soundAll
			m.addSystemRecord("Aviso sonoro activado para todos los mensajes entrantes.")
		case "dm":
			m.soundMode = soundDirect
			m.addSystemRecord("Aviso sonoro activado solo para mensajes directos.")
		case "off":
			m.soundMode = soundOff
			m.addSystemRecord("Aviso sonoro desactivado.")
		case "status":
			status := "desactivado"
			switch m.soundMode {
			case soundDirect:
				status = "solo mensajes directos"
			case soundAll:
				status = "todos los mensajes entrantes"
			}
			m.addSystemRecord("Aviso sonoro " + status + ".")
		default:
			m.addSystemRecord("Uso: /sound all|dm|off|status")
		}
	default:
		m.addSystemRecord("Comando desconocido: " + command + " (usá /help).")
	}
	return nil
}

// resolvePeer acepta un shortID/ID o un nick (sin distinguir mayúsculas).
func (m *model) resolvePeer(target string) (string, bool) {
	for _, p := range m.peers {
		if strings.EqualFold(p.Nick, target) {
			return p.ID, true
		}
	}
	return m.node.ResolveShortID(target)
}

func (m *model) sendBroadcast(text string) {
	msg := m.node.CreateChatMessage(text)
	m.node.RecordHistory(msg)
	m.node.Broadcast(msg, "")
	record, err := m.recordFromMessage(msg)
	if err != nil {
		m.addSystemRecord(fmt.Sprintf("No se pudo mostrar el mensaje: %v", err))
		return
	}
	m.addRecord(record)
}

func (m *model) sendDirect(id, text string) {
	msg := m.node.CreateChatMessage(text)
	msg.ToID = &id
	m.node.RecordHistory(msg)
	m.node.SendTo(id, msg)
	record, err := m.recordFromMessage(msg)
	if err != nil {
		m.addSystemRecord(fmt.Sprintf("No se pudo mostrar el mensaje: %v", err))
		return
	}
	m.addRecord(record)
}

// updateSuggestions recalcula las sugerencias del input: comandos primero (así
// la primera coincidencia de "/m" es "/msg "), luego destinos de /msg y /sound.
func (m *model) updateSuggestions() {
	suggestions := append([]string{}, baseCommands...)
	for _, p := range m.peers {
		suggestions = append(suggestions, "/msg "+p.Nick+" ", "/msg "+shortID(p.ID)+" ")
	}
	suggestions = append(suggestions, soundSuggestions...)
	m.input.SetSuggestions(suggestions)
}

// visibleSuggestions devuelve hasta 5 coincidencias para mostrar en el footer.
// Mientras se escribe el comando (sin espacio) solo se listan comandos.
func (m *model) visibleSuggestions() []string {
	value := m.input.Value()
	if !strings.HasPrefix(value, "/") {
		return nil
	}
	matches := m.input.MatchedSuggestions()
	out := make([]string, 0, 5)
	for _, s := range matches {
		if s == value {
			continue
		}
		if !strings.Contains(value, " ") && strings.Contains(strings.TrimSpace(s), " ") {
			continue
		}
		out = append(out, s)
		if len(out) == 5 {
			break
		}
	}
	return out
}

// canAcceptSuggestion indica si Tab debe completar en lugar de cambiar el foco.
func (m *model) canAcceptSuggestion() bool {
	value := m.input.Value()
	if !strings.HasPrefix(value, "/") {
		return false
	}
	current := m.input.CurrentSuggestion()
	return current != "" && current != value
}

func splitFirst(value string) (string, string) {
	value = strings.TrimSpace(value)
	index := strings.IndexAny(value, " \t")
	if index < 0 {
		return value, ""
	}
	return value[:index], strings.TrimSpace(value[index:])
}

func shortID(id string) string {
	if len(id) > 6 {
		return id[:6]
	}
	return id
}

func connectCmd(n *node.Node, address string) tea.Cmd {
	return func() tea.Msg {
		return connectResultMsg{address: address, err: n.Connect(address)}
	}
}
