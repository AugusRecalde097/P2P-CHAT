package node

// Ruteo por vector de distancias (al estilo RIP).
//
// Cada vecino anuncia su tabla con la distancia en saltos a cada destino
// (mensaje "routes"). La tabla local se recalcula entera a partir de lo último
// que anunció cada vecino: distancia = la del vecino + 1, y se descarta lo que
// supera MaxHops, que funciona como infinito. Así un destino que desaparece
// deja de anunciarse en como mucho MaxHops rondas, sin rutas fantasma.
//
// Compatibilidad: los nodos viejos no conocen "routes" y anuncian sus destinos
// en el KnownPeers del handshake, sin distancia. A esos vecinos se les sigue
// mandando KnownPeers, y lo que anuncian se toma como a legacyAdvertHops de
// ellos. Un vecino pasa a "nuevo" cuando nos manda su primer "routes"; desde ahí
// se ignora su KnownPeers y nuestros handshakes le llegan sin la lista.

import (
	"encoding/json"
	"sort"
	"sync"
	"time"

	"p2p-chat/crypto"
	"p2p-chat/peer"
	"p2p-chat/protocol"
)

// MaxHops es la distancia máxima de una ruta. Coincide con el TTL: un mensaje
// no puede recorrer más enlaces, así que una ruta más larga no sirve.
const MaxHops = DefaultTTL

// legacyAdvertHops es la distancia que se asume para un destino anunciado por
// un nodo viejo, que no informa distancias.
const legacyAdvertHops = 1

// routeSync es lo último que se le anunció a un vecino por "routes". El mutex
// ordena los envíos a ese vecino: cada delta se calcula y se manda contra lo
// que realmente recibió antes.
type routeSync struct {
	mu   sync.Mutex
	last map[string]protocol.RouteEntry // nil = todavía no se le mandó nada
}

// advert es un destino tal como lo anunció un vecino.
type advert struct {
	Nick string
	Hops int // distancia desde el vecino
}

// bestRouteLocked devuelve el siguiente salto conectado con menos saltos hacia
// dest, sin pasar por exclude. A igual distancia gana el ID menor, para que
// la elección sea determinista. Requiere n.mu tomado.
func (n *Node) bestRouteLocked(dest, exclude string) (string, int, bool) {
	best, bestHops := "", 0
	for via, hops := range n.routes[dest] {
		if via == exclude {
			continue
		}
		if _, connected := n.peers[via]; !connected {
			continue
		}
		if best == "" || hops < bestHops || (hops == bestHops && via < best) {
			best, bestHops = via, hops
		}
	}
	return best, bestHops, best != ""
}

func (n *Node) routeForExcluding(destID, excludeID string) (string, bool) {
	n.mu.RLock()
	defer n.mu.RUnlock()

	if _, ok := n.peers[destID]; ok && destID != excludeID {
		return destID, true
	}
	via, _, ok := n.bestRouteLocked(destID, excludeID)
	return via, ok
}

// recomputeRoutesLocked rearma la tabla desde los vecinos y lo que anunciaron.
// Devuelve true si cambió algo que haya que anunciar o mostrar. Requiere n.mu
// tomado para escritura.
func (n *Node) recomputeRoutesLocked() bool {
	next := make(map[string]map[string]int)
	set := func(dest, via string, hops int) {
		if next[dest] == nil {
			next[dest] = make(map[string]int)
		}
		if old, ok := next[dest][via]; !ok || hops < old {
			next[dest][via] = hops
		}
	}
	for id := range n.peers {
		set(id, id, 1)
	}
	vias := make([]string, 0, len(n.adverts))
	for via := range n.adverts {
		set(via, via, 1)
		vias = append(vias, via)
	}
	sort.Strings(vias) // orden fijo para que RoutesLimit corte siempre igual

	nicks := make(map[string]string)
	for _, via := range vias {
		for dest, adv := range n.adverts[via] {
			if dest == n.ID || dest == via || adv.Hops < 1 {
				continue
			}
			hops := adv.Hops + 1
			if hops > MaxHops {
				continue
			}
			if next[dest] == nil && len(next) >= n.RoutesLimit {
				continue
			}
			set(dest, via, hops)
			if adv.Nick != "" && nicks[dest] == "" {
				nicks[dest] = adv.Nick
			}
		}
	}

	changed := !sameRoutes(n.routes, next)
	n.routes = next

	for dest, nick := range nicks {
		if _, direct := n.peers[dest]; direct {
			continue
		}
		if n.knownPeers[dest] != nick {
			n.knownPeers[dest] = nick
			changed = true
		}
	}
	for id := range n.knownPeers {
		_, routed := next[id]
		_, direct := n.peers[id]
		if !routed && !direct {
			delete(n.knownPeers, id)
			changed = true
		}
	}
	return changed
}

func sameRoutes(a, b map[string]map[string]int) bool {
	if len(a) != len(b) {
		return false
	}
	for dest, hopsA := range a {
		hopsB, ok := b[dest]
		if !ok || len(hopsA) != len(hopsB) {
			return false
		}
		for via, h := range hopsA {
			if hb, ok := hopsB[via]; !ok || hb != h {
				return false
			}
		}
	}
	return true
}

// advertisementLocked arma la tabla que se le anuncia a un vecino: la mejor
// distancia a cada destino sin pasar por él (split horizon). Lo que no se le
// anuncia lo da por retirado. Requiere n.mu tomado.
func (n *Node) advertisementLocked(to string) []protocol.RouteEntry {
	entries := make([]protocol.RouteEntry, 0, len(n.routes))
	for dest := range n.routes {
		if dest == to || dest == n.ID {
			continue
		}
		// Un vecino directo es su propio siguiente salto, a 1.
		_, hops, ok := n.bestRouteLocked(dest, to)
		// Para el vecino quedaría a hops+1: si supera MaxHops no le sirve.
		if !ok || hops >= MaxHops {
			continue
		}
		entries = append(entries, protocol.RouteEntry{NodeID: dest, Nick: n.knownPeers[dest], Hops: hops})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].NodeID < entries[j].NodeID })
	if len(entries) > n.RoutesLimit {
		entries = entries[:n.RoutesLimit]
	}
	return entries
}

// updateRoutesFromAdvert procesa un mensaje "routes": una tabla completa
// reemplaza lo que el vecino había anunciado; un delta se aplica encima.
func (n *Node) updateRoutesFromAdvert(from *peer.Peer, payload protocol.RoutesPayload) {
	n.mu.Lock()
	firstAdvert := !n.routeCapable[from.ID]
	n.routeCapable[from.ID] = true
	ads := n.adverts[from.ID]
	if ads == nil || !payload.Delta {
		ads = make(map[string]advert, len(payload.Routes))
		n.adverts[from.ID] = ads
	}
	for _, e := range payload.Routes {
		if e.NodeID == "" || e.NodeID == n.ID || e.NodeID == from.ID {
			continue
		}
		if e.Hops < 1 || e.Hops >= MaxHops {
			delete(ads, e.NodeID) // retirado (en una tabla completa, ignorado)
			continue
		}
		if _, known := ads[e.NodeID]; !known && len(ads) >= n.RoutesLimit {
			continue
		}
		ads[e.NodeID] = advert{Nick: e.Nick, Hops: e.Hops}
	}
	changed := n.recomputeRoutesLocked()
	n.mu.Unlock()

	if firstAdvert {
		// Desde ahora el handshake a este vecino va sin KnownPeers. Se da por
		// enviado para no mandarle uno solo por ese cambio: el próximo saldrá
		// cuando cambie el nick.
		_, content := n.buildHandshakeFor(from.ID)
		n.hsMu.Lock()
		n.hsLastSent[from.ID] = content
		n.hsMu.Unlock()
	}
	if changed {
		n.notifyPeersChanged()
		n.scheduleRouteBroadcast()
	}
}

// updateRoutesFromHandshake toma el KnownPeers de un vecino viejo. Si el
// vecino ya habla "routes", su KnownPeers se ignora.
func (n *Node) updateRoutesFromHandshake(fromPeer *peer.Peer, payload protocol.HandshakePayload) {
	n.mu.Lock()
	if n.routeCapable[fromPeer.ID] {
		n.mu.Unlock()
		return
	}
	snapshotComplete := len(payload.KnownPeers) < n.KnownPeersLimit
	ads := n.adverts[fromPeer.ID]
	if ads == nil || snapshotComplete {
		ads = make(map[string]advert, len(payload.KnownPeers))
		n.adverts[fromPeer.ID] = ads
	}
	for _, info := range payload.KnownPeers {
		if info.NodeID == n.ID || info.NodeID == fromPeer.ID {
			continue
		}
		ads[info.NodeID] = advert{Nick: info.Nick, Hops: legacyAdvertHops}
	}
	changed := n.recomputeRoutesLocked()
	n.mu.Unlock()

	if changed {
		n.notifyPeersChanged()
		n.scheduleRouteBroadcast()
	}
}

func (n *Node) createHandshakeFor(peerID string) protocol.Message {
	msg, _ := n.buildHandshakeFor(peerID)
	return msg
}

// buildHandshakeFor arma el handshake para un vecino y devuelve también el
// contenido firmado, que identifica lo anunciado (sin timestamp ni firma).
// Solo lleva KnownPeers para un vecino viejo ya identificado: el handshake
// inicial (peerID vacío) y los de vecinos que hablan "routes" van sin lista.
func (n *Node) buildHandshakeFor(peerID string) (protocol.Message, string) {
	knownPeers := []protocol.PeerInfo{}
	n.mu.RLock()
	if peerID != "" && !n.routeCapable[peerID] {
		entries := n.advertisementLocked(peerID)
		if len(entries) > n.KnownPeersLimit {
			entries = entries[:n.KnownPeersLimit]
		}
		for _, e := range entries {
			knownPeers = append(knownPeers, protocol.PeerInfo{NodeID: e.NodeID, Nick: e.Nick})
		}
	}
	nick := n.Nick
	n.mu.RUnlock()

	handshake := protocol.HandshakePayload{
		NodeID:        n.ID,
		Nick:          nick,
		PublicKey:     n.PublicKey,
		KnownPeers:    knownPeers,
		SignPublicKey: n.SignPublicKey,
	}

	signData, _ := json.Marshal(handshake)
	signature, err := crypto.SignMessage(n.SignPrivateKey, signData)
	if err == nil {
		handshake.Signature = signature
	}

	payload, _ := json.Marshal(handshake)

	return protocol.Message{
		Type:      "handshake",
		FromID:    n.ID,
		FromNick:  nick,
		Timestamp: time.Now().Unix(),
		Payload:   payload,
	}, string(signData)
}

func (n *Node) routeSyncFor(peerID string) *routeSync {
	n.hsMu.Lock()
	defer n.hsMu.Unlock()
	rs := n.rtSync[peerID]
	if rs == nil {
		rs = &routeSync{}
		n.rtSync[peerID] = rs
	}
	return rs
}

// syncRoutesTo le manda a un vecino lo que cambió en su anuncio desde el
// último envío: la tabla completa la primera vez y después solo el delta. Si
// no cambió nada no manda nada; si el delta no es más chico que la tabla,
// manda la tabla.
func (n *Node) syncRoutesTo(p *peer.Peer) {
	rs := n.routeSyncFor(p.ID)
	rs.mu.Lock()
	defer rs.mu.Unlock()

	n.mu.RLock()
	entries := n.advertisementLocked(p.ID)
	nick := n.Nick
	n.mu.RUnlock()

	current := make(map[string]protocol.RouteEntry, len(entries))
	for _, e := range entries {
		current[e.NodeID] = e
	}

	payload := protocol.RoutesPayload{Routes: entries}
	if rs.last != nil {
		diff := routeDiff(rs.last, current)
		if len(diff) == 0 {
			return
		}
		if len(diff) < len(entries) {
			payload = protocol.RoutesPayload{Delta: true, Routes: diff}
		}
	}
	rs.last = current

	data, _ := json.Marshal(payload)
	p.Send(protocol.Message{
		Type:      "routes",
		FromID:    n.ID,
		FromNick:  nick,
		Timestamp: time.Now().Unix(),
		Payload:   data,
	})
}

// routeDiff devuelve lo que cambió de prev a next: destinos nuevos o con otra
// distancia o nick, y los retirados con distancia infinita (MaxHops).
func routeDiff(prev, next map[string]protocol.RouteEntry) []protocol.RouteEntry {
	var diff []protocol.RouteEntry
	for id, e := range next {
		if old, ok := prev[id]; !ok || old != e {
			diff = append(diff, e)
		}
	}
	for id, old := range prev {
		if _, ok := next[id]; !ok {
			diff = append(diff, protocol.RouteEntry{NodeID: id, Nick: old.Nick, Hops: MaxHops})
		}
	}
	sort.Slice(diff, func(i, j int) bool { return diff[i].NodeID < diff[j].NodeID })
	return diff
}

// markHandshakeSent registra como enviado el handshake actual para el peer sin
// mandarlo: lo usa un vecino que ya nos identificó con el handshake inicial.
// Así la próxima ronda solo le manda uno si cambia el nick.
func (n *Node) markHandshakeSent(p *peer.Peer) {
	_, content := n.buildHandshakeFor(p.ID)
	n.hsMu.Lock()
	n.hsLastSent[p.ID] = content
	n.hsMu.Unlock()
}

// sendHandshakeTo envía siempre el handshake al peer y recuerda lo anunciado.
func (n *Node) sendHandshakeTo(p *peer.Peer) {
	msg, content := n.buildHandshakeFor(p.ID)
	n.hsMu.Lock()
	n.hsLastSent[p.ID] = content
	n.hsMu.Unlock()
	p.Send(msg)
}

// scheduleRouteBroadcast avisa que cambiaron las rutas o el nick. Si la
// última ronda fue hace más de UpdateInterval sale ya; si no, al cumplirse el
// intervalo, con todos los cambios acumulados en una sola ronda.
func (n *Node) scheduleRouteBroadcast() {
	if n.UpdateInterval <= 0 {
		n.flushRouteUpdates()
		return
	}
	n.hsMu.Lock()
	defer n.hsMu.Unlock()
	if n.hsTimer != nil {
		return // ya hay una ronda pendiente: este cambio sale en ella
	}
	wait := n.UpdateInterval - time.Since(n.hsLastFlush)
	if wait < 0 {
		wait = 0
	}
	n.hsTimer = time.AfterFunc(wait, func() {
		n.hsMu.Lock()
		n.hsTimer = nil
		n.hsLastFlush = time.Now()
		n.hsMu.Unlock()
		n.flushRouteUpdates()
	})
}

// flushRouteUpdates manda a cada vecino lo que cambió desde el último envío:
// el handshake (nick y, a vecinos viejos, KnownPeers) y el delta de "routes" a
// los que lo entienden. Lo que no cambió no se repite.
func (n *Node) flushRouteUpdates() {
	n.mu.RLock()
	peers := make([]*peer.Peer, 0, len(n.peers))
	capable := make(map[string]bool, len(n.peers))
	for id, p := range n.peers {
		peers = append(peers, p)
		capable[id] = n.routeCapable[id]
	}
	n.mu.RUnlock()

	for _, p := range peers {
		hsMsg, hsContent := n.buildHandshakeFor(p.ID)
		n.hsMu.Lock()
		sendHs := n.hsLastSent[p.ID] != hsContent
		if sendHs {
			n.hsLastSent[p.ID] = hsContent
		}
		n.hsMu.Unlock()

		if sendHs {
			go p.Send(hsMsg)
		}
		if capable[p.ID] {
			go n.syncRoutesTo(p)
		}
	}
}
