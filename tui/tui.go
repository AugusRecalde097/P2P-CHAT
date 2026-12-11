package tui

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"strings"
	"time"

	"p2p-chat/node"
	"p2p-chat/protocol"
	"p2p-chat/ui"

	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

type recordKind int

const (
	normalRecord recordKind = iota
	directRecord
	systemRecord
)

type soundMode int

const (
	soundOff soundMode = iota
	soundDirect
	soundAll
)

type chatRecord struct {
	id        string
	kind      recordKind
	time      time.Time
	sender    string
	text      string
	delivered bool
}

type model struct {
	node            *node.Node
	input           textinput.Model
	history         viewport.Model
	records         []chatRecord
	peers           []node.PeerInfo
	selectedPeerID  string
	dmRecipientID   string
	dmRecipientNick string
	width           int
	height          int
	soundMode       soundMode
	bell            func() error
}

type eventMsg struct {
	event node.Event
}

type eventStreamClosedMsg struct{}

type connectResultMsg struct {
	address string
	err     error
}

var (
	headerStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#7DD3FC")).
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("#334155")).
			Padding(0, 1)
	panelStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("#334155")).
			Padding(0, 1)
	titleStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#7DD3FC"))
	timeStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#94A3B8"))
	directStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#C4B5FD"))
	systemStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#FBBF24"))
	peerStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#86EFAC"))
	helpStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#94A3B8"))
)

func Run(n *node.Node) error {
	m, err := newModel(n)
	if err != nil {
		return err
	}

	_, err = tea.NewProgram(m).Run()
	return err
}

func newModel(n *node.Node) (*model, error) {
	m := &model{
		node:      n,
		input:     textinput.New(),
		history:   viewport.New(),
		peers:     n.ListPeersConnect(),
		width:     100,
		height:    30,
		soundMode: soundAll,
		bell: func() error {
			_, err := os.Stdout.Write([]byte("\a"))
			return err
		},
	}
	m.input.Prompt = "> "
	m.input.Placeholder = "Escribe un mensaje…"
	m.input.CharLimit = 2000
	m.input.SetWidth(80)
	m.history.SoftWrap = true
	for _, msg := range n.History() {
		record, err := m.recordFromMessage(msg)
		if err != nil {
			return nil, fmt.Errorf("cargar historial: %w", err)
		}
		m.records = append(m.records, record)
	}
	m.refreshHistory(true)
	m.resize(m.width, m.height)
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
		switch msg.String() {
		case "ctrl+c":
			return m, tea.Quit
		case "enter":
			if m.selectedPeerID != "" && m.input.Value() == "" {
				m.activateDirectPeer()
				return m, nil
			}
			return m, m.submit()
		case "esc":
			m.leaveDirectMode()
			return m, nil
		case "up":
			if m.width >= 88 && m.input.Value() == "" {
				m.movePeerSelection(-1)
				return m, nil
			}
		case "down":
			if m.width >= 88 && m.input.Value() == "" {
				m.movePeerSelection(1)
				return m, nil
			}
		case "pgup":
			m.history.PageUp()
			return m, nil
		case "pgdown":
			m.history.PageDown()
			return m, nil
		}
	}

	var cmd tea.Cmd
	previousInput := m.input.Value()
	m.input, cmd = m.input.Update(msg)
	if m.input.Value() != previousInput {
		m.selectedPeerID = ""
	}
	return m, cmd
}

func (m *model) View() tea.View {
	if m.width <= 0 || m.height <= 0 {
		return tea.NewView("Iniciando P2P Chat…")
	}
	if m.height < 12 || m.width < 48 {
		view := tea.NewView("Aumenta el tamaño de la terminal para usar P2P Chat.")
		view.AltScreen = true
		return view
	}

	header := fmt.Sprintf(
		"P2P CHAT  │ %s · ID %s │ escuchando :%s",
		m.node.Nick,
		shortID(m.node.ID),
		m.node.Port,
	)
	headerView := headerStyle.Width(m.width - 2).Render(header)

	panelHeight := m.height - 7
	if panelHeight < 3 {
		panelHeight = 3
	}
	sidebarWidth := 0
	if m.width >= 88 {
		sidebarWidth = 25
	}
	conversationWidth := m.width
	if sidebarWidth > 0 {
		conversationWidth -= sidebarWidth + 1
	}

	conversationTitle := titleStyle.Render("CONVERSACIÓN")
	conversation := panelStyle.
		Width(conversationWidth - 4).
		Height(panelHeight - 2).
		Render(lipgloss.JoinVertical(lipgloss.Left, conversationTitle, m.history.View()))

	body := conversation
	if sidebarWidth > 0 {
		sidebar := panelStyle.
			Width(sidebarWidth - 4).
			Height(panelHeight - 2).
			Render(lipgloss.JoinVertical(lipgloss.Left, titleStyle.Render(fmt.Sprintf("CONECTADOS (%d)", len(m.peers))), m.renderPeers()))
		body = lipgloss.JoinHorizontal(lipgloss.Top, conversation, " ", sidebar)
	}

	input := panelStyle.Width(m.width - 2).Render(m.input.View())
	helpText := "Enter: global · /msg ID texto: directo · PgUp/PgDn: historial · /help · Ctrl+C: salir"
	if sidebarWidth > 0 {
		helpText = "↑/↓ peers · Enter: elegir/enviar · Esc: chat global · PgUp/PgDn: historial"
	}
	help := helpStyle.Width(m.width - 2).Render(helpText)
	content := lipgloss.JoinVertical(lipgloss.Left, headerView, body, input, help)
	view := tea.NewView(content)
	view.AltScreen = true
	view.WindowTitle = "P2P Chat"
	if cursor := m.input.Cursor(); cursor != nil {
		cursor.Position.X += 2
		cursor.Position.Y += lipgloss.Height(headerView) + lipgloss.Height(body) + 1
		view.Cursor = cursor
	}
	return view
}

func (m *model) resize(width, height int) {
	m.width = width
	m.height = height
	if width < 1 {
		return
	}

	m.input.SetWidth(width - 8)
	sidebarWidth := 0
	if width >= 88 {
		sidebarWidth = 25
	}
	conversationWidth := width - sidebarWidth
	panelHeight := height - 7
	if panelHeight < 1 {
		panelHeight = 1
	}
	m.history.SetWidth(max(1, conversationWidth-8))
	m.history.SetHeight(max(1, panelHeight-4))
}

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
		m.addSystemRecord("Comandos:\n/connect ip:port\n/peers\n/msg ID texto\n/broadcast texto\n/nick nombre\n/sound all|dm|off|status\n/history\n/graph\n/exit\n\nEn la lista: ↑/↓ selecciona, Enter activa DM y Esc vuelve al chat global.")
	case "/connect":
		fields := strings.Fields(args)
		if len(fields) != 1 {
			m.addSystemRecord("Uso: /connect ip:port")
			return nil
		}
		host, port, err := net.SplitHostPort(fields[0])
		if err != nil {
			m.addSystemRecord("Formato inválido: usa /connect ip:port")
			return nil
		}
		if port == m.node.Port && (host == "127.0.0.1" || host == "localhost" || host == "::1") {
			m.addSystemRecord("No puedes conectarte a tu propio puerto.")
			return nil
		}
		m.addSystemRecord(fmt.Sprintf("Conectando a %s…", fields[0]))
		return connectCmd(m.node, fields[0])
	case "/msg":
		target, text := splitFirst(args)
		if target == "" || text == "" {
			m.addSystemRecord("Uso: /msg <id> <mensaje>")
			return nil
		}
		id, ok := m.node.ResolveShortID(target)
		if !ok {
			m.addSystemRecord("Peer no encontrado.")
			return nil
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
	case "/graph":
		peerInfos := make([]ui.PeerInfo, 0, len(m.peers))
		for _, p := range m.peers {
			peerInfos = append(peerInfos, ui.PeerInfo{
				Nick:      p.Nick,
				Connected: p.Connected,
				Known:     p.Known,
			})
		}
		m.addSystemRecord(ui.RenderNetwork(m.node.Nick, peerInfos))
	default:
		m.addSystemRecord("Comando desconocido: " + command + " (usa /help).")
	}
	return nil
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
		m.refreshHistory(false)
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

func (m *model) movePeerSelection(delta int) {
	if len(m.peers) == 0 {
		return
	}

	currentID := m.selectedPeerID
	if currentID == "" {
		currentID = m.dmRecipientID
	}
	currentIndex := -1
	for i, peer := range m.peers {
		if peer.ID == currentID {
			currentIndex = i
			break
		}
	}

	nextIndex := 0
	if currentIndex < 0 {
		if delta < 0 {
			nextIndex = len(m.peers) - 1
		}
	} else {
		nextIndex = (currentIndex + delta + len(m.peers)) % len(m.peers)
	}
	m.selectedPeerID = m.peers[nextIndex].ID
}

func (m *model) activateDirectPeer() {
	peer, ok := m.peerByID(m.selectedPeerID)
	if !ok {
		return
	}
	m.dmRecipientID = peer.ID
	m.dmRecipientNick = peer.Nick
	m.selectedPeerID = ""
	m.input.Prompt = "DM > "
	m.input.Placeholder = "Mensaje privado para " + peer.Nick + "…"
	m.addSystemRecord("Modo DM con " + peer.Nick + ". Esc vuelve al chat global.")
}

func (m *model) leaveDirectMode() {
	m.selectedPeerID = ""
	if m.dmRecipientID == "" {
		return
	}

	m.dmRecipientID = ""
	m.dmRecipientNick = ""
	m.input.Reset()
	m.input.Prompt = "> "
	m.input.Placeholder = "Escribe un mensaje…"
	m.addSystemRecord("Volviste al chat global.")
}

func (m *model) refreshPeers() {
	m.peers = m.node.ListPeersConnect()
	if _, ok := m.peerByID(m.selectedPeerID); !ok {
		m.selectedPeerID = ""
	}
	if m.dmRecipientID == "" {
		return
	}
	if _, ok := m.peerByID(m.dmRecipientID); ok {
		return
	}

	nick := m.dmRecipientNick
	m.dmRecipientID = ""
	m.dmRecipientNick = ""
	m.input.Reset()
	m.input.Prompt = "> "
	m.input.Placeholder = "Escribe un mensaje…"
	m.addSystemRecord(nick + " se desconectó; volviste al chat global.")
}

func (m *model) peerByID(id string) (node.PeerInfo, bool) {
	for _, peer := range m.peers {
		if peer.ID == id {
			return peer, true
		}
	}
	return node.PeerInfo{}, false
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

func (m *model) recordFromMessage(msg protocol.Message) (chatRecord, error) {
	var payload protocol.ChatPayload
	if err := json.Unmarshal(msg.Payload, &payload); err != nil {
		return chatRecord{}, err
	}

	record := chatRecord{
		id:   msg.ID,
		kind: normalRecord,
		time: time.Unix(msg.Timestamp, 0),
		text: payload.Message,
	}
	if msg.ToID != nil {
		record.kind = directRecord
		if msg.FromID == m.node.ID {
			record.sender = "Tú → " + m.peerName(*msg.ToID)
		} else {
			record.sender = msg.FromNick + " → tú"
		}
	} else {
		record.sender = msg.FromNick
		if msg.FromID == m.node.ID {
			record.sender = "Tú"
		}
	}
	return record, nil
}

func (m *model) peerName(id string) string {
	for _, peer := range m.peers {
		if peer.ID == id {
			return peer.Nick
		}
	}
	return shortID(id)
}

func (m *model) addRecord(record chatRecord) {
	atBottom := m.history.AtBottom()
	m.records = append(m.records, record)
	m.refreshHistory(atBottom)
}

func (m *model) addSystemRecord(text string) {
	m.addRecord(chatRecord{
		kind:   systemRecord,
		time:   time.Now(),
		sender: "[SISTEMA]",
		text:   text,
	})
}

func (m *model) refreshHistory(goToBottom bool) {
	lines := make([]string, 0, len(m.records))
	for _, record := range m.records {
		lines = append(lines, formatRecord(record))
	}
	m.history.SetContent(strings.Join(lines, "\n"))
	if goToBottom {
		m.history.GotoBottom()
	}
}

func (m *model) renderPeers() string {
	if len(m.peers) == 0 {
		return helpStyle.Render("Sin peers conectados")
	}

	maxVisible := max(1, m.height-14)
	highlightedID := m.selectedPeerID
	if highlightedID == "" {
		highlightedID = m.dmRecipientID
	}
	highlightedIndex := -1
	for i, peer := range m.peers {
		if peer.ID == highlightedID {
			highlightedIndex = i
			break
		}
	}

	start := 0
	if highlightedIndex >= maxVisible {
		start = highlightedIndex - maxVisible + 1
	}
	if start+maxVisible > len(m.peers) {
		start = max(0, len(m.peers)-maxVisible)
	}
	end := min(len(m.peers), start+maxVisible)
	lines := make([]string, 0, end-start+2)
	if start > 0 {
		lines = append(lines, helpStyle.Render(fmt.Sprintf("↑ %d anteriores", start)))
	}
	for _, peer := range m.peers[start:end] {
		connection := "↗"
		if peer.Connected {
			connection = "●"
		}
		marker := "  " + connection + " "
		style := peerStyle
		switch peer.ID {
case m.selectedPeerID:
			marker = "› " + connection + " "
			style = titleStyle
		case m.dmRecipientID:
			marker = "→ " + connection + " "
			style = directStyle
		}
		lines = append(lines, style.Render(marker+peer.Nick)+" "+helpStyle.Render(shortID(peer.ID)))
	}
	if end < len(m.peers) {
		lines = append(lines, helpStyle.Render(fmt.Sprintf("↓ %d siguientes", len(m.peers)-end)))
	}
	return strings.Join(lines, "\n")
}

func formatRecord(record chatRecord) string {
	timestamp := timeStyle.Render("[" + record.time.Format("15:04") + "]")
	switch record.kind {
	case systemRecord:
		return timestamp + " " + systemStyle.Render(record.sender+" "+record.text)
	case directRecord:
		line := timestamp + " " + directStyle.Render(record.sender) + ": " + record.text
		if record.delivered {
			line += " " + peerStyle.Render("✓ Entregado")
		}
		return line
	default:
		return timestamp + " " + lipgloss.NewStyle().Bold(true).Render(record.sender) + ": " + record.text
	}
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

func waitForEvent(events <-chan node.Event) tea.Cmd {
	return func() tea.Msg {
		event, ok := <-events
		if !ok {
			return eventStreamClosedMsg{}
		}
		return eventMsg{event: event}
	}
}

func connectCmd(n *node.Node, address string) tea.Cmd {
	return func() tea.Msg {
		return connectResultMsg{address: address, err: n.Connect(address)}
	}
}
