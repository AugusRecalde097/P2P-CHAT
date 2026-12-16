package node

import (
	"container/list"
	"crypto/ecdh"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"
	"time"

	"p2p-chat/crypto"
	"p2p-chat/peer"
	"p2p-chat/protocol"

	"github.com/google/uuid"
)

type Event struct {
	Type string
	Data any
}

// PeerInfo describes a directly connected or indirectly routed peer.
type PeerInfo struct {
	ID        string
	Nick      string
	Connected bool
	Known     bool
	// Encrypted reports whether a direct peer has an AES-GCM session key.
	Encrypted bool
	// NextHop is the directly connected peer used to reach an indirect peer.
	NextHop     string
	NextHopNick string
}

type cacheEntry struct {
	key string
}

type LRUCache struct {
	mu       sync.Mutex
	capacity int
	ll       *list.List
	items    map[string]*list.Element
}

func NewLRUCache(capacity int) *LRUCache {
	return &LRUCache{
		capacity: capacity,
		ll:       list.New(),
		items:    make(map[string]*list.Element),
	}
}

func (c *LRUCache) Add(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.add(key)
}

func (c *LRUCache) AddIfAbsent(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	if elem, ok := c.items[key]; ok {
		c.ll.MoveToFront(elem)
		return false
	}

	c.add(key)
	return true
}

func (c *LRUCache) add(key string) {
	if elem, ok := c.items[key]; ok {
		c.ll.MoveToFront(elem)
		return
	}

	if c.ll.Len() >= c.capacity {
		tail := c.ll.Back()
		if tail != nil {
			entry := tail.Value.(cacheEntry)
			delete(c.items, entry.key)
			c.ll.Remove(tail)
		}
	}

	elem := c.ll.PushFront(cacheEntry{key: key})
	c.items[key] = elem
}

func (c *LRUCache) Contains(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	if elem, ok := c.items[key]; ok {
		c.ll.MoveToFront(elem)
		return true
	}
	return false
}

type Node struct {
	ID             string
	Nick           string
	Port           string
	PrivateKey     *ecdh.PrivateKey
	PublicKey      string
	SignPrivateKey ed25519.PrivateKey
	SignPublicKey  string

	peers map[string]*peer.Peer
	mu    sync.RWMutex

	seenMessages    *LRUCache
	pendingMessages map[string]bool
	routes          map[string]map[string]struct{}
	knownPeers      map[string]string
	history         []protocol.Message
	Events          chan Event
	// limits and rate-limiting
	MaxPeers         int
	MessageRateLimit int
	ControlRateLimit int
	RateWindow       time.Duration
	KnownPeersLimit  int
	RoutesLimit      int
	// HandshakeInterval es el tiempo mínimo entre dos rondas de handshakes a
	// los vecinos. El primer cambio con la red quieta sale enseguida; los que
	// llegan dentro del intervalo se agrupan en la ronda siguiente. 0 = sin
	// límite, una ronda por cambio.
	HandshakeInterval time.Duration
	// RouteHoldDown: cuando un destino se queda sin rutas, durante este tiempo
	// se ignoran sus anuncios, para que el retiro llegue a toda la red antes de
	// que un vecino desactualizado lo vuelva a instalar (como el hold-down de
	// RIP). 0 lo desactiva.
	RouteHoldDown time.Duration

	adverts  map[string]map[string]string // peerID -> destino -> nick, lo último que anunció
	holdDown map[string]time.Time         // destino -> fin del hold-down

	hsMu        sync.Mutex
	hsTimer     *time.Timer
	hsLastFlush time.Time
	hsLastSent  map[string]string // peerID -> contenido firmado del último handshake enviado
}

func shortID(id string) string {
	if len(id) <= 6 {
		return id
	}
	return id[:6]
}

func (n *Node) addRouteLocked(destination, nextHop string) bool {
	if n.routes[destination] == nil {
		n.routes[destination] = make(map[string]struct{})
	}
	if _, exists := n.routes[destination][nextHop]; exists {
		return false
	}
	n.routes[destination][nextHop] = struct{}{}
	return true
}

func NewNode(id, nick string) *Node {
	privKey, _, err := crypto.GenerateKeyPair()
	if err != nil {
		panic(err)
	}
	signPub, signPriv, err := crypto.GenerateSigningKeyPair()
	if err != nil {
		panic(err)
	}
	return newNodeWithKeys(id, nick, privKey, signPub, signPriv)
}

func newNodeWithKeys(id, nick string, privKey *ecdh.PrivateKey, signPub ed25519.PublicKey, signPriv ed25519.PrivateKey) *Node {
	return &Node{
		ID:                id,
		Nick:              nick,
		PrivateKey:        privKey,
		PublicKey:         hex.EncodeToString(privKey.PublicKey().Bytes()),
		SignPrivateKey:    signPriv,
		SignPublicKey:     base64.StdEncoding.EncodeToString(signPub),
		peers:             make(map[string]*peer.Peer),
		Events:            make(chan Event, 20),
		seenMessages:      NewLRUCache(1024),
		pendingMessages:   make(map[string]bool),
		routes:            make(map[string]map[string]struct{}),
		knownPeers:        make(map[string]string),
		history:           make([]protocol.Message, 0),
		MaxPeers:          50,
		MessageRateLimit:  20,
		ControlRateLimit:  50,
		RateWindow:        time.Second,
		KnownPeersLimit:   100,
		RoutesLimit:       500,
		HandshakeInterval: 100 * time.Millisecond,
		RouteHoldDown:     time.Second,
		adverts:           make(map[string]map[string]string),
		holdDown:          make(map[string]time.Time),
		hsLastSent:        make(map[string]string),
	}
}

func (n *Node) StartListening(port string) {
	n.Port = port
	ln, err := net.Listen("tcp", ":"+port)
	if err != nil {
		panic(err)
	}

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				fmt.Printf("Error accepting connection: %v\n", err)
				continue
			}
			// enforce max peers
			n.mu.RLock()
			curPeers := len(n.peers)
			n.mu.RUnlock()
			if curPeers >= n.MaxPeers {
				fmt.Printf("connection refused: max peers reached (%d)\n", n.MaxPeers)
				conn.Close()
				continue
			}
			go n.handleNewConnection(conn)
		}
	}()
}

func (n *Node) handleNewConnection(conn net.Conn) {
	if conn == nil {
		return
	}

	p := peer.NewPeer(conn, n)

	n.ConfigurePeer(p)

	go p.ReadLoop()

	// enviar handshake también en conexiones entrantes
	p.Send(n.CreateHandshake())
}

func (n *Node) Connect(addr string) error {
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		return err
	}

	p := peer.NewPeer(conn, n)
	n.ConfigurePeer(p)
	go p.ReadLoop()

	p.Send(n.CreateHandshake())

	return nil
}

// ConfigurePeer aplica a un peer los límites de tráfico del nodo.
func (n *Node) ConfigurePeer(p *peer.Peer) {
	p.RateLimit = n.MessageRateLimit
	p.ControlRateLimit = n.ControlRateLimit
	p.RateWindow = n.RateWindow
}

// ListPeersConnect returns structured information for all peers with routes.
func (n *Node) ListPeersConnect() []PeerInfo {
	n.mu.RLock()
	defer n.mu.RUnlock()

	infos := make([]PeerInfo, 0, len(n.routes))
	for id, p := range n.peers {
		nick := p.Nick
		if nick == "" {
			nick = shortID(id)
		}
		infos = append(infos, PeerInfo{
			ID:        id,
			Nick:      nick,
			Connected: true,
			Known:     true,
			Encrypted: p.SharedKey != nil,
		})
	}
	for id, nextHops := range n.routes {
		if _, connected := n.peers[id]; connected || id == n.ID {
			continue
		}
		nick := n.knownPeers[id]
		if nick == "" {
			nick = shortID(id)
		}
		// Same choice as routeForExcluding: lowest connected next hop.
		via := ""
		for hop := range nextHops {
			if _, ok := n.peers[hop]; ok && (via == "" || hop < via) {
				via = hop
			}
		}
		viaNick := ""
		if p, ok := n.peers[via]; ok {
			viaNick = p.Nick
		}
		if via != "" && viaNick == "" {
			viaNick = shortID(via)
		}
		infos = append(infos, PeerInfo{
			ID:          id,
			Nick:        nick,
			Connected:   false,
			Known:       true,
			NextHop:     via,
			NextHopNick: viaNick,
		})
	}

	sort.Slice(infos, func(i, j int) bool {
		if infos[i].Nick == infos[j].Nick {
			return infos[i].ID < infos[j].ID
		}
		return infos[i].Nick < infos[j].Nick
	})

	return infos
}

func (n *Node) AddPeer(p *peer.Peer) {
	n.mu.Lock()
	if _, exists := n.peers[p.ID]; exists {
		n.mu.Unlock()
		p.Close()
		return
	}

	n.peers[p.ID] = p
	delete(n.holdDown, p.ID)
	n.addRouteLocked(p.ID, p.ID)
	if p.Nick != "" {
		n.knownPeers[p.ID] = p.Nick
	}
	n.mu.Unlock()

	// Informar al resto de peers sobre este nuevo vecino para mejorar el enrutamiento.
	n.scheduleHandshakeBroadcast()
	n.Events <- Event{Type: "system", Data: p.Nick + " conectado"}
}

func (n *Node) RemovePeer(id string) {
	n.mu.Lock()
	p, ok := n.peers[id]
	if ok {
		delete(n.peers, id)
		delete(n.adverts, id)
		for dest, nextHops := range n.routes {
			delete(nextHops, id)
			if len(nextHops) == 0 {
				delete(n.routes, dest)
				delete(n.knownPeers, dest)
				n.holdDownLocked(dest)
			}
		}
	}
	n.mu.Unlock()

	if ok {
		n.hsMu.Lock()
		delete(n.hsLastSent, id)
		n.hsMu.Unlock()
		n.Events <- Event{Type: "peers"}
		n.scheduleHandshakeBroadcast()
	}

	if ok && p != nil && p.Nick != "" {
		n.Events <- Event{Type: "system", Data: p.Nick + " desconectado"}
	}
}

func (n *Node) Broadcast(msg protocol.Message, excludeID string) {
	n.mu.RLock()
	defer n.mu.RUnlock()

	for id, p := range n.peers {
		if id == excludeID {
			continue
		}
		go p.Send(msg)
	}
}

func (n *Node) HandleMessage(p *peer.Peer, msg protocol.Message) {
	switch msg.Type {

	case "handshake":
		var payload protocol.HandshakePayload
		if err := json.Unmarshal(msg.Payload, &payload); err != nil {
			fmt.Printf("invalid handshake payload from %v: %v\n", p.Conn.RemoteAddr(), err)
			p.Close()
			return
		}

		if payload.NodeID == "" || payload.PublicKey == "" {
			fmt.Printf("invalid handshake fields from %v: missing NodeID or PublicKey\n", p.Conn.RemoteAddr())
			p.Close()
			return
		}

		if payload.SignPublicKey == "" || payload.Signature == "" {
			fmt.Printf("unsigned handshake from %v\n", p.Conn.RemoteAddr())
			p.Close()
			return
		}

		signaturePayload := protocol.HandshakePayload{
			NodeID:        payload.NodeID,
			Nick:          payload.Nick,
			PublicKey:     payload.PublicKey,
			KnownPeers:    payload.KnownPeers,
			SignPublicKey: payload.SignPublicKey,
		}
		signedData, err := json.Marshal(signaturePayload)
		if err != nil {
			fmt.Printf("failed to marshal handshake for verification from %v: %v\n", p.Conn.RemoteAddr(), err)
			p.Close()
			return
		}
		valid, err := crypto.VerifySignature(payload.SignPublicKey, signedData, payload.Signature)
		if err != nil || !valid {
			fmt.Printf("invalid handshake signature from %v: %v\n", p.Conn.RemoteAddr(), err)
			p.Close()
			return
		}

		if p.Identified {
			if payload.NodeID == p.ID && payload.Nick != p.Nick {
				p.Nick = payload.Nick
				n.Events <- Event{Type: "system", Data: payload.Nick + " actualizó su nick"}
			}
			n.updateRoutesFromHandshake(p, payload)
			n.mu.Lock()
			n.knownPeers[p.ID] = p.Nick
			n.mu.Unlock()
			return
		}

		if payload.NodeID == n.ID {
			fmt.Printf("duplicate node ID in handshake from %v\n", p.Conn.RemoteAddr())
			p.Close()
			return
		}

		p.ID = payload.NodeID
		p.Nick = payload.Nick
		p.SignPublicKey = payload.SignPublicKey
		p.Identified = true

		// Derivar clave compartida desde la clave pública recibida
		sharedKey, err := crypto.DeriveSharedSecret(n.PrivateKey, payload.PublicKey)
		if err == nil {
			p.SharedKey = sharedKey
		} else {
			fmt.Printf("failed to derive shared secret from %v: %v\n", p.ID, err)
		}

		n.AddPeer(p)
		n.mu.Lock()
		n.knownPeers[p.ID] = p.Nick
		n.mu.Unlock()
		n.updateRoutesFromHandshake(p, payload)

		n.sendHandshakeTo(p)

	case "chat":
		if n.seenMessages.Contains(msg.ID) {
			return
		}

		if msg.TTL <= 0 {
			return
		}

		if msg.Encrypted && len(msg.IV) > 0 {
			var ciphertext string
			if err := json.Unmarshal(msg.Payload, &ciphertext); err != nil {
				fmt.Printf("invalid encrypted chat payload from %v: %v\n", p.ID, err)
				return
			}
			plaintext, err := crypto.DecryptPayload(ciphertext, msg.IV, p.SharedKey)
			if err != nil {
				fmt.Printf("failed to decrypt chat from %v: %v\n", p.ID, err)
				return
			}
			msg.Payload = plaintext
			msg.Encrypted = false
			msg.IV = ""
		}

		if !n.seenMessages.AddIfAbsent(msg.ID) {
			return
		}

		if msg.ToID != nil && *msg.ToID != n.ID {
			n.forwardMessage(msg, p.ID)
			return
		}

		if msg.ToID == nil {
			n.RecordHistory(msg)
			n.Events <- Event{Type: "chat", Data: msg}
			msg.TTL--
			n.Broadcast(msg, p.ID) // excluir origen
			return
		}

		n.RecordHistory(msg)
		ack := n.CreateAck(msg.ID, msg.FromID)
		n.SendTo(msg.FromID, ack)
		n.Events <- Event{Type: "chat", Data: msg}

	case "ack":
		if msg.ToID != nil && *msg.ToID != n.ID {
			n.forwardMessage(msg, p.ID)
			return
		}

		var payload protocol.AckPayload
		if err := json.Unmarshal(msg.Payload, &payload); err != nil {
			fmt.Printf("invalid ack payload from %v: %v\n", p.ID, err)
			return
		}

		n.mu.Lock()
		delete(n.pendingMessages, payload.MessageID)
		n.mu.Unlock()

		n.Events <- Event{Type: "ack", Data: payload.MessageID}
	}
}

// DefaultTTL es la cantidad máxima de saltos de un mensaje.
const DefaultTTL = 8

// SendTo envía un mensaje originado en este nodo. Si no trae TTL (como los ACK)
// se usa DefaultTTL; el TTL solo se asigna en el origen, nunca al reenviar.
func (n *Node) SendTo(id string, msg protocol.Message) {
	if msg.TTL == 0 {
		msg.TTL = DefaultTTL
	}
	n.sendToExcluding(id, msg, "")
}

func (n *Node) sendToExcluding(id string, msg protocol.Message, excludeID string) {
	routeID, ok := n.routeForExcluding(id, excludeID)
	if !ok {
		return
	}

	n.mu.RLock()
	p, ok := n.peers[routeID]
	n.mu.RUnlock()
	if !ok {
		return
	}

	n.sendMessageToPeer(p, msg)

	n.mu.Lock()
	n.pendingMessages[msg.ID] = true
	n.mu.Unlock()
}

func (n *Node) sendMessageToPeer(p *peer.Peer, msg protocol.Message) {
	if p.SharedKey != nil && msg.Type == "chat" {
		ciphertext, iv, err := crypto.EncryptPayload(msg.Payload, p.SharedKey)
		if err == nil {
			msg.Payload = []byte("\"" + ciphertext + "\"")
			msg.IV = iv
			msg.Encrypted = true
		}
	}
	go p.Send(msg)
}

func (n *Node) routeForExcluding(destID, excludeID string) (string, bool) {
	n.mu.RLock()
	defer n.mu.RUnlock()

	if _, ok := n.peers[destID]; ok && destID != excludeID {
		return destID, true
	}

	nextHops := make([]string, 0, len(n.routes[destID]))
	for nextHop := range n.routes[destID] {
		if nextHop == excludeID {
			continue
		}
		if _, connected := n.peers[nextHop]; connected {
			nextHops = append(nextHops, nextHop)
		}
	}
	if len(nextHops) == 0 {
		return "", false
	}
	sort.Strings(nextHops)
	return nextHops[0], true
}

// forwardMessage reenvía un mensaje ajeno. El TTL se decrementa una sola vez
// por salto; si llegaría a 0 se descarta, porque el siguiente nodo lo tiraría.
func (n *Node) forwardMessage(msg protocol.Message, excludeID string) {
	msg.TTL--
	if msg.TTL <= 0 {
		return
	}

	if msg.ToID != nil {
		if _, ok := n.routeForExcluding(*msg.ToID, excludeID); ok {
			n.sendToExcluding(*msg.ToID, msg, excludeID)
			return
		}
	}

	n.mu.RLock()
	for id, p := range n.peers {
		if id == excludeID {
			continue
		}
		n.sendMessageToPeer(p, msg)
	}
	n.mu.RUnlock()
}

func (n *Node) ListPeers() []string {
	n.mu.RLock()
	defer n.mu.RUnlock()

	list := []string{}
	for id, p := range n.peers {
		encrypted := ""
		status := "sin handshake"
		if p.SharedKey != nil {
			encrypted = " "
			status = "encriptado"
		} else if p.Identified {
			status = "esperando clave"
		}
		list = append(list, shortID(id)+" ("+p.Nick+")"+encrypted+" — "+status)
	}

	for id, nextHops := range n.routes {
		if id == n.ID {
			continue
		}
		if _, direct := n.peers[id]; direct {
			continue
		}
		nick := n.knownPeers[id]
		if nick == "" {
			nick = "desconocido"
		}
		via := ""
		for nextHop := range nextHops {
			if via == "" || nextHop < via {
				via = nextHop
			}
		}
		list = append(list, shortID(id)+" ("+nick+") — indirect vía "+shortID(via))
	}

	return list
}

func (n *Node) ResolveShortID(short string) (string, bool) {
	n.mu.RLock()
	defer n.mu.RUnlock()

	for id := range n.peers {
		if strings.HasPrefix(id, short) {
			return id, true
		}
	}

	for id := range n.routes {
		if strings.HasPrefix(id, short) {
			return id, true
		}
	}
	return "", false
}

// CurrentNick returns the local nick under the node lock.
func (n *Node) CurrentNick() string {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.Nick
}

func (n *Node) UpdateNick(newNick string) {
	n.mu.Lock()
	n.Nick = newNick
	n.mu.Unlock()

	n.scheduleHandshakeBroadcast()
	n.Events <- Event{Type: "system", Data: "Nick actualizado a " + newNick}
}

func (n *Node) CreateHandshake() protocol.Message {
	return n.createHandshakeFor("")
}

func (n *Node) createHandshakeFor(peerID string) protocol.Message {
	msg, _ := n.buildHandshakeFor(peerID)
	return msg
}

// buildHandshakeFor arma el handshake para un vecino y devuelve también el
// contenido firmado, que identifica lo anunciado (sin timestamp ni firma).
func (n *Node) buildHandshakeFor(peerID string) (protocol.Message, string) {
	knownPeers := []protocol.PeerInfo{}
	n.mu.RLock()
	ids := make([]string, 0, len(n.knownPeers))
	for id := range n.knownPeers {
		if id == n.ID {
			continue
		}
		if len(n.routes[id]) == 0 {
			continue
		}
		if peerID != "" {
			if _, routeUsesPeer := n.routes[id][peerID]; routeUsesPeer && len(n.routes[id]) == 1 {
				continue
			}
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	if len(ids) > n.KnownPeersLimit {
		ids = ids[:n.KnownPeersLimit]
	}
	for _, id := range ids {
		knownPeers = append(knownPeers, protocol.PeerInfo{NodeID: id, Nick: n.knownPeers[id]})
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

// sendHandshakeTo envía siempre el handshake al peer y recuerda lo anunciado.
func (n *Node) sendHandshakeTo(p *peer.Peer) {
	msg, content := n.buildHandshakeFor(p.ID)
	n.hsMu.Lock()
	n.hsLastSent[p.ID] = content
	n.hsMu.Unlock()
	p.Send(msg)
}

// scheduleHandshakeBroadcast avisa que cambiaron las rutas o el nick. Si la
// última ronda fue hace más de HandshakeInterval sale ya; si no, al cumplirse
// el intervalo, con todos los cambios acumulados en una sola ronda.
func (n *Node) scheduleHandshakeBroadcast() {
	if n.HandshakeInterval <= 0 {
		n.flushHandshakes()
		return
	}
	n.hsMu.Lock()
	defer n.hsMu.Unlock()
	if n.hsTimer != nil {
		return // ya hay una ronda pendiente: este cambio sale en ella
	}
	wait := n.HandshakeInterval - time.Since(n.hsLastFlush)
	if wait < 0 {
		wait = 0
	}
	n.hsTimer = time.AfterFunc(wait, func() {
		n.hsMu.Lock()
		n.hsTimer = nil
		n.hsLastFlush = time.Now()
		n.hsMu.Unlock()
		n.flushHandshakes()
	})
}

// flushHandshakes manda a cada vecino su handshake solo si cambió lo que se
// le anuncia desde el último envío: los repetidos no aportan nada.
func (n *Node) flushHandshakes() {
	n.mu.RLock()
	peers := make([]*peer.Peer, 0, len(n.peers))
	for _, p := range n.peers {
		peers = append(peers, p)
	}
	n.mu.RUnlock()

	for _, p := range peers {
		msg, content := n.buildHandshakeFor(p.ID)
		n.hsMu.Lock()
		same := n.hsLastSent[p.ID] == content
		if !same {
			n.hsLastSent[p.ID] = content
		}
		n.hsMu.Unlock()
		if !same {
			go p.Send(msg)
		}
	}
}

func (n *Node) CreateChatMessage(text string) protocol.Message {
	payload, _ := json.Marshal(protocol.ChatPayload{
		Message: text,
	})

	return protocol.Message{
		ID:        uuid.New().String(),
		Type:      "chat",
		FromID:    n.ID,
		FromNick:  n.Nick,
		Timestamp: time.Now().Unix(),
		TTL:       DefaultTTL,
		Payload:   payload,
	}
}

func (n *Node) CreateAck(messageID, toID string) protocol.Message {
	payload, _ := json.Marshal(protocol.AckPayload{
		MessageID: messageID,
	})

	return protocol.Message{
		ID:        uuid.New().String(),
		Type:      "ack",
		FromID:    n.ID,
		FromNick:  n.Nick,
		ToID:      &toID,
		Timestamp: time.Now().Unix(),
		Payload:   payload,
	}
}

func (n *Node) updateRoutesFromHandshake(fromPeer *peer.Peer, payload protocol.HandshakePayload) {
	n.mu.Lock()
	changed := n.addRouteLocked(fromPeer.ID, fromPeer.ID)
	snapshotComplete := len(payload.KnownPeers) < n.KnownPeersLimit
	advertised := make(map[string]struct{}, len(payload.KnownPeers))
	ads := n.adverts[fromPeer.ID]
	if ads == nil || snapshotComplete {
		ads = make(map[string]string, len(payload.KnownPeers))
		n.adverts[fromPeer.ID] = ads
	}
	now := time.Now()
	for _, info := range payload.KnownPeers {
		if info.NodeID == n.ID || info.NodeID == fromPeer.ID {
			continue
		}
		advertised[info.NodeID] = struct{}{}
		ads[info.NodeID] = info.Nick
		if _, exists := n.peers[info.NodeID]; exists {
			continue
		}
		if until, held := n.holdDown[info.NodeID]; held && now.Before(until) {
			// Se aplica al vencer el hold-down si el vecino lo sigue anunciando.
			continue
		}
		if len(n.routes[info.NodeID]) == 0 && len(n.routes) >= n.RoutesLimit {
			// skip adding more routes when limit reached
			continue
		}
		changed = n.addRouteLocked(info.NodeID, fromPeer.ID) || changed
		if info.Nick != "" && n.knownPeers[info.NodeID] != info.Nick {
			n.knownPeers[info.NodeID] = info.Nick
			changed = true
		}
	}
	if snapshotComplete {
		for id, nextHops := range n.routes {
			if id == fromPeer.ID {
				continue
			}
			if _, stillKnown := advertised[id]; stillKnown {
				continue
			}
			if _, learnedViaPeer := nextHops[fromPeer.ID]; !learnedViaPeer {
				continue
			}
			delete(nextHops, fromPeer.ID)
			if len(nextHops) == 0 {
				delete(n.routes, id)
				if _, connected := n.peers[id]; !connected {
					delete(n.knownPeers, id)
				}
				n.holdDownLocked(id)
			}
			changed = true
		}
	}
	n.mu.Unlock()

	if changed {
		n.Events <- Event{Type: "peers"}
		n.scheduleHandshakeBroadcast()
	}
}

// holdDownLocked pone en hold-down un destino que se quedó sin rutas.
// Requiere n.mu tomado.
func (n *Node) holdDownLocked(dest string) {
	if n.RouteHoldDown <= 0 || dest == n.ID {
		return
	}
	if _, connected := n.peers[dest]; connected {
		return
	}
	n.holdDown[dest] = time.Now().Add(n.RouteHoldDown)
	time.AfterFunc(n.RouteHoldDown, func() { n.releaseHoldDown(dest) })
}

// releaseHoldDown termina el hold-down de un destino e instala las rutas que
// los vecinos siguen anunciando. Sin esto, una ruta legítima ignorada durante
// el hold-down no volvería, porque los vecinos no repiten handshakes iguales.
func (n *Node) releaseHoldDown(dest string) {
	n.mu.Lock()
	until, held := n.holdDown[dest]
	if !held || time.Now().Before(until) {
		// Ya se levantó, o se renovó y otro temporizador se encarga.
		n.mu.Unlock()
		return
	}
	delete(n.holdDown, dest)
	changed := false
	for peerID, ads := range n.adverts {
		nick, ok := ads[dest]
		if !ok {
			continue
		}
		if _, connected := n.peers[peerID]; !connected {
			continue
		}
		if len(n.routes[dest]) == 0 && len(n.routes) >= n.RoutesLimit {
			continue
		}
		changed = n.addRouteLocked(dest, peerID) || changed
		if nick != "" && n.knownPeers[dest] == "" {
			n.knownPeers[dest] = nick
		}
	}
	n.mu.Unlock()

	if changed {
		n.Events <- Event{Type: "peers"}
		n.scheduleHandshakeBroadcast()
	}
}

func (n *Node) RecordHistory(msg protocol.Message) {
	n.mu.Lock()
	defer n.mu.Unlock()

	n.history = append(n.history, msg)
}

func (n *Node) History() []protocol.Message {
	n.mu.RLock()
	defer n.mu.RUnlock()

	historyCopy := make([]protocol.Message, len(n.history))
	copy(historyCopy, n.history)
	return historyCopy
}
