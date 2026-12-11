package tui

import (
	"strings"
	"testing"

	"p2p-chat/node"
	"p2p-chat/protocol"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

func TestIncomingChatEventAppearsInHistory(t *testing.T) {
	n := node.NewNode("local-node", "Alice")
	m, err := newModel(n)
	if err != nil {
		t.Fatalf("create model: %v", err)
	}
	bellCount := 0
	m.bell = func() error {
		bellCount++
		return nil
	}

	msg := n.CreateChatMessage("Hola desde Bob")
	msg.FromID = "remote-node"
	msg.FromNick = "Bob"
	m.handleEvent(node.Event{Type: "chat", Data: msg})

	if len(m.records) != 1 {
		t.Fatalf("expected one chat record, got %d", len(m.records))
	}
	if m.records[0].sender != "Bob" || m.records[0].text != "Hola desde Bob" {
		t.Fatalf("unexpected chat record: %+v", m.records[0])
	}
	if bellCount != 1 {
		t.Fatalf("expected one notification bell, got %d", bellCount)
	}
}

func TestSoundModesFilterIncomingMessages(t *testing.T) {
	n := node.NewNode("local-node", "Alice")
	m, err := newModel(n)
	if err != nil {
		t.Fatalf("create model: %v", err)
	}
	bellCount := 0
	m.bell = func() error {
		bellCount++
		return nil
	}

	m.input.SetValue("/sound dm")
	m.submit()
	if m.soundMode != soundDirect {
		t.Fatal("expected /sound dm to select direct-message notifications")
	}

	remoteMessage := n.CreateChatMessage("mensaje entrante")
	remoteMessage.FromID = "remote-node"
	remoteMessage.FromNick = "Bob"
	m.handleEvent(node.Event{Type: "chat", Data: remoteMessage})
	if bellCount != 0 {
		t.Fatalf("expected no notification for global messages in DM mode, got %d", bellCount)
	}

	directMessage := n.CreateChatMessage("mensaje directo")
	directMessage.FromID = "remote-node"
	directMessage.FromNick = "Bob"
	recipient := n.ID
	directMessage.ToID = &recipient
	m.handleEvent(node.Event{Type: "chat", Data: directMessage})
	if bellCount != 1 {
		t.Fatalf("expected notification for a direct message in DM mode, got %d", bellCount)
	}

	ownMessage := n.CreateChatMessage("eco propio")
	m.handleEvent(node.Event{Type: "chat", Data: ownMessage})
	if bellCount != 1 {
		t.Fatalf("expected no notification for own messages, got %d bells", bellCount)
	}

	m.input.SetValue("/sound off")
	m.submit()
	m.handleEvent(node.Event{Type: "chat", Data: directMessage})
	if m.soundMode != soundOff || bellCount != 1 {
		t.Fatalf("expected /sound off to silence notifications, mode=%d bells=%d", m.soundMode, bellCount)
	}

	m.input.SetValue("/sound all")
	m.submit()
	m.handleEvent(node.Event{Type: "chat", Data: remoteMessage})
	if m.soundMode != soundAll || bellCount != 2 {
		t.Fatalf("expected /sound all to notify for global messages, mode=%d bells=%d", m.soundMode, bellCount)
	}
}

func TestDirectMessageAcknowledgementUpdatesHistory(t *testing.T) {
	n := node.NewNode("local-node", "Alice")
	m, err := newModel(n)
	if err != nil {
		t.Fatalf("create model: %v", err)
	}

	msg := n.CreateChatMessage("Mensaje directo")
	recipient := "remote-peer-id"
	msg.ToID = &recipient
	record, err := m.recordFromMessage(msg)
	if err != nil {
		t.Fatalf("format direct message: %v", err)
	}
	m.addRecord(record)

	m.handleEvent(node.Event{Type: "ack", Data: msg.ID})

	if !m.records[0].delivered {
		t.Fatal("expected ACK to mark the direct message as delivered")
	}
	if !strings.Contains(formatRecord(m.records[0]), "Entregado") {
		t.Fatal("expected delivered marker in rendered message")
	}
}

func TestPeerSelectionActivatesDMAndEscapeReturnsToGlobalChat(t *testing.T) {
	n := node.NewNode("local-node", "Alice")
	m, err := newModel(n)
	if err != nil {
		t.Fatalf("create model: %v", err)
	}
	m.peers = []node.PeerInfo{
		{ID: "peer-ana", Nick: "Ana", Connected: true},
		{ID: "peer-bob", Nick: "Bob", Connected: true},
	}
	m.resize(100, 30)

	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyDown}))
	if m.selectedPeerID != "peer-ana" {
		t.Fatalf("expected first peer to be selected, got %q", m.selectedPeerID)
	}
	if !strings.Contains(m.View().Content, "› ● Ana") {
		t.Fatal("expected selected peer to be highlighted")
	}

	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if m.dmRecipientID != "peer-ana" || m.input.Prompt != "DM > " {
		t.Fatal("expected Enter to activate private-message mode")
	}

	m.input.SetValue("borrador privado")
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	if m.dmRecipientID != "" || m.input.Value() != "" || m.input.Prompt != "> " {
		t.Fatal("expected Escape to return to global mode and clear the private draft")
	}

	m.input.SetValue("mensaje global")
	m.submit()
	history := n.History()
	if len(history) != 1 || history[0].ToID != nil {
		t.Fatal("expected the next message after Escape to be global")
	}
}

func TestPrivateModeSendsToSelectedPeer(t *testing.T) {
	n := node.NewNode("local-node", "Alice")
	m, err := newModel(n)
	if err != nil {
		t.Fatalf("create model: %v", err)
	}
	m.peers = []node.PeerInfo{{ID: "peer-ana", Nick: "Ana", Connected: true}}

	m.movePeerSelection(1)
	m.activateDirectPeer()
	m.input.SetValue("mensaje privado")
	m.submit()

	history := n.History()
	if len(history) != 1 || history[0].ToID == nil || *history[0].ToID != "peer-ana" {
		t.Fatal("expected private-mode message to target the selected peer")
	}
}

func TestDisconnectReturnsPrivateModeToGlobalChat(t *testing.T) {
	m, err := newModel(node.NewNode("local-node", "Alice"))
	if err != nil {
		t.Fatalf("create model: %v", err)
	}
	m.peers = []node.PeerInfo{{ID: "peer-ana", Nick: "Ana", Connected: true}}
	m.movePeerSelection(1)
	m.activateDirectPeer()
	m.input.SetValue("borrador")

	m.refreshPeers()

	if m.dmRecipientID != "" || m.input.Value() != "" || m.input.Prompt != "> " {
		t.Fatal("expected disconnect to clear private mode and its unsent draft")
	}
	if got := m.records[len(m.records)-1].text; !strings.Contains(got, "se desconectó") {
		t.Fatalf("expected disconnect notice, got %q", got)
	}
}

func TestViewFitsStandardTerminalWidth(t *testing.T) {
	m, err := newModel(node.NewNode("local-node", "Alice"))
	if err != nil {
		t.Fatalf("create model: %v", err)
	}

	for _, width := range []int{100, 70} {
		m.resize(width, 30)
		view := m.View()
		if gotSidebar := strings.Contains(view.Content, "CONECTADOS"); gotSidebar != (width >= 88) {
			t.Errorf("sidebar visibility at width %d = %v", width, gotSidebar)
		}
		for i, line := range strings.Split(view.Content, "\n") {
			if lineWidth := lipgloss.Width(line); lineWidth > width {
				t.Errorf("rendered line at width %d, line %d is %d columns wide", width, i+1, lineWidth)
			}
		}
		if height := lipgloss.Height(view.Content); height > 30 {
			t.Errorf("rendered view at width %d is %d rows high, want at most 30", width, height)
		}
	}
}

func TestRecordFromMessageRejectsMalformedPayload(t *testing.T) {
	m, err := newModel(node.NewNode("local-node", "Alice"))
	if err != nil {
		t.Fatalf("create model: %v", err)
	}

	_, err = m.recordFromMessage(protocol.Message{Payload: []byte("{")})
	if err == nil {
		t.Fatal("expected malformed chat payload to return an error")
	}
}
