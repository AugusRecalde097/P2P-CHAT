package sim

import (
	"encoding/json"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// Meter mide el tráfico real que escriben los nodos en sus conexiones.
// Cada peer.Send hace un único Write con un mensaje JSON completo, así que
// cada Write equivale a un mensaje que cruza un enlace.
type Meter struct {
	mu        sync.Mutex
	messages  map[string]int
	bytes     map[string]int64
	nodeBytes map[int]int64
	// transmisiones por mensaje: cuántas veces cruzó un enlace.
	chatHops map[string]int
	chatPath map[string][][2]int
	ackHops  map[string]int
	// enlaces caídos que no cerró el simulador (p. ej. por rate limit).
	unexpectedCloses int
	lostEdges        map[[2]int]bool

	lastWrite atomic.Int64
	closing   atomic.Bool
}

func NewMeter() *Meter {
	return &Meter{
		messages:  make(map[string]int),
		bytes:     make(map[string]int64),
		nodeBytes: make(map[int]int64),
		chatHops:  make(map[string]int),
		chatPath:  make(map[string][][2]int),
		ackHops:   make(map[string]int),
		lostEdges: make(map[[2]int]bool),
	}
}

type envelope struct {
	ID      string          `json:"id"`
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

func (m *Meter) record(owner, remote int, b []byte) {
	m.lastWrite.Store(time.Now().UnixNano())

	var env envelope
	if err := json.Unmarshal(b, &env); err != nil {
		env.Type = "desconocido"
	}
	var ackFor string
	if env.Type == "ack" {
		var payload struct {
			MessageID string `json:"message_id"`
		}
		_ = json.Unmarshal(env.Payload, &payload)
		ackFor = payload.MessageID
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.messages[env.Type]++
	m.bytes[env.Type] += int64(len(b))
	m.nodeBytes[owner] += int64(len(b))
	switch env.Type {
	case "chat":
		m.chatHops[env.ID]++
		m.chatPath[env.ID] = append(m.chatPath[env.ID], [2]int{owner, remote})
	case "ack":
		m.ackHops[ackFor]++
	}
}

// LastWrite es el momento del último mensaje escrito en cualquier enlace.
func (m *Meter) LastWrite() time.Time {
	return time.Unix(0, m.lastWrite.Load())
}

func (m *Meter) Hops(messageID string) (chat, ack int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.chatHops[messageID], m.ackHops[messageID]
}

// Path devuelve los enlaces (origen, destino) que cruzó un mensaje de chat, en orden.
func (m *Meter) Path(messageID string) [][2]int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([][2]int(nil), m.chatPath[messageID]...)
}

func (m *Meter) LostEdges() [][2]int {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([][2]int, 0, len(m.lostEdges))
	for e := range m.lostEdges {
		out = append(out, e)
	}
	return out
}

// Wrap envuelve el extremo de una conexión que pertenece a owner.
func (m *Meter) Wrap(c net.Conn, owner, remote int) *MeterConn {
	return &MeterConn{Conn: c, m: m, owner: owner, remote: remote}
}

type MeterConn struct {
	net.Conn
	m           *Meter
	owner       int
	remote      int
	once        sync.Once
	intentional atomic.Bool
}

func (c *MeterConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	if n > 0 {
		c.m.record(c.owner, c.remote, b[:n])
	}
	return n, err
}

func (c *MeterConn) Close() error {
	c.once.Do(func() {
		if c.intentional.Load() || c.m.closing.Load() {
			return
		}
		key := [2]int{min(c.owner, c.remote), max(c.owner, c.remote)}
		c.m.mu.Lock()
		c.m.unexpectedCloses++
		c.m.lostEdges[key] = true
		c.m.mu.Unlock()
	})
	return c.Conn.Close()
}

// CloseIntentionally cierra el enlace sin contarlo como caída.
func (c *MeterConn) CloseIntentionally() error {
	c.intentional.Store(true)
	return c.Close()
}

// Snapshot es una foto acumulada de los contadores.
type Snapshot struct {
	Messages         map[string]int   `json:"messages"`
	Bytes            map[string]int64 `json:"bytes"`
	NodeBytes        map[int]int64    `json:"-"`
	UnexpectedCloses int              `json:"unexpected_closes"`
	LostEdges        int              `json:"lost_edges"`
}

func (m *Meter) Snapshot() Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := Snapshot{
		Messages:         make(map[string]int, len(m.messages)),
		Bytes:            make(map[string]int64, len(m.bytes)),
		NodeBytes:        make(map[int]int64, len(m.nodeBytes)),
		UnexpectedCloses: m.unexpectedCloses,
		LostEdges:        len(m.lostEdges),
	}
	for k, v := range m.messages {
		s.Messages[k] = v
	}
	for k, v := range m.bytes {
		s.Bytes[k] = v
	}
	for k, v := range m.nodeBytes {
		s.NodeBytes[k] = v
	}
	return s
}

// Sub devuelve el tráfico ocurrido entre prev y s.
func (s Snapshot) Sub(prev Snapshot) Snapshot {
	out := Snapshot{
		Messages:         make(map[string]int),
		Bytes:            make(map[string]int64),
		NodeBytes:        make(map[int]int64),
		UnexpectedCloses: s.UnexpectedCloses - prev.UnexpectedCloses,
		LostEdges:        s.LostEdges - prev.LostEdges,
	}
	for k, v := range s.Messages {
		if d := v - prev.Messages[k]; d != 0 {
			out.Messages[k] = d
		}
	}
	for k, v := range s.Bytes {
		if d := v - prev.Bytes[k]; d != 0 {
			out.Bytes[k] = d
		}
	}
	for k, v := range s.NodeBytes {
		if d := v - prev.NodeBytes[k]; d != 0 {
			out.NodeBytes[k] = d
		}
	}
	return out
}

func (s Snapshot) TotalBytes() int64 {
	var total int64
	for _, v := range s.Bytes {
		total += v
	}
	return total
}
