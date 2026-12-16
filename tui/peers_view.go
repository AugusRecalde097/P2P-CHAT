package tui

import (
	"fmt"
	"sort"

	"p2p-chat/node"
)

// setPeers ordena la lista: directos primero y luego indirectos, respetando el
// orden por nick que ya entrega el nodo. Así ↑/↓ recorre el orden visual.
func (m *model) setPeers(peers []node.PeerInfo) {
	sort.SliceStable(peers, func(i, j int) bool {
		return peers[i].Connected && !peers[j].Connected
	})
	m.peers = peers
}

func (m *model) refreshPeers() {
	m.setPeers(m.node.ListPeersConnect())
	m.updateSuggestions()
	if m.view == viewGraph {
		m.aux.SetContent(m.graphContent())
	}
	if _, ok := m.peerByID(m.selectedPeerID); !ok {
		m.selectedPeerID = ""
	}
	if m.dmRecipientID == "" {
		m.applyInputMode()
		return
	}
	if peer, ok := m.peerByID(m.dmRecipientID); ok {
		m.dmRecipientNick = peer.Nick
		m.applyInputMode()
		return
	}

	nick := m.dmRecipientNick
	m.dmRecipientID = ""
	m.dmRecipientNick = ""
	m.input.Reset()
	m.applyInputMode()
	m.addSystemRecord(nick + " se desconectó; volviste al chat global.")
}

func (m *model) peerByID(id string) (node.PeerInfo, bool) {
	if id == "" {
		return node.PeerInfo{}, false
	}
	for _, peer := range m.peers {
		if peer.ID == id {
			return peer, true
		}
	}
	return node.PeerInfo{}, false
}

func (m *model) peerName(id string) string {
	if peer, ok := m.peerByID(id); ok {
		return peer.Nick
	}
	return shortID(id)
}

func (m *model) sidebarVisible() bool {
	return computeLayout(m.width, m.height).sideWidth > 0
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
	m.openDirect(peer)
}

// openDirect abre la conversación privada con un peer.
func (m *model) openDirect(peer node.PeerInfo) {
	if m.dmRecipientID != peer.ID {
		m.input.Reset()
	}
	m.dmRecipientID = peer.ID
	m.dmRecipientNick = peer.Nick
	m.selectedPeerID = ""
	m.focus = focusChat
	m.view = viewChat
	delete(m.unread, peer.ID)
	m.applyInputMode()
	m.refreshHistory(true)
}

func (m *model) leaveDirectMode() {
	m.selectedPeerID = ""
	if m.dmRecipientID == "" {
		return
	}
	m.dmRecipientID = ""
	m.dmRecipientNick = ""
	m.input.Reset()
	m.applyInputMode()
	m.refreshHistory(true)
}

func (m *model) totalUnread() int {
	total := 0
	for _, n := range m.unread {
		total += n
	}
	return total
}

// renderPeerLines arma el contenido del panel lateral (w×h ya sin bordes).
func (m *model) renderPeerLines(w, h int) []string {
	if len(m.peers) == 0 {
		return []string{
			dimStyle.Render("Sin peers todavía."),
			"",
			keyStyle.Render("/connect"),
			dimStyle.Render("  ip:port"),
		}
	}

	highlightedID := m.dmRecipientID
	if m.focus == focusPeers && m.selectedPeerID != "" {
		highlightedID = m.selectedPeerID
	}

	var directs, indirects []node.PeerInfo
	for _, p := range m.peers {
		if p.Connected {
			directs = append(directs, p)
		} else {
			indirects = append(indirects, p)
		}
	}

	lines := make([]string, 0, len(m.peers)*2+4)
	highlightLine := -1
	addSection := func(title string, peers []node.PeerInfo) {
		if len(peers) == 0 {
			return
		}
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, sectionStyle.Render(fmt.Sprintf("%s (%d)", title, len(peers))))
		for _, p := range peers {
			if p.ID == highlightedID {
				highlightLine = len(lines)
			}
			lines = append(lines, m.peerLine(p))
			if !p.Connected && p.NextHopNick != "" {
				lines = append(lines, dimStyle.Render("    vía "+p.NextHopNick))
			}
		}
	}
	addSection("DIRECTOS", directs)
	addSection("INDIRECTOS", indirects)

	if len(lines) <= h {
		return lines
	}
	start := 0
	if highlightLine >= h-1 {
		start = highlightLine - h + 2
	}
	start = min(start, len(lines)-h)
	return lines[start : start+h]
}

func (m *model) peerLine(p node.PeerInfo) string {
	marker := "  "
	switch {
	case m.focus == focusPeers && p.ID == m.selectedPeerID:
		marker = focusStyle.Render("› ")
	case p.ID == m.dmRecipientID:
		marker = secureStyle.Render("→ ")
	}

	icon := routedStyle.Render("↗")
	if p.Connected {
		icon = secureStyle.Render("●")
	}

	// El contador de no leídos va pegado al nick para que no lo recorte un
	// panel angosto.
	line := marker + icon + " " + nickStyle(p.ID).Render(p.Nick)
	if n := m.unread[p.ID]; n > 0 {
		line += " " + unreadStyle.Render(fmt.Sprintf("(%d)", n))
	}
	line += " " + dimStyle.Render(shortID(p.ID))
	switch {
	case p.Connected && p.Encrypted:
		line += " " + secureStyle.Render("🔒")
	case !p.Connected:
		line += " " + routedStyle.Render(hopsShort(p))
	}
	return line
}

// hopsShort es la distancia compacta de un peer indirecto ("3h"). Si el nodo
// no la conoce, solo se sabe que está a 2 saltos o más.
func hopsShort(p node.PeerInfo) string {
	if p.Hops >= 2 {
		return fmt.Sprintf("%dh", p.Hops)
	}
	return "≥2h"
}

// hopsLong es la distancia en palabras ("3 saltos").
func hopsLong(p node.PeerInfo) string {
	if p.Hops >= 2 {
		return fmt.Sprintf("%d saltos", p.Hops)
	}
	return "≥2 saltos"
}
