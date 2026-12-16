package tui

import (
	"encoding/json"
	"strings"
	"time"

	"p2p-chat/protocol"

	"charm.land/lipgloss/v2"
)

type recordKind int

const (
	normalRecord recordKind = iota
	directRecord
	systemRecord
)

type chatRecord struct {
	id        string
	kind      recordKind
	time      time.Time
	fromID    string
	sender    string // nick visible del emisor ("Tú" si es propio)
	peerID    string // contraparte de un DM
	peerNick  string
	outgoing  bool
	text      string
	delivered bool
}

func (m *model) recordFromMessage(msg protocol.Message) (chatRecord, error) {
	var payload protocol.ChatPayload
	if err := json.Unmarshal(msg.Payload, &payload); err != nil {
		return chatRecord{}, err
	}

	record := chatRecord{
		id:       msg.ID,
		kind:     normalRecord,
		time:     time.Unix(msg.Timestamp, 0),
		fromID:   msg.FromID,
		sender:   msg.FromNick,
		outgoing: msg.FromID == m.node.ID,
		text:     payload.Message,
	}
	if record.outgoing {
		record.sender = "Tú"
	}
	if msg.ToID != nil {
		record.kind = directRecord
		if record.outgoing {
			record.peerID = *msg.ToID
			record.peerNick = m.peerName(*msg.ToID)
		} else {
			record.peerID = msg.FromID
			record.peerNick = msg.FromNick
		}
	}
	return record, nil
}

func (m *model) addRecord(record chatRecord) {
	atBottom := m.history.AtBottom()
	m.records = append(m.records, record)
	m.refreshHistory(atBottom)
}

func (m *model) addSystemRecord(text string) {
	m.addRecord(chatRecord{
		kind: systemRecord,
		time: time.Now(),
		text: text,
	})
}

// visibleRecords filtra los registros según la conversación activa: el chat
// global muestra mensajes globales; un DM solo los de ese peer. Los avisos del
// sistema aparecen siempre.
func (m *model) visibleRecords() []chatRecord {
	visible := make([]chatRecord, 0, len(m.records))
	for _, r := range m.records {
		switch r.kind {
		case systemRecord:
			visible = append(visible, r)
		case directRecord:
			if m.dmRecipientID != "" && r.peerID == m.dmRecipientID {
				visible = append(visible, r)
			}
		default:
			if m.dmRecipientID == "" {
				visible = append(visible, r)
			}
		}
	}
	return visible
}

func (m *model) refreshHistory(goToBottom bool) {
	records := m.visibleRecords()
	lines := make([]string, 0, len(records))
	for _, record := range records {
		lines = append(lines, formatRecord(record))
	}
	if len(lines) == 0 && m.dmRecipientID != "" {
		lines = append(lines, systemStyle.Render("Todavía no hay mensajes con "+m.dmRecipientNick+"."))
	}
	m.history.SetContent(strings.Join(lines, "\n"))
	if goToBottom {
		m.history.GotoBottom()
	}
}

func formatRecord(record chatRecord) string {
	timestamp := dimStyle.Render(record.time.Format("15:04")) + " "
	switch record.kind {
	case systemRecord:
		text := strings.ReplaceAll(record.text, "\n", "\n      ")
		return timestamp + systemStyle.Render("· "+text)
	case directRecord:
		var line string
		if record.outgoing {
			line = timestamp + ownNickStyle.Render("Tú") + dimStyle.Render(" → ") +
				nickStyle(record.peerID).Render(record.peerNick) + dimStyle.Render(": ") + textStyle.Render(record.text)
			if record.delivered {
				line += " " + secureStyle.Render("✓")
			} else {
				line += " " + dimStyle.Render("⏳")
			}
		} else {
			line = timestamp + nickStyle(record.fromID).Render(record.sender) + dimStyle.Render(" → tú: ") +
				textStyle.Render(record.text)
		}
		return line
	default:
		sender := nickStyle(record.fromID).Render(record.sender)
		if record.outgoing {
			sender = ownNickStyle.Render(record.sender)
		}
		return timestamp + sender + dimStyle.Render(": ") + textStyle.Render(record.text)
	}
}

func (m *model) isEmptyState() bool {
	return len(m.records) == 0 && len(m.peers) == 0 && m.dmRecipientID == ""
}

func (m *model) renderOnboarding(w, h int) string {
	tip := func(cmd, desc string) string {
		return keyStyle.Render(fit(cmd, 18)) + dimStyle.Render(desc)
	}
	block := lipgloss.JoinVertical(lipgloss.Left,
		brandStyle.Render("Bienvenido a P2P CHAT"),
		"",
		mutedStyle.Render("Tu nodo  ")+nickStyle(m.node.ID).Render(m.node.CurrentNick()),
		mutedStyle.Render("ID       ")+textStyle.Render(shortID(m.node.ID))+dimStyle.Render("  "+m.node.ID),
		mutedStyle.Render("Puerto   ")+textStyle.Render(":"+m.node.Port),
		"",
		tip("/connect ip:port", "conectarte a otro nodo"),
		tip("/nick nombre", "cambiar tu nombre"),
		tip("/help", "ver todos los comandos"),
	)
	return lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, block)
}
