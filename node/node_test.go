package node

import (
	"encoding/json"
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

	go leftPeer.ReadLoop()
	go rightPeer.ReadLoop()

	leftPeer.Send(left.CreateHandshake())
	rightPeer.Send(right.CreateHandshake())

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
	peerOne := NewNode("node-peer-one", "One")
	peerTwo := NewNode("node-peer-two", "Two")
	oneLocal, oneRemote := connectTestPeers(t, n, peerOne)
	twoLocal, twoRemote := connectTestPeers(t, n, peerTwo)
	defer closeTestPeers(oneLocal, oneRemote, twoLocal, twoRemote)

	n.mu.Lock()
	n.addRouteLocked("destination", peerOne.ID)
	n.addRouteLocked("destination", peerTwo.ID)
	n.knownPeers["destination"] = "Destination"
	n.mu.Unlock()

	n.RemovePeer(peerOne.ID)

	n.mu.RLock()
	nextHops := make(map[string]struct{}, len(n.routes["destination"]))
	for nextHop := range n.routes["destination"] {
		nextHops[nextHop] = struct{}{}
	}
	n.mu.RUnlock()
	if len(nextHops) != 1 {
		t.Fatalf("expected alternate route to survive, got %v", nextHops)
	}
	if _, ok := nextHops[peerTwo.ID]; !ok {
		t.Fatalf("expected route via peer-two to remain, got %v", nextHops)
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
	n.addRouteLocked("node-existing", via.ID)
	n.knownPeers["node-existing"] = "Existing"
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
	n.addRouteLocked(via.ID, via.ID)
	n.addRouteLocked("node-remote", via.ID)
	n.addRouteLocked("node-remote", "node-gone") // not connected: must be ignored
	n.knownPeers["node-remote"] = "Remote"
	n.mu.Unlock()

	infos := n.ListPeersConnect()
	if len(infos) != 2 {
		t.Fatalf("expected two peers, got %+v", infos)
	}
	for _, info := range infos {
		switch info.ID {
		case via.ID:
			if !info.Connected || !info.Encrypted || info.NextHop != "" {
				t.Fatalf("unexpected direct peer info: %+v", info)
			}
		case "node-remote":
			if info.Connected || info.Encrypted || info.NextHop != via.ID || info.NextHopNick != "Via" {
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
	n.HandshakeInterval = 100 * time.Millisecond

	counters := map[string]*handshakeCounter{}
	var conns []net.Conn
	for _, id := range []string{"peer-listener", "peer-source"} {
		local, remote := net.Pipe()
		conns = append(conns, local, remote)
		counters[id] = &handshakeCounter{}
		go counters[id].read(remote)
		n.peers[id] = &peer.Peer{ID: id, Conn: local, Identified: true}
		n.routes[id] = map[string]struct{}{id: {}}
		n.knownPeers[id] = id
	}
	defer func() {
		for _, c := range conns {
			c.Close()
		}
	}()

	// Cinco cambios seguidos, como los que dispara una ráfaga de handshakes.
	for _, dest := range []string{"d1", "d2", "d3", "d4", "d5"} {
		n.mu.Lock()
		n.addRouteLocked(dest, "peer-source")
		n.knownPeers[dest] = dest
		n.mu.Unlock()
		n.scheduleHandshakeBroadcast()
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
	n.scheduleHandshakeBroadcast()
	time.Sleep(250 * time.Millisecond)
	if again, _ := listener.get(); again != count {
		t.Fatalf("expected no handshake when nothing changed, got %d after %d", again, count)
	}
}

func TestRouteHoldDownIgnoresThenInstallsAdvertisedRoute(t *testing.T) {
	n := NewNode("node-holddown", "Hold")
	n.HandshakeInterval = 0
	n.RouteHoldDown = 150 * time.Millisecond

	local, remote := net.Pipe()
	defer remote.Close()
	go (&handshakeCounter{}).read(remote)
	via := &peer.Peer{ID: "peer-via", Nick: "Via", Conn: local, Identified: true}
	n.peers[via.ID] = via
	n.routes[via.ID] = map[string]struct{}{via.ID: {}}

	n.mu.Lock()
	n.holdDownLocked("node-dest")
	n.mu.Unlock()

	n.updateRoutesFromHandshake(via, protocol.HandshakePayload{
		NodeID:     via.ID,
		KnownPeers: []protocol.PeerInfo{{NodeID: "node-dest", Nick: "Dest"}},
	})
	if hasRouteVia(n, "node-dest", via.ID) {
		t.Fatal("expected the advertisement to be ignored during hold-down")
	}

	waitFor(t, 2*time.Second, func() bool { return hasRouteVia(n, "node-dest", via.ID) })
	n.mu.RLock()
	nick := n.knownPeers["node-dest"]
	n.mu.RUnlock()
	if nick != "Dest" {
		t.Fatalf("expected the nick from the stored advertisement, got %q", nick)
	}
}
