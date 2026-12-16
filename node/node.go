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
	// Hops es la distancia en saltos por la mejor ruta (1 para un directo).
	Hops int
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
	routes          map[string]map[string]int // destino -> siguiente salto -> saltos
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
	// UpdateInterval es el tiempo mínimo entre dos rondas de anuncios
	// (handshakes y routes) a los vecinos. El primer cambio con la red quieta
	// sale enseguida; los que llegan dentro del intervalo se agrupan en la
	// ronda siguiente. 0 = sin límite, una ronda por cambio.
	UpdateInterval time.Duration
	// PeerEventInterval es el tiempo mínimo entre dos eventos "peers" a la
	// interfaz. El primer cambio avisa enseguida; los que llegan dentro del
	// intervalo salen juntos en un solo evento. 0 = un evento por cambio.
	PeerEventInterval time.Duration

	adverts      map[string]map[string]advert // peerID -> destino -> lo último que anunció
	routeCapable map[string]bool              // vecinos que hablan el mensaje "routes"

	evMu     sync.Mutex
	evTimer  *time.Timer
	evLastAt time.Time

	hsMu        sync.Mutex
	hsTimer     *time.Timer
	hsLastFlush time.Time
	hsLastSent  map[string]string     // peerID -> contenido firmado del último handshake enviado
	rtSync      map[string]*routeSync // peerID -> lo último que se le anunció por "routes"
}

func shortID(id string) string {
	if len(id) <= 6 {
		return id
	}
	return id[:6]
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
		routes:            make(map[string]map[string]int),
		knownPeers:        make(map[string]string),
		history:           make([]protocol.Message, 0),
		MaxPeers:          50,
		MessageRateLimit:  20,
		ControlRateLimit:  50,
		RateWindow:        time.Second,
		KnownPeersLimit:   100,
		RoutesLimit:       500,
		UpdateInterval:    100 * time.Millisecond,
		PeerEventInterval: 100 * time.Millisecond,
		adverts:           make(map[string]map[string]advert),
		routeCapable:      make(map[string]bool),
		hsLastSent:        make(map[string]string),
		rtSync:            make(map[string]*routeSync),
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

	// El handshake sale antes de empezar a leer: así es siempre lo primero que
	// recibe el otro lado, antes que cualquier "routes" nuestro.
	p.Send(n.CreateHandshake())
	go p.ReadLoop()
}

func (n *Node) Connect(addr string) error {
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		return err
	}

	p := peer.NewPeer(conn, n)
	n.ConfigurePeer(p)

	// El handshake sale antes de empezar a leer (ver handleNewConnection).
	p.Send(n.CreateHandshake())
	go p.ReadLoop()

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
			Hops:      1,
		})
	}
	for id := range n.routes {
		if _, connected := n.peers[id]; connected || id == n.ID {
			continue
		}
		nick := n.knownPeers[id]
		if nick == "" {
			nick = shortID(id)
		}
		// La misma elección que routeForExcluding: la mejor ruta disponible.
		via, hops, _ := n.bestRouteLocked(id, "")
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
			Hops:        hops,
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
	if p.Nick != "" {
		n.knownPeers[p.ID] = p.Nick
	}
	n.recomputeRoutesLocked()
	n.mu.Unlock()

	// Informar al resto de peers sobre este nuevo vecino para mejorar el enrutamiento.
	n.scheduleRouteBroadcast()
	n.Events <- Event{Type: "system", Data: p.Nick + " conectado"}
}

func (n *Node) RemovePeer(id string) {
	n.mu.Lock()
	p, ok := n.peers[id]
	if ok {
		delete(n.peers, id)
		delete(n.adverts, id)
		delete(n.routeCapable, id)
		n.recomputeRoutesLocked()
	}
	n.mu.Unlock()

	if ok {
		n.hsMu.Lock()
		delete(n.hsLastSent, id)
		delete(n.rtSync, id)
		n.hsMu.Unlock()
		n.notifyPeersChanged()
		n.scheduleRouteBroadcast()
	}

	if ok && p != nil && p.Nick != "" {
		n.Events <- Event{Type: "system", Data: p.Nick + " desconectado"}
	}
}

// notifyPeersChanged avisa a la interfaz que cambió la lista de peers. Si el
// último aviso fue hace más de PeerEventInterval, avisa ya; si no, programa un
// único aviso al cumplirse el intervalo. La interfaz lee la lista al procesar
// el evento, así que siempre muestra el último estado.
func (n *Node) notifyPeersChanged() {
	if n.PeerEventInterval <= 0 {
		n.Events <- Event{Type: "peers"}
		return
	}
	n.evMu.Lock()
	if n.evTimer != nil {
		n.evMu.Unlock()
		return // ya hay un aviso pendiente que cubre este cambio
	}
	wait := n.PeerEventInterval - time.Since(n.evLastAt)
	if wait <= 0 {
		n.evLastAt = time.Now()
		n.evMu.Unlock()
		n.Events <- Event{Type: "peers"}
		return
	}
	n.evTimer = time.AfterFunc(wait, func() {
		n.evMu.Lock()
		n.evTimer = nil
		n.evLastAt = time.Now()
		n.evMu.Unlock()
		n.Events <- Event{Type: "peers"}
	})
	n.evMu.Unlock()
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

		// Un vecino que anuncia "routes" no necesita KnownPeers: se marca antes
		// de AddPeer para que ninguna ronda le mande la lista completa.
		capable := msg.HasCap(protocol.CapRoutes)
		if capable {
			n.mu.Lock()
			n.routeCapable[p.ID] = true
			n.mu.Unlock()
			// Ya nos identificó con nuestro handshake inicial y las rutas van
			// por "routes": no hace falta un segundo handshake. Se marca antes
			// de AddPeer para que la ronda que dispara no se lo mande.
			n.markHandshakeSent(p)
		}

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

		if !capable {
			// Nodo viejo: necesita nuestra lista de peers en el handshake.
			n.sendHandshakeTo(p)
		}
		// Anuncio inicial de rutas: un nodo viejo lo ignora; uno nuevo nos
		// marca como capaces y deja de leer KnownPeers en los handshakes.
		n.syncRoutesTo(p)

		// Lo que llegó antes del handshake se procesa ahora, en orden.
		early := p.Early
		p.Early = nil
		for _, m := range early {
			n.HandleMessage(p, m)
		}

	case "routes":
		if !p.Identified {
			// Llegó antes del handshake: se aplica al identificar al peer.
			// Perderlo dejaría incompleta la base de los deltas siguientes.
			if len(p.Early) < maxEarlyMessages {
				p.Early = append(p.Early, msg)
			}
			return
		}
		var payload protocol.RoutesPayload
		if err := json.Unmarshal(msg.Payload, &payload); err != nil {
			fmt.Printf("invalid routes payload from %v: %v\n", p.ID, err)
			return
		}
		n.updateRoutesFromAdvert(p, payload)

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
		if _, ok := n.routeForExcluding(msg.FromID, ""); ok {
			n.SendTo(msg.FromID, ack)
		} else {
			// Sin ruta al origen (puede pasar si nos lo trajo un nodo viejo, que
			// no reenvía lo que aprende): el ACK vuelve por el vecino que
			// entregó el DM, que sí sabe llegar.
			ack.TTL = DefaultTTL
			n.sendMessageToPeer(p, ack)
		}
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

// maxEarlyMessages limita cuántos "routes" se guardan de un peer que todavía
// no mandó su handshake.
const maxEarlyMessages = 8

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

	for id := range n.routes {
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
		via, hops, ok := n.bestRouteLocked(id, "")
		if !ok {
			continue
		}
		list = append(list, fmt.Sprintf("%s (%s) — indirect vía %s, %d saltos", shortID(id), nick, shortID(via), hops))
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

	n.scheduleRouteBroadcast()
	n.Events <- Event{Type: "system", Data: "Nick actualizado a " + newNick}
}

// CreateHandshake arma el handshake inicial de una conexión. Todavía no se
// sabe quién está del otro lado, así que va sin KnownPeers y anuncia que este
// nodo entiende "routes". A un nodo viejo la lista le llega en el handshake
// siguiente, después de identificarlo.
func (n *Node) CreateHandshake() protocol.Message {
	msg := n.createHandshakeFor("")
	msg.Caps = []string{protocol.CapRoutes}
	return msg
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
