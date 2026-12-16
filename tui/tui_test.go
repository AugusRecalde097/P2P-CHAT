package tui

import (
	"regexp"
	"strings"
	"testing"

	"p2p-chat/node"
	"p2p-chat/protocol"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

var ansiPattern = regexp.MustCompile(`\x1b\[[0-9;:]*[A-Za-z]|\x1b\][^\x07]*\x07`)

func plain(s string) string { return ansiPattern.ReplaceAllString(s, "") }

func newTestModel(t *testing.T) (*model, *node.Node) {
	t.Helper()
	n := node.NewNode("local-node-id", "Alice")
	n.Port = "5000"
	m, err := newModel(n, Options{Mode: "dev"})
	if err != nil {
		t.Fatalf("create model: %v", err)
	}
	m.bell = func() error { return nil }
	m.input.Focus()
	return m, n
}

func remoteChat(n *node.Node, fromID, fromNick, text string, direct bool) protocol.Message {
	msg := n.CreateChatMessage(text)
	msg.FromID = fromID
	msg.FromNick = fromNick
	if direct {
		to := n.ID
		msg.ToID = &to
	}
	return msg
}

func TestIncomingChatEventAppearsInHistory(t *testing.T) {
	m, n := newTestModel(t)
	bellCount := 0
	m.bell = func() error {
		bellCount++
		return nil
	}

	m.handleEvent(node.Event{Type: "chat", Data: remoteChat(n, "remote-node", "Bob", "Hola desde Bob", false)})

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
	m, n := newTestModel(t)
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
	if !strings.Contains(plain(m.renderHeader()), "🔔 DM") {
		t.Fatal("expected header to show the DM sound badge")
	}

	remoteMessage := remoteChat(n, "remote-node", "Bob", "mensaje entrante", false)
	m.handleEvent(node.Event{Type: "chat", Data: remoteMessage})
	if bellCount != 0 {
		t.Fatalf("expected no notification for global messages in DM mode, got %d", bellCount)
	}

	directMessage := remoteChat(n, "remote-node", "Bob", "mensaje directo", true)
	m.handleEvent(node.Event{Type: "chat", Data: directMessage})
	if bellCount != 1 {
		t.Fatalf("expected notification for a direct message in DM mode, got %d", bellCount)
	}

	m.handleEvent(node.Event{Type: "chat", Data: n.CreateChatMessage("eco propio")})
	if bellCount != 1 {
		t.Fatalf("expected no notification for own messages, got %d bells", bellCount)
	}

	m.input.SetValue("/sound off")
	m.submit()
	m.handleEvent(node.Event{Type: "chat", Data: directMessage})
	if m.soundMode != soundOff || bellCount != 1 {
		t.Fatalf("expected /sound off to silence notifications, mode=%d bells=%d", m.soundMode, bellCount)
	}
	if !strings.Contains(plain(m.renderHeader()), "🔕 OFF") {
		t.Fatal("expected header to show the muted badge")
	}

	m.input.SetValue("/sound all")
	m.submit()
	m.handleEvent(node.Event{Type: "chat", Data: remoteMessage})
	if m.soundMode != soundAll || bellCount != 2 {
		t.Fatalf("expected /sound all to notify for global messages, mode=%d bells=%d", m.soundMode, bellCount)
	}
}

func TestDirectMessageAcknowledgementUpdatesHistory(t *testing.T) {
	m, n := newTestModel(t)

	msg := n.CreateChatMessage("Mensaje directo")
	recipient := "remote-peer-id"
	msg.ToID = &recipient
	record, err := m.recordFromMessage(msg)
	if err != nil {
		t.Fatalf("format direct message: %v", err)
	}
	m.addRecord(record)

	if got := plain(formatRecord(m.records[0])); !strings.Contains(got, "⏳") || strings.Contains(got, "✓") {
		t.Fatalf("expected pending marker before ACK, got %q", got)
	}

	m.handleEvent(node.Event{Type: "ack", Data: msg.ID})

	if !m.records[0].delivered {
		t.Fatal("expected ACK to mark the direct message as delivered")
	}
	if got := plain(formatRecord(m.records[0])); !strings.Contains(got, "✓") || strings.Contains(got, "⏳") {
		t.Fatalf("expected delivered marker after ACK, got %q", got)
	}
}

func TestPeerSelectionActivatesDMAndEscapeReturnsToGlobalChat(t *testing.T) {
	m, n := newTestModel(t)
	m.setPeers([]node.PeerInfo{
		{ID: "peer-ana", Nick: "Ana", Connected: true, Encrypted: true},
		{ID: "peer-bob", Nick: "Bob", Connected: true},
	})
	m.resize(100, 30)

	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyDown}))
	if m.selectedPeerID != "peer-ana" || m.focus != focusPeers {
		t.Fatalf("expected first peer selected with sidebar focus, got %q / %d", m.selectedPeerID, m.focus)
	}
	if !strings.Contains(plain(m.View().Content), "› ● Ana") {
		t.Fatal("expected selected peer to be highlighted")
	}

	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if mode, _ := m.currentInputMode(); m.dmRecipientID != "peer-ana" || mode != inputSecure {
		t.Fatal("expected Enter to activate encrypted private-message mode")
	}
	if !strings.Contains(m.input.Prompt, "[DM -> Ana (peer-a)] 🔒 AES-GCM") {
		t.Fatalf("unexpected DM prompt %q", m.input.Prompt)
	}

	m.input.SetValue("borrador privado")
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	if m.dmRecipientID != "" || m.input.Value() != "" || m.input.Prompt != "> [GLOBAL] " {
		t.Fatalf("expected Escape to return to global mode and clear the draft, prompt=%q", m.input.Prompt)
	}

	m.input.SetValue("mensaje global")
	m.submit()
	history := n.History()
	if len(history) != 1 || history[0].ToID != nil {
		t.Fatal("expected the next message after Escape to be global")
	}
}

func TestPrivateModeSendsToSelectedPeer(t *testing.T) {
	m, n := newTestModel(t)
	m.setPeers([]node.PeerInfo{{ID: "peer-ana", Nick: "Ana", Connected: true}})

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
	m, _ := newTestModel(t)
	m.setPeers([]node.PeerInfo{{ID: "peer-ana", Nick: "Ana", Connected: true}})
	m.movePeerSelection(1)
	m.activateDirectPeer()
	m.input.SetValue("borrador")

	m.refreshPeers() // el nodo real no conoce a peer-ana

	if m.dmRecipientID != "" || m.input.Value() != "" || m.input.Prompt != "> [GLOBAL] " {
		t.Fatal("expected disconnect to clear private mode and its unsent draft")
	}
	if got := m.records[len(m.records)-1].text; !strings.Contains(got, "se desconectó") {
		t.Fatalf("expected disconnect notice, got %q", got)
	}
}

func TestViewGeometryFillsTerminalExactly(t *testing.T) {
	m, n := newTestModel(t)
	m.setPeers([]node.PeerInfo{
		{ID: "peer-ana", Nick: "Ana", Connected: true, Encrypted: true},
		{ID: "peer-caro", Nick: "Caro", NextHop: "peer-ana", NextHopNick: "Ana"},
	})
	m.handleEvent(node.Event{Type: "chat", Data: remoteChat(n, "peer-ana", "Ana",
		strings.Repeat("mensaje largo que obliga a envolver la línea ", 6), false)})

	for _, size := range [][2]int{{120, 40}, {100, 30}, {80, 24}, {70, 24}, {50, 14}, {40, 10}} {
		width, height := size[0], size[1]
		m.resize(width, height)
		content := m.View().Content
		lines := strings.Split(content, "\n")
		if len(lines) != height {
			t.Errorf("%dx%d: view has %d rows, want %d", width, height, len(lines), height)
		}
		for i, line := range lines {
			if w := lipgloss.Width(line); w != width {
				t.Errorf("%dx%d: line %d is %d columns wide: %q", width, height, i+1, w, plain(line))
			}
		}
		hasSidebar := strings.Contains(plain(content), "╭─ Conectados")
		if hasSidebar != (width >= sidebarBreakpoint) {
			t.Errorf("%dx%d: sidebar visible = %v", width, height, hasSidebar)
		}
	}
}

func TestPanelsShareHeightAndEmbedTitles(t *testing.T) {
	m, _ := newTestModel(t)
	m.setPeers([]node.PeerInfo{{ID: "peer-ana", Nick: "Ana", Connected: true}})
	m.resize(100, 30)
	l := computeLayout(100, 30)

	body := strings.Split(plain(m.renderBody(l)), "\n")
	if len(body) != l.bodyHeight {
		t.Fatalf("body has %d rows, want %d", len(body), l.bodyHeight)
	}
	first, last := body[0], body[len(body)-1]
	if !strings.HasPrefix(first, "╭─ Conversación (Global) ") || !strings.Contains(first, "╭─ Conectados (1) ") {
		t.Fatalf("expected titles embedded in the top border, got %q", first)
	}
	if strings.Count(first, "╭") != 2 || strings.Count(last, "╰") != 2 || strings.Count(last, "╯") != 2 {
		t.Fatalf("expected both panels to start and end on the same rows:\n%q\n%q", first, last)
	}
}

func TestFocusTogglesBorderColor(t *testing.T) {
	m, _ := newTestModel(t)
	m.setPeers([]node.PeerInfo{{ID: "peer-ana", Nick: "Ana", Connected: true}})
	m.resize(100, 30)

	if m.focus != focusChat {
		t.Fatal("expected chat to start focused")
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyTab}))
	if m.focus != focusPeers || m.selectedPeerID != "peer-ana" {
		t.Fatalf("expected Tab to focus the peer list, focus=%d selected=%q", m.focus, m.selectedPeerID)
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyTab}))
	if m.focus != focusChat {
		t.Fatal("expected second Tab to return focus to the chat")
	}
}

func TestRoutedPeerPromptAndSidebar(t *testing.T) {
	m, _ := newTestModel(t)
	m.setPeers([]node.PeerInfo{
		{ID: "peer-caro", Nick: "Caro", NextHop: "peer-bob", NextHopNick: "Bob", Hops: 3},
		{ID: "peer-bob", Nick: "Bob", Connected: true, Encrypted: true},
	})
	m.resize(120, 30)

	if m.peers[0].ID != "peer-bob" {
		t.Fatal("expected direct peers to be listed before indirect ones")
	}
	side := plain(strings.Join(m.renderPeerLines(30, 20), "\n"))
	for _, want := range []string{"DIRECTOS (1)", "● Bob peer-b 🔒", "INDIRECTOS (1)", "↗ Caro peer-c 3h", "vía Bob"} {
		if !strings.Contains(side, want) {
			t.Errorf("sidebar missing %q:\n%s", want, side)
		}
	}

	caro, _ := m.peerByID("peer-caro")
	m.openDirect(caro)
	if mode, _ := m.currentInputMode(); mode != inputRouted {
		t.Fatalf("expected routed input mode, got %d", mode)
	}
	if !strings.Contains(m.input.Prompt, "[DM -> Caro vía Bob] ↗ Salto a salto (3 saltos)") {
		t.Fatalf("unexpected routed prompt %q", m.input.Prompt)
	}
	if m.inputBorderColor() != colorRouted {
		t.Fatal("expected amber border for routed DMs")
	}
}

func TestUnreadCounterIncrementsAndClears(t *testing.T) {
	m, n := newTestModel(t)
	m.setPeers([]node.PeerInfo{{ID: "peer-ana", Nick: "Ana", Connected: true}})

	m.handleEvent(node.Event{Type: "chat", Data: remoteChat(n, "peer-ana", "Ana", "hola 1", true)})
	m.handleEvent(node.Event{Type: "chat", Data: remoteChat(n, "peer-ana", "Ana", "hola 2", true)})
	if m.unread["peer-ana"] != 2 {
		t.Fatalf("expected 2 unread DMs, got %d", m.unread["peer-ana"])
	}
	if !strings.Contains(plain(m.peerLine(m.peers[0])), "Ana (2)") {
		t.Fatal("expected unread counter next to the peer nick")
	}
	if strings.Contains(plain(m.history.View()), "hola 1") {
		t.Fatal("expected DMs to stay out of the global conversation")
	}

	m.selectedPeerID = "peer-ana"
	m.activateDirectPeer()
	if m.unread["peer-ana"] != 0 {
		t.Fatal("expected opening the DM to clear the unread counter")
	}
	if !strings.Contains(plain(m.history.View()), "hola 2") {
		t.Fatal("expected the DM conversation to show the peer's messages")
	}

	m.handleEvent(node.Event{Type: "chat", Data: remoteChat(n, "peer-ana", "Ana", "hola 3", true)})
	if m.unread["peer-ana"] != 0 {
		t.Fatal("expected no unread count while viewing that DM")
	}
}

func TestHelpAndGraphSwitchViewsWithoutPollutingHistory(t *testing.T) {
	m, _ := newTestModel(t)
	m.resize(100, 30)

	m.input.SetValue("/help")
	m.submit()
	if m.view != viewHelp || len(m.records) != 0 {
		t.Fatalf("expected /help to switch views, view=%d records=%d", m.view, len(m.records))
	}
	if !strings.Contains(plain(m.View().Content), "/connect ip:port") {
		t.Fatal("expected help view content")
	}

	m.input.SetValue("/graph")
	m.submit()
	if m.view != viewGraph || len(m.records) != 0 {
		t.Fatal("expected /graph to switch views without adding records")
	}

	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyEscape}))
	if m.view != viewChat {
		t.Fatal("expected Escape to return to the chat view")
	}

	m.Update(tea.KeyPressMsg(tea.Key{Code: '3', Mod: tea.ModAlt}))
	if m.view != viewHelp {
		t.Fatal("expected Alt+3 to open the help view")
	}
}

func TestTabAutocompletesCommandsAndPeers(t *testing.T) {
	m, _ := newTestModel(t)
	m.setPeers([]node.PeerInfo{{ID: "peer-ana-123", Nick: "Ana", Connected: true}})
	m.updateSuggestions()

	for _, r := range "/co" {
		m.Update(tea.KeyPressMsg(tea.Key{Code: r, Text: string(r)}))
	}
	if !strings.Contains(plain(m.renderFooter()), "/connect") {
		t.Fatalf("expected footer to list matching commands, got %q", plain(m.renderFooter()))
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyTab}))
	if got := m.input.Value(); got != "/connect " {
		t.Fatalf("expected Tab to complete /connect, got %q", got)
	}

	m.input.Reset()
	for _, r := range "/msg A" {
		m.Update(tea.KeyPressMsg(tea.Key{Code: r, Text: string(r)}))
	}
	m.Update(tea.KeyPressMsg(tea.Key{Code: tea.KeyTab}))
	if got := m.input.Value(); got != "/msg Ana " {
		t.Fatalf("expected Tab to complete the peer nick, got %q", got)
	}
}

func TestMsgCommandAcceptsNickAndOpensDM(t *testing.T) {
	m, n := newTestModel(t)
	m.setPeers([]node.PeerInfo{{ID: "peer-ana", Nick: "Ana", Connected: true}})

	m.input.SetValue("/msg ana hola")
	m.submit()
	history := n.History()
	if len(history) != 1 || history[0].ToID == nil || *history[0].ToID != "peer-ana" {
		t.Fatal("expected /msg <nick> to send a DM to that peer")
	}
	if m.dmRecipientID != "peer-ana" {
		t.Fatal("expected /msg to open the DM conversation")
	}
}

func TestEmptyStateShowsOnboarding(t *testing.T) {
	m, _ := newTestModel(t)
	m.resize(100, 30)

	content := plain(m.View().Content)
	for _, want := range []string{"Bienvenido a P2P CHAT", "/connect ip:port", "/nick nombre", "/help", ":5000", "DEV"} {
		if !strings.Contains(content, want) {
			t.Errorf("empty state missing %q", want)
		}
	}

	m.addSystemRecord("algo pasó")
	if strings.Contains(plain(m.View().Content), "Bienvenido a P2P CHAT") {
		t.Fatal("expected onboarding to disappear once there is activity")
	}
}

func TestNickColorIsDeterministic(t *testing.T) {
	if nickColor("peer-ana") != nickColor("peer-ana") {
		t.Fatal("expected the same color for the same ID")
	}
	seen := map[any]bool{}
	for _, id := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"} {
		seen[nickColor(id)] = true
	}
	if len(seen) < 3 {
		t.Fatalf("expected IDs to spread over the palette, got %d colors", len(seen))
	}
}

func TestRecordFromMessageRejectsMalformedPayload(t *testing.T) {
	m, _ := newTestModel(t)
	if _, err := m.recordFromMessage(protocol.Message{Payload: []byte("{")}); err == nil {
		t.Fatal("expected malformed chat payload to return an error")
	}
}
