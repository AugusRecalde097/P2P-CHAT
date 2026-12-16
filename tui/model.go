package tui

import (
	"fmt"
	"image/color"
	"os"

	"p2p-chat/node"
	"p2p-chat/protocol"

	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

type soundMode int

const (
	soundOff soundMode = iota
	soundDirect
	soundAll
)

type focusArea int

const (
	focusChat focusArea = iota
	focusPeers
)

type viewKind int

const (
	viewChat viewKind = iota
	viewGraph
	viewHelp
)

type inputMode int

const (
	inputGlobal inputMode = iota
	inputSecure           // DM directo con clave AES-GCM
	inputPlain            // DM directo todavía sin clave de sesión
	inputRouted           // DM indirecto, cifrado salto a salto
)

// Options configura datos de presentación que no vienen del nodo.
type Options struct {
	Mode string // "dev" o "prod"; vacío oculta el badge
}

type model struct {
	node    *node.Node
	opts    Options
	input   textinput.Model
	history viewport.Model
	aux     viewport.Model // contenido de las vistas Red y Ayuda

	records []chatRecord
	peers   []node.PeerInfo
	unread  map[string]int

	selectedPeerID  string
	dmRecipientID   string
	dmRecipientNick string

	focus     focusArea
	view      viewKind
	width     int
	height    int
	soundMode soundMode
	bell      func() error
}

type eventMsg struct {
	event node.Event
}

type eventStreamClosedMsg struct{}

type connectResultMsg struct {
	address string
	err     error
}

func Run(n *node.Node, opts Options) error {
	m, err := newModel(n, opts)
	if err != nil {
		return err
	}
	_, err = tea.NewProgram(m).Run()
	return err
}

func newModel(n *node.Node, opts Options) (*model, error) {
	m := &model{
		node:      n,
		opts:      opts,
		input:     textinput.New(),
		history:   viewport.New(),
		aux:       viewport.New(),
		unread:    make(map[string]int),
		width:     100,
		height:    30,
		soundMode: soundAll,
		bell: func() error {
			_, err := os.Stdout.Write([]byte("\a"))
			return err
		},
	}
	m.input.CharLimit = 2000
	m.input.ShowSuggestions = true
	m.history.SoftWrap = true
	m.aux.SoftWrap = true
	m.setPeers(n.ListPeersConnect())
	m.updateSuggestions()
	for _, msg := range n.History() {
		record, err := m.recordFromMessage(msg)
		if err != nil {
			return nil, fmt.Errorf("cargar historial: %w", err)
		}
		m.records = append(m.records, record)
	}
	m.resize(m.width, m.height)
	m.refreshHistory(true)
	return m, nil
}

func (m *model) Init() tea.Cmd {
	return tea.Batch(m.input.Focus(), waitForEvent(m.node.Events))
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.resize(msg.Width, msg.Height)
		return m, nil

	case eventMsg:
		m.handleEvent(msg.event)
		return m, waitForEvent(m.node.Events)

	case eventStreamClosedMsg:
		m.addSystemRecord("El flujo de eventos del nodo se cerró.")
		return m, nil

	case connectResultMsg:
		if msg.err != nil {
			m.addSystemRecord(fmt.Sprintf("Error al conectar a %s: %v", msg.address, msg.err))
		} else {
			m.addSystemRecord(fmt.Sprintf("Conexión iniciada con %s.", msg.address))
		}
		m.refreshPeers()
		return m, nil

	case tea.KeyPressMsg:
		if handled, cmd := m.handleKey(msg); handled {
			return m, cmd
		}
	}

	var cmd tea.Cmd
	previousInput := m.input.Value()
	m.input, cmd = m.input.Update(msg)
	if m.input.Value() != previousInput {
		m.selectedPeerID = ""
		m.focus = focusChat
	}
	return m, cmd
}

// handleKey resuelve los atajos globales; devuelve false si la tecla debe
// llegar al input.
func (m *model) handleKey(msg tea.KeyPressMsg) (bool, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c":
		return true, tea.Quit
	case "alt+1":
		m.setView(viewChat)
		return true, nil
	case "alt+2":
		m.setView(viewGraph)
		return true, nil
	case "alt+3":
		m.setView(viewHelp)
		return true, nil
	case "tab":
		if m.canAcceptSuggestion() {
			return false, nil
		}
		m.toggleFocus()
		return true, nil
	case "shift+tab":
		m.toggleFocus()
		return true, nil
	case "enter":
		if m.focus == focusPeers && m.selectedPeerID != "" && m.input.Value() == "" {
			m.activateDirectPeer()
			return true, nil
		}
		return true, m.submit()
	case "esc":
		m.handleEscape()
		return true, nil
	case "up", "down":
		if m.input.Value() != "" {
			return false, nil // recorre sugerencias
		}
		delta := 1
		if msg.String() == "up" {
			delta = -1
		}
		if m.sidebarVisible() && len(m.peers) > 0 && (m.focus == focusPeers || m.view == viewChat) {
			m.focus = focusPeers
			m.movePeerSelection(delta)
			return true, nil
		}
		vp := m.activeViewport()
		if delta < 0 {
			vp.ScrollUp(1)
		} else {
			vp.ScrollDown(1)
		}
		return true, nil
	case "pgup":
		m.activeViewport().PageUp()
		return true, nil
	case "pgdown":
		m.activeViewport().PageDown()
		return true, nil
	}
	return false, nil
}

func (m *model) activeViewport() *viewport.Model {
	if m.view == viewChat {
		return &m.history
	}
	return &m.aux
}

func (m *model) toggleFocus() {
	if m.focus == focusPeers || !m.sidebarVisible() || len(m.peers) == 0 {
		m.focus = focusChat
		m.selectedPeerID = ""
		return
	}
	m.focus = focusPeers
	if m.selectedPeerID == "" {
		if _, ok := m.peerByID(m.dmRecipientID); ok {
			m.selectedPeerID = m.dmRecipientID
		} else {
			m.selectedPeerID = m.peers[0].ID
		}
	}
}

func (m *model) handleEscape() {
	switch {
	case m.view != viewChat:
		m.setView(viewChat)
	case m.focus == focusPeers:
		m.focus = focusChat
		m.selectedPeerID = ""
	default:
		m.leaveDirectMode()
	}
}

func (m *model) handleEvent(event node.Event) {
	switch event.Type {
	case "chat":
		msg, ok := event.Data.(protocol.Message)
		if !ok {
			m.addSystemRecord("Se recibió un evento de chat inválido.")
			return
		}
		record, err := m.recordFromMessage(msg)
		if err != nil {
			m.addSystemRecord(fmt.Sprintf("No se pudo leer un mensaje recibido: %v", err))
			return
		}
		m.addRecord(record)
		if record.kind == directRecord && !record.outgoing &&
			(m.view != viewChat || m.dmRecipientID != record.peerID) {
			m.unread[record.peerID]++
		}
		shouldRing := m.soundMode == soundAll ||
			(m.soundMode == soundDirect && record.kind == directRecord)
		if shouldRing && msg.FromID != m.node.ID {
			if err := m.bell(); err != nil {
				m.addSystemRecord(fmt.Sprintf("No se pudo emitir el aviso sonoro: %v", err))
			}
		}
	case "ack":
		id, ok := event.Data.(string)
		if !ok {
			m.addSystemRecord("Se recibió una confirmación de entrega inválida.")
			return
		}
		for i := range m.records {
			if m.records[i].id == id {
				m.records[i].delivered = true
			}
		}
		m.refreshHistory(m.history.AtBottom())
	case "system":
		message, ok := event.Data.(string)
		if !ok {
			m.addSystemRecord("Se recibió un evento de sistema inválido.")
			return
		}
		m.addSystemRecord(message)
		m.refreshPeers()
	case "peers":
		m.refreshPeers()
	}
}

func (m *model) resize(width, height int) {
	m.width = width
	m.height = height
	if width < 1 || height < 1 {
		return
	}
	l := computeLayout(width, height)
	innerW, innerH := panelInner(l.mainWidth, l.bodyHeight)
	m.history.SetWidth(innerW)
	m.history.SetHeight(innerH)
	m.aux.SetWidth(innerW)
	m.aux.SetHeight(innerH)
	m.applyInputMode()
	m.refreshHistory(m.history.AtBottom())
}

// currentInputMode determina cómo se va a enviar lo que se escriba.
func (m *model) currentInputMode() (inputMode, node.PeerInfo) {
	peer, ok := m.peerByID(m.dmRecipientID)
	switch {
	case m.dmRecipientID == "" || !ok:
		return inputGlobal, peer
	case !peer.Connected:
		return inputRouted, peer
	case peer.Encrypted:
		return inputSecure, peer
	default:
		return inputPlain, peer
	}
}

func (m *model) inputBorderColor() color.Color {
	mode, _ := m.currentInputMode()
	switch mode {
	case inputSecure:
		return colorSecure
	case inputRouted, inputPlain:
		return colorRouted
	}
	if m.focus == focusChat {
		return colorFocus
	}
	return colorBorder
}

// applyInputMode ajusta prompt, placeholder, color y ancho del input según el
// destino actual (global, DM cifrado o DM enrutado).
func (m *model) applyInputMode() {
	mode, peer := m.currentInputMode()
	innerW := max(1, m.width-4)

	var full, short, placeholder string
	var promptColor color.Color
	switch mode {
	case inputSecure:
		full = fmt.Sprintf("[DM -> %s (%s)] 🔒 AES-GCM › ", peer.Nick, shortID(peer.ID))
		short = "DM " + peer.Nick + " 🔒 › "
		placeholder = "Mensaje privado para " + peer.Nick + "…"
		promptColor = colorSecure
	case inputPlain:
		full = fmt.Sprintf("[DM -> %s (%s)] ⚠ sin clave › ", peer.Nick, shortID(peer.ID))
		short = "DM " + peer.Nick + " ⚠ › "
		placeholder = "Mensaje privado (sin cifrar todavía) para " + peer.Nick + "…"
		promptColor = colorRouted
	case inputRouted:
		via := peer.NextHopNick
		if via == "" {
			via = "?"
		}
		full = fmt.Sprintf("[DM -> %s vía %s] ↗ Salto a salto (%s) › ", peer.Nick, via, hopsLong(peer))
		short = "DM " + peer.Nick + " ↗ › "
		placeholder = "Mensaje enrutado para " + peer.Nick + " (no es E2EE)…"
		promptColor = colorRouted
	default:
		full = "> [GLOBAL] "
		short = "> "
		placeholder = "Escribí un mensaje para todos o / para comandos…"
		promptColor = colorFocus
	}

	prompt := full
	if lipgloss.Width(full) > innerW*2/3 {
		prompt = short
	}
	m.input.Prompt = prompt
	m.input.Placeholder = placeholder

	styles := textinput.DefaultDarkStyles()
	promptStyle := lipgloss.NewStyle().Bold(true).Foreground(promptColor)
	styles.Focused.Prompt = promptStyle
	styles.Blurred.Prompt = promptStyle
	styles.Focused.Placeholder = dimStyle
	styles.Focused.Suggestion = dimStyle
	m.input.SetStyles(styles)
	m.input.SetWidth(max(1, innerW-lipgloss.Width(prompt)-1))
}

func (m *model) View() tea.View {
	if m.width <= 0 || m.height <= 0 {
		return tea.NewView("Iniciando P2P Chat…")
	}
	if m.width < minWidth || m.height < minHeight {
		view := tea.NewView(lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center,
			mutedStyle.Render("Agrandá la terminal para usar P2P Chat.")))
		view.AltScreen = true
		return view
	}

	l := computeLayout(m.width, m.height)
	content := lipgloss.JoinVertical(lipgloss.Left,
		m.renderHeader(),
		m.renderBody(l),
		m.renderInput(l),
		m.renderFooter(),
	)
	view := tea.NewView(content)
	view.AltScreen = true
	view.WindowTitle = "P2P Chat"
	if cursor := m.input.Cursor(); cursor != nil {
		cursor.Position.X += 2 // borde + padding
		cursor.Position.Y += headerHeight + l.bodyHeight + 1
		view.Cursor = cursor
	}
	return view
}

func waitForEvent(events <-chan node.Event) tea.Cmd {
	return func() tea.Msg {
		event, ok := <-events
		if !ok {
			return eventStreamClosedMsg{}
		}
		return eventMsg{event: event}
	}
}
