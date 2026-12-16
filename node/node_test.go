package node

import (
	"encoding/json"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	"p2p-chat/peer"
	"p2p-chat/protocol"
)

func connectTestPeers(t *testing.T, left, right *Node) (*peer.Peer, *peer.Peer) {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for test peers: %v", err)
	}
	defer listener.Close()

	accepted := make(chan net.Conn, 1)
	acceptErr := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			acceptErr <- err
			return
		}
		accepted <- conn
	}()

	leftConn, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatalf("dial test peer: %v", err)
	}
	var rightConn net.Conn
	select {
	case rightConn = <-accepted:
	case err := <-acceptErr:
		leftConn.Close()
		t.Fatalf("accept test peer: %v", err)
	case <-time.After(2 * time.Second):
		leftConn.Close()
		t.Fatal("accept test peer timed out")
	}

	leftPeer := peer.NewPeer(leftConn, left)
	rightPeer := peer.NewPeer(rightConn, right)
	leftPeer.RateLimit = 1000
	rightPeer.RateLimit = 1000
	leftPeer.RateWindow = time.Second
	rightPeer.RateWindow = time.Second

	// Como el nodo real: el handshake sale antes de empezar a leer.
	leftPeer.Send(left.CreateHandshake())
	rightPeer.Send(right.CreateHandshake())

	go leftPeer.ReadLoop()
	go rightPeer.ReadLoop()

	waitFor(t, 2*time.Second, func() bool {
		return hasPeer(left, right.ID) && hasPeer(right, left.ID)
	})

	return leftPeer, rightPeer
}

func hasPeer(n *Node, id string) bool {
	n.mu.RLock()
	defer n.mu.RUnlock()
	_, ok := n.peers[id]
	return ok
}

func waitFor(t *testing.T, timeout time.Duration, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition was not satisfied before timeout")
}

func closeTestPeers(peers ...*peer.Peer) {
	for _, p := range peers {
		if p != nil {
			p.Close()
		}
	}
}

func TestHandshakeEstablishesPeerAndSharedKey(t *testing.T) {
	alice := NewNode("node-alice", "Alice")
	bob := NewNode("node-bob", "Bob")

	leftPeer, rightPeer := connectTestPeers(t, alice, bob)
	defer closeTestPeers(leftPeer, rightPeer)

	alice.mu.RLock()
	alicePeer := alice.peers[bob.ID]
	alice.mu.RUnlock()
	bob.mu.RLock()
	bobPeer := bob.peers[alice.ID]
	bob.mu.RUnlock()

	if alicePeer == nil || bobPeer == nil {
		t.Fatal("expected both nodes to register the connected peer")
	}
	if !alicePeer.Identified || !bobPeer.Identified {
		t.Fatal("expected both peers to complete identification")
	}
	if len(alicePeer.SharedKey) == 0 || len(bobPeer.SharedKey) == 0 {
		t.Fatal("expected handshake to establish shared keys")
	}
	if string(alicePeer.SharedKey) != string(bobPeer.SharedKey) {
		t.Fatal("expected both peers to derive the same shared key")
	}
}

func TestDirectedMessageRoutesThroughIntermediateNode(t *testing.T) {
	alice := NewNode("node-alice", "Alice")
	bob := NewNode("node-bob", "Bob")
	carol := NewNode("node-carol", "Carol")

	abLeft, abRight := connectTestPeers(t, alice, bob)
	bcLeft, bcRight := connectTestPeers(t, bob, carol)
	defer closeTestPeers(abLeft, abRight, bcLeft, bcRight)
	routed := false
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		bob.mu.RLock()
		_, bobKnowsCarol := bob.peers[carol.ID]
		bob.mu.RUnlock()
		alice.mu.RLock()
		nextHops := alice.routes[carol.ID]
		_, viaBob := nextHops[bob.ID]
		aliceKnowsCarol := len(nextHops) > 0
		alice.mu.RUnlock()
		if bobKnowsCarol && aliceKnowsCarol && viaBob {
			routed = true
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !routed {
		bob.mu.RLock()
		bobPeers := make([]string, 0, len(bob.peers))
		for id := range bob.peers {
			bobPeers = append(bobPeers, id)
		}
		bob.mu.RUnlock()
		alice.mu.RLock()
		aliceRoutes := map[string][]string{}
		for id, nextHops := range alice.routes {
			for via := range nextHops {
				aliceRoutes[id] = append(aliceRoutes[id], via)
			}
		}
		alice.mu.RUnlock()
		t.Fatalf("routing did not converge: bob peers=%v, alice routes=%v", bobPeers, aliceRoutes)
	}

	var carolPeer *PeerInfo
	for _, info := range alice.ListPeersConnect() {
		if info.ID == carol.ID {
			carolPeer = &info
			break
		}
	}
	if carolPeer == nil {
		t.Fatal("expected indirect peer Carol in the structured peer list")
	}
	if carolPeer.Connected {
		t.Fatal("expected Carol to be marked as indirect, not directly connected")
	}
	if carolPeer.Nick != carol.Nick {
		t.Fatalf("expected Carol's nickname %q, got %q", carol.Nick, carolPeer.Nick)
	}

	message := alice.CreateChatMessage("mensaje enrutado")
	message.ToID = stringPtr(carol.ID)
	alice.SendTo(carol.ID, message)

	waitFor(t, 2*time.Second, func() bool {
		for _, received := range carol.History() {
			if received.ID == message.ID && received.FromID == alice.ID {
				return true
			}
		}
		return false
	})
}

func TestIndirectPeerRouteWithdrawalPropagatesToNeighbors(t *testing.T) {
	alice := NewNode("node-alice-withdrawal", "Alice")
	bob := NewNode("node-bob-withdrawal", "Bob")
	carol := NewNode("node-carol-withdrawal", "Carol")

	abAlice, abBob := connectTestPeers(t, alice, bob)
	bcBob, bcCarol := connectTestPeers(t, bob, carol)
	defer closeTestPeers(abAlice, abBob, bcBob, bcCarol)

	waitFor(t, 2*time.Second, func() bool {
		for _, info := range alice.ListPeersConnect() {
			if info.ID == carol.ID && !info.Connected {
				return true
			}
		}
		return false
	})

	closeTestPeers(bcBob, bcCarol)

	waitFor(t, 2*time.Second, func() bool {
		alice.mu.RLock()
		_, hasRoute := alice.routes[carol.ID]
		alice.mu.RUnlock()
		return !hasRoute
	})

	for _, info := range alice.ListPeersConnect() {
		if info.ID == carol.ID {
			t.Fatal("expected disconnected indirect peer to be removed from the peer list")
		}
	}
}

func TestRouteWithdrawalConvergesAcrossCycle(t *testing.T) {
	alice := NewNode("node-alice-cycle-withdrawal", "Alice")
	bob := NewNode("node-bob-cycle-withdrawal", "Bob")
	carol := NewNode("node-carol-cycle-withdrawal", "Carol")
	dave := NewNode("node-dave-cycle-withdrawal", "Dave")

	abAlice, abBob := connectTestPeers(t, alice, bob)
	bcBob, bcCarol := connectTestPeers(t, bob, carol)
	caCarol, caAlice := connectTestPeers(t, carol, alice)
	cdCarol, cdDave := connectTestPeers(t, carol, dave)
	defer closeTestPeers(abAlice, abBob, bcBob, bcCarol, caCarol, caAlice, cdCarol, cdDave)

	waitFor(t, 2*time.Second, func() bool {
		return hasRouteVia(alice, dave.ID, carol.ID) &&
			hasRouteVia(bob, dave.ID, carol.ID) &&
			hasRouteVia(alice, dave.ID, bob.ID) &&
			hasRouteVia(bob, dave.ID, alice.ID)
	})

	closeTestPeers(cdCarol, cdDave)

	waitFor(t, 2*time.Second, func() bool {
		alice.mu.RLock()
		_, aliceHasDave := alice.routes[dave.ID]
		alice.mu.RUnlock()
		bob.mu.RLock()
		_, bobHasDave := bob.routes[dave.ID]
		bob.mu.RUnlock()
		carol.mu.RLock()
		_, carolHasDave := carol.routes[dave.ID]
		carol.mu.RUnlock()
		return !aliceHasDave && !bobHasDave && !carolHasDave
	})
}

func TestAlternateRouteKeepsDeliveryAvailableAfterLinkFailure(t *testing.T) {
	alice := NewNode("node-alice-diamond", "Alice")
	bob := NewNode("node-bob-diamond", "Bob")
	carol := NewNode("node-carol-diamond", "Carol")
	dave := NewNode("node-dave-diamond", "Dave")

	abAlice, abBob := connectTestPeers(t, alice, bob)
	bdBob, bdDave := connectTestPeers(t, bob, dave)
	acAlice, acCarol := connectTestPeers(t, alice, carol)
	cdCarol, cdDave := connectTestPeers(t, carol, dave)
	defer closeTestPeers(abAlice, abBob, bdBob, bdDave, acAlice, acCarol, cdCarol, cdDave)

	waitFor(t, 2*time.Second, func() bool {
		return hasRouteVia(alice, dave.ID, bob.ID) && hasRouteVia(alice, dave.ID, carol.ID)
	})

	closeTestPeers(bdBob, bdDave)
	waitFor(t, 2*time.Second, func() bool {
		return !hasRouteVia(alice, dave.ID, bob.ID) && hasRouteVia(alice, dave.ID, carol.ID)
	})

	message := alice.CreateChatMessage("mensaje por ruta alternativa")
	message.ToID = stringPtr(dave.ID)
	alice.SendTo(dave.ID, message)

	waitFor(t, 2*time.Second, func() bool {
		for _, received := range dave.History() {
			if received.ID == message.ID {
				return true
			}
		}
		return false
	})
	waitFor(t, 2*time.Second, func() bool {
		alice.mu.RLock()
		_, pending := alice.pendingMessages[message.ID]
		alice.mu.RUnlock()
		return !pending
	})
}

func TestBroadcastIsDeliveredOnceAcrossCycle(t *testing.T) {
	alice := NewNode("node-alice-cycle-broadcast", "Alice")
	bob := NewNode("node-bob-cycle-broadcast", "Bob")
	carol := NewNode("node-carol-cycle-broadcast", "Carol")

	abAlice, abBob := connectTestPeers(t, alice, bob)
	bcBob, bcCarol := connectTestPeers(t, bob, carol)
	caCarol, caAlice := connectTestPeers(t, carol, alice)
	defer closeTestPeers(abAlice, abBob, bcBob, bcCarol, caCarol, caAlice)

	message := alice.CreateChatMessage("broadcast en ciclo")
	alice.Broadcast(message, "")

	waitFor(t, 2*time.Second, func() bool {
		return countMessage(bob.History(), message.ID) == 1 &&
			countMessage(carol.History(), message.ID) == 1
	})
	time.Sleep(50 * time.Millisecond)
	if got := countMessage(bob.History(), message.ID); got != 1 {
		t.Fatalf("expected Bob to record the broadcast once, got %d", got)
	}
	if got := countMessage(carol.History(), message.ID); got != 1 {
		t.Fatalf("expected Carol to record the broadcast once, got %d", got)
	}
}

func TestAlternateRouteIsRetainedWhenAnotherNextHopDisconnects(t *testing.T) {
	n := NewNode("node-local-routes", "Local")
	closePipes := addPipePeers(n, "node-peer-one", "node-peer-two")
	defer closePipes()

	n.mu.Lock()
	n.adverts["node-peer-one"] = map[string]advert{"destination": {Nick: "Destination", Hops: 1}}
	n.adverts["node-peer-two"] = map[string]advert{"destination": {Nick: "Destination", Hops: 1}}
	n.recomputeRoutesLocked()
	n.mu.Unlock()

	n.RemovePeer("node-peer-one")

	n.mu.RLock()
	nextHops := make(map[string]int, len(n.routes["destination"]))
	for nextHop, hops := range n.routes["destination"] {
		nextHops[nextHop] = hops
	}
	n.mu.RUnlock()
	if len(nextHops) != 1 || nextHops["node-peer-two"] != 2 {
		t.Fatalf("expected only the 2-hop route via peer-two to remain, got %v", nextHops)
	}
}

func TestRouteUpdatesNotifyPeerListListeners(t *testing.T) {
	n := NewNode("node-local", "Local")
	via := &peer.Peer{ID: "node-via", Nick: "Via"}
	n.updateRoutesFromHandshake(via, protocol.HandshakePayload{
		KnownPeers: []protocol.PeerInfo{
			{NodeID: "node-remote", Nick: "Remote"},
		},
	})

	select {
	case event := <-n.Events:
		if event.Type != "peers" {
			t.Fatalf("expected peers event, got %q", event.Type)
		}
	default:
		t.Fatal("expected a peer-list refresh event after discovering an indirect peer")
	}

	infos := n.ListPeersConnect()
	if len(infos) != 2 {
		t.Fatalf("expected direct and indirect peers, got %+v", infos)
	}
	for _, info := range infos {
		if info.ID == "node-remote" && info.Connected {
			t.Fatal("expected discovered route to be marked indirect")
		}
	}
}

func TestIncompleteHandshakeSnapshotDoesNotWithdrawRoutes(t *testing.T) {
	n := NewNode("node-local-snapshot", "Local")
	n.KnownPeersLimit = 1
	via := &peer.Peer{ID: "node-via", Nick: "Via"}
	n.mu.Lock()
	n.adverts[via.ID] = map[string]advert{"node-existing": {Nick: "Existing", Hops: legacyAdvertHops}}
	n.recomputeRoutesLocked()
	n.mu.Unlock()

	n.updateRoutesFromHandshake(via, protocol.HandshakePayload{
		KnownPeers: []protocol.PeerInfo{
			{NodeID: "node-advertised", Nick: "Advertised"},
		},
	})

	if !hasRouteVia(n, "node-existing", via.ID) {
		t.Fatal("expected a truncated peer snapshot to preserve unlisted routes")
	}
}

func hasRouteVia(n *Node, destination, nextHop string) bool {
	n.mu.RLock()
	defer n.mu.RUnlock()
	_, ok := n.routes[destination][nextHop]
	return ok
}

func countMessage(messages []protocol.Message, id string) int {
	count := 0
	for _, message := range messages {
		if message.ID == id {
			count++
		}
	}
	return count
}

func stringPtr(value string) *string {
	return &value
}

func TestRecordHistoryIsSafeUnderConcurrency(t *testing.T) {
	n := NewNode("node-history", "History")
	const messages = 500

	var wg sync.WaitGroup
	for i := 0; i < messages; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			n.RecordHistory(protocol.Message{ID: string(rune(i + 1))})
		}(i)
	}
	wg.Wait()

	if got := len(n.History()); got != messages {
		t.Fatalf("expected %d history entries, got %d", messages, got)
	}
}

func TestListPeersConnectReportsEncryptionAndNextHop(t *testing.T) {
	n := NewNode("node-local", "Local")
	via := &peer.Peer{ID: "node-via", Nick: "Via", SharedKey: []byte("0123456789abcdef0123456789abcdef")}
	n.mu.Lock()
	n.peers[via.ID] = via
	n.routes[via.ID] = map[string]int{via.ID: 1}
	// node-gone ofrece menos saltos pero no está conectado: se ignora.
	n.routes["node-remote"] = map[string]int{via.ID: 3, "node-gone": 2}
	n.knownPeers["node-remote"] = "Remote"
	n.mu.Unlock()

	infos := n.ListPeersConnect()
	if len(infos) != 2 {
		t.Fatalf("expected two peers, got %+v", infos)
	}
	for _, info := range infos {
		switch info.ID {
		case via.ID:
			if !info.Connected || !info.Encrypted || info.NextHop != "" || info.Hops != 1 {
				t.Fatalf("unexpected direct peer info: %+v", info)
			}
		case "node-remote":
			if info.Connected || info.Encrypted || info.NextHop != via.ID || info.NextHopNick != "Via" || info.Hops != 3 {
				t.Fatalf("unexpected indirect peer info: %+v", info)
			}
		default:
			t.Fatalf("unexpected peer %+v", info)
		}
	}
}

func TestRoutedMessageRespectsTTL(t *testing.T) {
	alice := NewNode("node-alice-ttl", "Alice")
	bob := NewNode("node-bob-ttl", "Bob")
	carol := NewNode("node-carol-ttl", "Carol")

	abLeft, abRight := connectTestPeers(t, alice, bob)
	bcLeft, bcRight := connectTestPeers(t, bob, carol)
	defer closeTestPeers(abLeft, abRight, bcLeft, bcRight)
	waitFor(t, 2*time.Second, func() bool { return hasRouteVia(alice, carol.ID, bob.ID) })

	received := func(id string) bool {
		for _, msg := range carol.History() {
			if msg.ID == id {
				return true
			}
		}
		return false
	}

	// Alice → Bob → Carol son 2 saltos: con TTL 1 Bob no debe reenviarlo.
	expired := alice.CreateChatMessage("sin TTL suficiente")
	expired.TTL = 1
	expired.ToID = stringPtr(carol.ID)
	alice.SendTo(carol.ID, expired)

	// Con TTL 2 alcanza justo.
	enough := alice.CreateChatMessage("TTL justo")
	enough.TTL = 2
	enough.ToID = stringPtr(carol.ID)
	alice.SendTo(carol.ID, enough)

	waitFor(t, 2*time.Second, func() bool { return received(enough.ID) })
	time.Sleep(100 * time.Millisecond) // margen para un reenvío tardío del expirado
	if received(expired.ID) {
		t.Fatal("expected a message with TTL 1 not to cross two hops")
	}
}

func TestFloodForwardingDecrementsTTLOncePerHop(t *testing.T) {
	n := NewNode("node-flood", "Flood")
	var readers []net.Conn
	for _, id := range []string{"peer-a", "peer-b", "peer-c"} {
		local, remote := net.Pipe()
		readers = append(readers, remote)
		n.peers[id] = &peer.Peer{ID: id, Conn: local, Identified: true}
	}
	defer func() {
		for _, c := range readers {
			c.Close()
		}
	}()

	msg := n.CreateChatMessage("sin ruta conocida")
	msg.TTL = 5
	msg.ToID = stringPtr("node-unknown")
	n.forwardMessage(msg, "")

	for i, c := range readers {
		c.SetReadDeadline(time.Now().Add(2 * time.Second))
		var got protocol.Message
		if err := json.NewDecoder(c).Decode(&got); err != nil {
			t.Fatalf("peer %d did not receive the flooded message: %v", i, err)
		}
		if got.TTL != 4 {
			t.Fatalf("peer %d received TTL %d, want 4 for every neighbor", i, got.TTL)
		}
	}
}

// handshakeCounter lee handshakes de un extremo de pipe y los cuenta.
type handshakeCounter struct {
	mu   sync.Mutex
	last protocol.HandshakePayload
	n    int
}

func (c *handshakeCounter) read(conn net.Conn) {
	dec := json.NewDecoder(conn)
	for {
		var msg protocol.Message
		if err := dec.Decode(&msg); err != nil {
			return
		}
		if msg.Type != "handshake" {
			continue
		}
		var payload protocol.HandshakePayload
		_ = json.Unmarshal(msg.Payload, &payload)
		c.mu.Lock()
		c.n++
		c.last = payload
		c.mu.Unlock()
	}
}

func (c *handshakeCounter) get() (int, protocol.HandshakePayload) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n, c.last
}

func TestHandshakeBroadcastIsThrottledAndDeduplicated(t *testing.T) {
	n := NewNode("node-debounce", "Debounce")
	n.UpdateInterval = 100 * time.Millisecond

	counters := map[string]*handshakeCounter{}
	var conns []net.Conn
	for _, id := range []string{"peer-listener", "peer-source"} {
		local, remote := net.Pipe()
		conns = append(conns, local, remote)
		counters[id] = &handshakeCounter{}
		go counters[id].read(remote)
		n.peers[id] = &peer.Peer{ID: id, Conn: local, Identified: true}
		n.knownPeers[id] = id
	}
	n.adverts["peer-source"] = map[string]advert{}
	defer func() {
		for _, c := range conns {
			c.Close()
		}
	}()

	// Cinco cambios seguidos, como los que dispara una ráfaga de handshakes.
	for _, dest := range []string{"d1", "d2", "d3", "d4", "d5"} {
		n.mu.Lock()
		n.adverts["peer-source"][dest] = advert{Nick: dest, Hops: 1}
		n.recomputeRoutesLocked()
		n.mu.Unlock()
		n.scheduleRouteBroadcast()
	}

	listener := counters["peer-listener"]
	waitFor(t, 2*time.Second, func() bool { count, _ := listener.get(); return count > 0 })
	time.Sleep(250 * time.Millisecond)
	// El primer cambio sale enseguida y los otros cuatro juntos en la ronda
	// siguiente: como mucho 2 handshakes, el último con todo.
	count, last := listener.get()
	if count < 1 || count > 2 {
		t.Fatalf("expected the burst to produce at most 2 handshakes, got %d", count)
	}
	// 5 destinos + peer-source; split horizon no aplica porque la ruta no usa al oyente.
	if len(last.KnownPeers) != 6 {
		t.Fatalf("expected the single handshake to carry all 6 routes, got %d", len(last.KnownPeers))
	}

	// Sin cambios no se vuelve a mandar nada.
	n.scheduleRouteBroadcast()
	time.Sleep(250 * time.Millisecond)
	if again, _ := listener.get(); again != count {
		t.Fatalf("expected no handshake when nothing changed, got %d after %d", again, count)
	}
}

// addPipePeers conecta peers falsos por net.Pipe y descarta lo que reciben.
func addPipePeers(n *Node, ids ...string) func() {
	var conns []net.Conn
	n.mu.Lock()
	for _, id := range ids {
		local, remote := net.Pipe()
		conns = append(conns, local, remote)
		go (&handshakeCounter{}).read(remote)
		n.peers[id] = &peer.Peer{ID: id, Nick: id, Conn: local, Identified: true}
		n.knownPeers[id] = id
	}
	n.recomputeRoutesLocked()
	n.mu.Unlock()
	return func() {
		for _, c := range conns {
			c.Close()
		}
	}
}

func pipePeer(n *Node, id string) *peer.Peer {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.peers[id]
}

func TestShortestRouteWinsOverLowestID(t *testing.T) {
	n := NewNode("node-shortest", "Shortest")
	closePipes := addPipePeers(n, "peer-a", "peer-b")
	defer closePipes()

	n.updateRoutesFromAdvert(pipePeer(n, "peer-a"), protocol.RoutesPayload{Routes: []protocol.RouteEntry{{NodeID: "dest", Nick: "Dest", Hops: 4}}})
	n.updateRoutesFromAdvert(pipePeer(n, "peer-b"), protocol.RoutesPayload{Routes: []protocol.RouteEntry{{NodeID: "dest", Nick: "Dest", Hops: 1}}})

	via, ok := n.routeForExcluding("dest", "")
	if !ok || via != "peer-b" {
		t.Fatalf("expected the 2-hop route via peer-b, got %q (ok=%v)", via, ok)
	}
	// Sin peer-b queda la ruta larga como alternativa.
	if via, ok := n.routeForExcluding("dest", "peer-b"); !ok || via != "peer-a" {
		t.Fatalf("expected the alternate via peer-a, got %q (ok=%v)", via, ok)
	}
	for _, info := range n.ListPeersConnect() {
		if info.ID == "dest" && info.Hops != 2 {
			t.Fatalf("expected dest at 2 hops, got %+v", info)
		}
	}
}

func TestRoutesBeyondMaxHopsAreDropped(t *testing.T) {
	n := NewNode("node-maxhops", "Max")
	closePipes := addPipePeers(n, "peer-a")
	defer closePipes()

	n.updateRoutesFromAdvert(pipePeer(n, "peer-a"), protocol.RoutesPayload{Routes: []protocol.RouteEntry{
		{NodeID: "at-limit", Hops: MaxHops - 1},
		{NodeID: "too-far", Hops: MaxHops},
	}})

	if !hasRouteVia(n, "at-limit", "peer-a") {
		t.Fatalf("expected a route at exactly %d hops", MaxHops)
	}
	if hasRouteVia(n, "too-far", "peer-a") {
		t.Fatalf("expected routes over %d hops to be dropped", MaxHops)
	}
}

func TestAdvertisementAppliesSplitHorizon(t *testing.T) {
	n := NewNode("node-split", "Split")
	closePipes := addPipePeers(n, "peer-a", "peer-b")
	defer closePipes()

	n.mu.Lock()
	n.adverts["peer-a"] = map[string]advert{"only-via-a": {Hops: 1}, "both": {Hops: 1}}
	n.adverts["peer-b"] = map[string]advert{"both": {Hops: 3}}
	n.recomputeRoutesLocked()
	toA := n.advertisementLocked("peer-a")
	toB := n.advertisementLocked("peer-b")
	n.mu.Unlock()

	hops := func(entries []protocol.RouteEntry) map[string]int {
		out := map[string]int{}
		for _, e := range entries {
			out[e.NodeID] = e.Hops
		}
		return out
	}
	a, b := hops(toA), hops(toB)
	if _, ok := a["only-via-a"]; ok {
		t.Fatalf("a route learned only from peer-a must not be advertised back to it: %v", a)
	}
	if a["both"] != 4 {
		t.Fatalf("expected peer-a to get the alternate via peer-b (4 hops), got %v", a)
	}
	if _, ok := a["peer-a"]; ok {
		t.Fatalf("a peer must not be advertised to itself: %v", a)
	}
	if b["only-via-a"] != 2 || b["both"] != 2 || b["peer-a"] != 1 {
		t.Fatalf("unexpected advertisement to peer-b: %v", b)
	}
}

func TestHandshakeOmitsKnownPeersForRouteCapablePeers(t *testing.T) {
	n := NewNode("node-compat", "Compat")
	closePipes := addPipePeers(n, "peer-old", "peer-new")
	defer closePipes()

	decode := func(msg protocol.Message) protocol.HandshakePayload {
		var payload protocol.HandshakePayload
		if err := json.Unmarshal(msg.Payload, &payload); err != nil {
			t.Fatalf("decode handshake: %v", err)
		}
		return payload
	}
	if got := decode(n.createHandshakeFor("peer-old")).KnownPeers; len(got) != 1 {
		t.Fatalf("expected a legacy peer to receive KnownPeers, got %v", got)
	}

	n.updateRoutesFromAdvert(pipePeer(n, "peer-new"), protocol.RoutesPayload{})
	if got := decode(n.createHandshakeFor("peer-new")).KnownPeers; len(got) != 0 {
		t.Fatalf("expected no KnownPeers for a route-capable peer, got %v", got)
	}
	// Su KnownPeers ya no se usa: el anuncio "routes" manda.
	n.updateRoutesFromHandshake(pipePeer(n, "peer-new"), protocol.HandshakePayload{
		KnownPeers: []protocol.PeerInfo{{NodeID: "ghost", Nick: "Ghost"}},
	})
	if hasRouteVia(n, "ghost", "peer-new") {
		t.Fatal("expected KnownPeers from a route-capable peer to be ignored")
	}
}

func TestChainLearnsExactHopCountsUpToMaxHops(t *testing.T) {
	const length = MaxHops + 2 // n0 … n9: n9 queda a 9 saltos de n0
	nodes := make([]*Node, length)
	for i := range nodes {
		nodes[i] = NewNode(fmt.Sprintf("node-chain-%02d", i), fmt.Sprintf("C%d", i))
	}
	var peers []*peer.Peer
	for i := 0; i+1 < length; i++ {
		l, r := connectTestPeers(t, nodes[i], nodes[i+1])
		peers = append(peers, l, r)
	}
	defer closeTestPeers(peers...)

	first := nodes[0]
	hopsTo := func(id string) int {
		for _, info := range first.ListPeersConnect() {
			if info.ID == id {
				return info.Hops
			}
		}
		return 0
	}
	waitFor(t, 5*time.Second, func() bool { return hopsTo(nodes[MaxHops].ID) == MaxHops })
	for i := 1; i <= MaxHops; i++ {
		if got := hopsTo(nodes[i].ID); got != i {
			t.Fatalf("expected %s at %d hops, got %d", nodes[i].ID, i, got)
		}
	}
	time.Sleep(300 * time.Millisecond)
	if got := hopsTo(nodes[length-1].ID); got != 0 {
		t.Fatalf("expected the node %d hops away to stay unknown, got %d hops", length-1, got)
	}
}

func TestRoutesDeltaUpdatesAndWithdraws(t *testing.T) {
	n := NewNode("node-delta-in", "DeltaIn")
	closePipes := addPipePeers(n, "peer-a")
	defer closePipes()
	from := pipePeer(n, "peer-a")

	n.updateRoutesFromAdvert(from, protocol.RoutesPayload{Routes: []protocol.RouteEntry{
		{NodeID: "keep", Hops: 1}, {NodeID: "change", Hops: 1}, {NodeID: "drop", Hops: 1},
	}})
	n.updateRoutesFromAdvert(from, protocol.RoutesPayload{Delta: true, Routes: []protocol.RouteEntry{
		{NodeID: "change", Hops: 3},
		{NodeID: "drop", Hops: MaxHops},
		{NodeID: "new", Hops: 2},
	}})

	n.mu.RLock()
	got := map[string]int{}
	for dest, vias := range n.routes {
		got[dest] = vias["peer-a"]
	}
	n.mu.RUnlock()
	want := map[string]int{"peer-a": 1, "keep": 2, "change": 4, "new": 3}
	if len(got) != len(want) {
		t.Fatalf("routes = %v, want %v", got, want)
	}
	for dest, hops := range want {
		if got[dest] != hops {
			t.Fatalf("routes = %v, want %v", got, want)
		}
	}

	// Una tabla completa reemplaza todo lo anterior.
	n.updateRoutesFromAdvert(from, protocol.RoutesPayload{Routes: []protocol.RouteEntry{{NodeID: "only", Hops: 1}}})
	if hasRouteVia(n, "keep", "peer-a") || !hasRouteVia(n, "only", "peer-a") {
		t.Fatal("expected a full table to replace the previous advertisement")
	}
}

func TestSyncRoutesSendsFullThenOnlyChanges(t *testing.T) {
	n := NewNode("node-delta-out", "DeltaOut")
	closePipes := addPipePeers(n, "peer-source")
	defer closePipes()

	local, remote := net.Pipe()
	defer remote.Close()
	received := make(chan protocol.RoutesPayload, 10)
	go func() {
		dec := json.NewDecoder(remote)
		for {
			var msg protocol.Message
			if dec.Decode(&msg) != nil {
				return
			}
			if msg.Type == "routes" {
				var payload protocol.RoutesPayload
				_ = json.Unmarshal(msg.Payload, &payload)
				received <- payload
			}
		}
	}()
	listener := &peer.Peer{ID: "peer-listener", Conn: local, Identified: true}

	setAdverts := func(ads map[string]advert) {
		n.mu.Lock()
		n.adverts["peer-source"] = ads
		n.recomputeRoutesLocked()
		n.mu.Unlock()
	}
	next := func() protocol.RoutesPayload {
		select {
		case p := <-received:
			return p
		case <-time.After(2 * time.Second):
			t.Fatal("expected a routes message")
			return protocol.RoutesPayload{}
		}
	}

	setAdverts(map[string]advert{"d1": {Hops: 1}, "d2": {Hops: 1}, "d3": {Hops: 1}})
	go n.syncRoutesTo(listener)
	if first := next(); first.Delta || len(first.Routes) != 4 { // d1..d3 + peer-source
		t.Fatalf("expected the first message to be the full table, got %+v", first)
	}

	setAdverts(map[string]advert{"d1": {Hops: 1}, "d2": {Hops: 2}, "d3": {Hops: 1}})
	go n.syncRoutesTo(listener)
	delta := next()
	if !delta.Delta || len(delta.Routes) != 1 || delta.Routes[0].NodeID != "d2" || delta.Routes[0].Hops != 3 {
		t.Fatalf("expected a delta with only d2 at 3 hops, got %+v", delta)
	}

	setAdverts(map[string]advert{"d1": {Hops: 1}, "d2": {Hops: 2}})
	go n.syncRoutesTo(listener)
	withdrawal := next()
	if !withdrawal.Delta || len(withdrawal.Routes) != 1 || withdrawal.Routes[0].NodeID != "d3" || withdrawal.Routes[0].Hops != MaxHops {
		t.Fatalf("expected a delta withdrawing d3, got %+v", withdrawal)
	}

	go n.syncRoutesTo(listener)
	select {
	case p := <-received:
		t.Fatalf("expected nothing when the table did not change, got %+v", p)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestPeerEventsAreCoalesced(t *testing.T) {
	n := NewNode("node-events", "Events")
	n.PeerEventInterval = 100 * time.Millisecond

	var mu sync.Mutex
	count := 0
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case ev := <-n.Events:
				if ev.Type == "peers" {
					mu.Lock()
					count++
					mu.Unlock()
				}
			case <-stop:
				return
			}
		}
	}()
	get := func() int {
		mu.Lock()
		defer mu.Unlock()
		return count
	}

	// Una ráfaga de 50 cambios: el primero avisa ya y el resto sale junto.
	for i := 0; i < 50; i++ {
		n.notifyPeersChanged()
	}
	waitFor(t, time.Second, func() bool { return get() >= 1 })
	time.Sleep(300 * time.Millisecond)
	if got := get(); got != 2 {
		t.Fatalf("expected the burst to produce 2 events, got %d", got)
	}

	// Pasado el intervalo, un cambio aislado avisa enseguida.
	n.notifyPeersChanged()
	waitFor(t, 50*time.Millisecond, func() bool { return get() == 3 })
}

func TestInitialHandshakeIsLightAndAnnouncesRoutes(t *testing.T) {
	n := NewNode("node-initial", "Initial")
	closePipes := addPipePeers(n, "peer-x")
	defer closePipes()

	msg := n.CreateHandshake()
	if !msg.HasCap(protocol.CapRoutes) {
		t.Fatalf("expected the initial handshake to announce %q, got %v", protocol.CapRoutes, msg.Caps)
	}
	var payload protocol.HandshakePayload
	if err := json.Unmarshal(msg.Payload, &payload); err != nil {
		t.Fatalf("decode handshake: %v", err)
	}
	if len(payload.KnownPeers) != 0 {
		t.Fatalf("expected no KnownPeers in the initial handshake, got %v", payload.KnownPeers)
	}
}

// replyAfterIdentification conecta a n con un nodo remoto que solo manda su
// handshake inicial (con o sin caps) y devuelve los tipos de lo que n responde.
func replyAfterIdentification(t *testing.T, withCaps bool) []protocol.Message {
	t.Helper()
	n := NewNode("node-reply", "Reply")
	closePipes := addPipePeers(n, "peer-x")
	defer closePipes()

	remoteNode := NewNode("node-remote", "Remote")
	local, remote := net.Pipe()
	defer remote.Close()
	p := peer.NewPeer(local, n)
	p.RateLimit, p.ControlRateLimit = 1000, 1000
	go p.ReadLoop()

	hello := remoteNode.CreateHandshake()
	if !withCaps {
		hello.Caps = nil // así lo manda un nodo viejo
	}
	go json.NewEncoder(remote).Encode(hello)

	var got []protocol.Message
	dec := json.NewDecoder(remote)
	for {
		remote.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		var msg protocol.Message
		if err := dec.Decode(&msg); err != nil {
			return got
		}
		got = append(got, msg)
	}
}

func TestLegacyPeerGetsKnownPeersAfterIdentification(t *testing.T) {
	got := replyAfterIdentification(t, false)
	var handshake *protocol.HandshakePayload
	sawRoutes := false
	for _, msg := range got {
		switch msg.Type {
		case "handshake":
			var payload protocol.HandshakePayload
			_ = json.Unmarshal(msg.Payload, &payload)
			handshake = &payload
		case "routes":
			sawRoutes = true
		}
	}
	if handshake == nil || len(handshake.KnownPeers) != 1 || handshake.KnownPeers[0].NodeID != "peer-x" {
		t.Fatalf("expected a handshake listing peer-x for a legacy peer, got %+v", got)
	}
	if !sawRoutes {
		t.Fatal("expected the routes probe to be sent anyway (a legacy node ignores it)")
	}
}

func TestRouteCapablePeerGetsNoSecondHandshake(t *testing.T) {
	got := replyAfterIdentification(t, true)
	sawRoutes := false
	for _, msg := range got {
		if msg.Type == "handshake" {
			t.Fatalf("expected no second handshake for a route-capable peer, got %+v", msg)
		}
		if msg.Type == "routes" {
			sawRoutes = true
		}
	}
	if !sawRoutes {
		t.Fatal("expected the full routes table")
	}
}

func TestInitialHandshakeIsFirstOnTheWire(t *testing.T) {
	// Aunque el handshake del otro lado llegue enseguida, lo primero que sale
	// por la conexión tiene que ser nuestro handshake: si saliera antes el
	// "routes", el otro lo descartaría por no tenernos identificados.
	for i := 0; i < 20; i++ {
		n := NewNode("node-first", "First")
		closePipes := addPipePeers(n, "peer-x")
		remoteNode := NewNode("node-eager", "Eager")
		local, remote := net.Pipe()

		go json.NewEncoder(remote).Encode(remoteNode.CreateHandshake())
		go n.handleNewConnection(local)

		remote.SetReadDeadline(time.Now().Add(2 * time.Second))
		var first protocol.Message
		if err := json.NewDecoder(remote).Decode(&first); err != nil {
			t.Fatalf("read first message: %v", err)
		}
		remote.Close()
		closePipes()
		if first.Type != "handshake" || !first.HasCap(protocol.CapRoutes) {
			t.Fatalf("attempt %d: expected our initial handshake first, got %q", i, first.Type)
		}
	}
}

func TestRoutesReceivedBeforeHandshakeAreApplied(t *testing.T) {
	n := NewNode("node-early", "Early")
	remoteNode := NewNode("node-hasty", "Hasty")
	local, remote := net.Pipe()
	defer remote.Close()
	p := peer.NewPeer(local, n)
	p.RateLimit, p.ControlRateLimit = 1000, 1000
	go p.ReadLoop()
	go func() {
		dec := json.NewDecoder(remote)
		for {
			var msg protocol.Message
			if dec.Decode(&msg) != nil {
				return
			}
		}
	}()

	// El vecino manda su tabla antes que su handshake (otro orden de escritura).
	table, _ := json.Marshal(protocol.RoutesPayload{Routes: []protocol.RouteEntry{{NodeID: "far", Nick: "Far", Hops: 2}}})
	enc := json.NewEncoder(remote)
	if err := enc.Encode(protocol.Message{Type: "routes", FromID: remoteNode.ID, Payload: table}); err != nil {
		t.Fatalf("send routes: %v", err)
	}
	if err := enc.Encode(remoteNode.CreateHandshake()); err != nil {
		t.Fatalf("send handshake: %v", err)
	}

	waitFor(t, 2*time.Second, func() bool { return hasRouteVia(n, "far", remoteNode.ID) })
}

func TestAckGoesBackThroughIncomingPeerWhenOriginIsUnknown(t *testing.T) {
	// Un nodo viejo puede entregarnos un DM de alguien que nunca nos anunció:
	// sin ruta al origen, el ACK vuelve por el vecino que trajo el DM.
	n := NewNode("node-ack-back", "AckBack")
	local, remote := net.Pipe()
	defer remote.Close()
	in := &peer.Peer{ID: "peer-old", Nick: "Old", Conn: local, Identified: true}
	n.mu.Lock()
	n.peers[in.ID] = in
	n.recomputeRoutesLocked()
	n.mu.Unlock()

	acks := make(chan protocol.Message, 1)
	go func() {
		dec := json.NewDecoder(remote)
		for {
			var msg protocol.Message
			if dec.Decode(&msg) != nil {
				return
			}
			if msg.Type == "ack" {
				acks <- msg
			}
		}
	}()

	dm := protocol.Message{ID: "dm-from-far", Type: "chat", FromID: "node-far", FromNick: "Far",
		ToID: stringPtr(n.ID), TTL: 5, Payload: json.RawMessage(`{"message":"hola"}`)}
	n.HandleMessage(in, dm)

	select {
	case ack := <-acks:
		if ack.ToID == nil || *ack.ToID != "node-far" || ack.TTL != DefaultTTL {
			t.Fatalf("unexpected ack %+v", ack)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected the ack to go back through the incoming peer")
	}
}
