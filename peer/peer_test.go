package peer

import (
	"encoding/json"
	"net"
	"sync"
	"testing"
	"time"

	"p2p-chat/protocol"
)

type recordingHandler struct {
	mu      sync.Mutex
	got     []string
	removed chan struct{}
}

func (h *recordingHandler) HandleMessage(_ *Peer, msg protocol.Message) {
	h.mu.Lock()
	h.got = append(h.got, msg.Type)
	h.mu.Unlock()
}

func (h *recordingHandler) RemovePeer(string) { close(h.removed) }

func (h *recordingHandler) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.got)
}

func TestControlTrafficHasItsOwnRateLimit(t *testing.T) {
	local, remote := net.Pipe()
	defer remote.Close()
	h := &recordingHandler{removed: make(chan struct{})}
	p := NewPeer(local, h)
	p.RateLimit = 2
	p.ControlRateLimit = 10
	p.RateWindow = time.Minute
	go p.ReadLoop()

	enc := json.NewEncoder(remote)
	// 10 handshakes no consumen el presupuesto del chat.
	for i := 0; i < 10; i++ {
		if err := enc.Encode(protocol.Message{Type: "handshake"}); err != nil {
			t.Fatalf("send handshake %d: %v", i, err)
		}
	}
	for i := 0; i < 2; i++ {
		if err := enc.Encode(protocol.Message{Type: "chat"}); err != nil {
			t.Fatalf("send chat %d: %v", i, err)
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for h.count() < 12 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := h.count(); got != 12 {
		t.Fatalf("expected 12 messages handled within both budgets, got %d", got)
	}

	// El tercer chat de la ventana supera RateLimit y cierra la conexión.
	_ = enc.Encode(protocol.Message{Type: "chat"})
	select {
	case <-h.removed:
	case <-time.After(2 * time.Second):
		t.Fatal("expected the peer to be closed after exceeding the chat limit")
	}
}

func TestControlRateLimitClosesFloodingPeer(t *testing.T) {
	local, remote := net.Pipe()
	defer remote.Close()
	h := &recordingHandler{removed: make(chan struct{})}
	p := NewPeer(local, h)
	p.RateLimit = 100
	p.ControlRateLimit = 3
	p.RateWindow = time.Minute
	go p.ReadLoop()

	enc := json.NewEncoder(remote)
	go func() {
		for i := 0; i < 4; i++ {
			if enc.Encode(protocol.Message{Type: "handshake"}) != nil {
				return
			}
		}
	}()
	select {
	case <-h.removed:
	case <-time.After(2 * time.Second):
		t.Fatal("expected the peer to be closed after exceeding the control limit")
	}
	if got := h.count(); got != 3 {
		t.Fatalf("expected 3 handshakes handled before closing, got %d", got)
	}
}
