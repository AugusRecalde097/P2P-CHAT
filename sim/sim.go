// Package sim levanta una red de nodos reales (paquete node) conectados por TCP
// local y mide el costo del protocolo actual: tráfico de control, tiempo de
// convergencia de rutas, entrega de mensajes directos y calidad de las rutas
// frente al camino más corto (BFS). No modifica el nodo: mide el código tal cual.
package sim

import (
	"fmt"
	"math/rand"
	"net"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"p2p-chat/node"
	"p2p-chat/peer"
	"p2p-chat/protocol"
)

type Config struct {
	Nodes    int
	Topology string
	Degree   int
	Seed     int64
	// RateLimit por peer en mensajes/RateWindow. 0 usa el valor del nodo (20/s).
	RateLimit int
	// ControlRateLimit por peer para handshakes y routes. 0 usa el valor del nodo.
	ControlRateLimit int
	// UpdateInterval: mínimo entre rondas de anuncios de rutas. 0 usa el valor del
	// nodo; un valor negativo los manda sin agrupar.
	UpdateInterval time.Duration
	// JoinInterval separa la creación de cada enlace durante el arranque.
	JoinInterval time.Duration
	// QuietPeriod: tiempo sin tráfico para considerar que la red se estabilizó.
	QuietPeriod  time.Duration
	Timeout      time.Duration
	ProbeTimeout time.Duration
	// Pairs son envíos directos fijos (origen, destino); RandomPairs agrega más al azar.
	Pairs       [][2]int
	RandomPairs int
	Churn       bool
}

func (c Config) withDefaults() Config {
	if c.Nodes == 0 {
		c.Nodes = 100
	}
	if c.Topology == "" {
		c.Topology = "random"
	}
	if c.Degree == 0 {
		c.Degree = 4
	}
	if c.QuietPeriod == 0 {
		c.QuietPeriod = time.Second
	}
	if c.Timeout == 0 {
		c.Timeout = 90 * time.Second
	}
	if c.ProbeTimeout == 0 {
		c.ProbeTimeout = 3 * time.Second
	}
	return c
}

type simNode struct {
	idx   int
	n     *node.Node
	conns []*MeterConn
	alive bool
}

type tracker struct {
	mu          sync.Mutex
	delivered   map[string]time.Time
	acked       map[string]time.Time
	routeEvents atomic.Int64
	disconnects atomic.Int64
}

type network struct {
	cfg     Config
	rng     *rand.Rand
	topo    *Topology
	meter   *Meter
	track   *tracker
	nodes   []*simNode
	byID    map[string]int
	stop    chan struct{}
	drainWG sync.WaitGroup
}

// Phase resume el tráfico y el estado de rutas de una etapa de la simulación.
type Phase struct {
	Name          string        `json:"name"`
	Converged     bool          `json:"converged"`
	Duration      time.Duration `json:"duration_ns"`
	Traffic       Snapshot      `json:"traffic"`
	RouteEvents   int64         `json:"route_events"`
	MissingRoutes int           `json:"missing_routes"`
	StaleRoutes   int           `json:"stale_routes"`
	// WrongHops: rutas cuya distancia no coincide con el camino mínimo (BFS).
	WrongHops    int    `json:"wrong_hops"`
	HotNode      string `json:"hot_node"`
	HotNodeBytes int64  `json:"hot_node_bytes"`
}

// Probe es un mensaje directo enviado tras la convergencia.
type Probe struct {
	From             int           `json:"from"`
	To               int           `json:"to"`
	Optimal          int           `json:"optimal_hops"`
	Delivered        bool          `json:"delivered"`
	Acked            bool          `json:"acked"`
	Transmissions    int           `json:"transmissions"`
	AckTransmissions int           `json:"ack_transmissions"`
	Latency          time.Duration `json:"latency_ns"`
	Path             []string      `json:"path"`
}

type Report struct {
	Config    Config  `json:"config"`
	Nodes     int     `json:"nodes"`
	Edges     int     `json:"edges"`
	AvgDegree float64 `json:"avg_degree"`
	MaxDegree int     `json:"max_degree"`
	Diameter  int     `json:"diameter"`
	Phases    []Phase `json:"phases"`
	Probes    []Probe `json:"probes"`
}

// Run ejecuta la simulación completa y devuelve el informe.
func Run(cfg Config) (*Report, error) {
	cfg = cfg.withDefaults()
	rng := rand.New(rand.NewSource(cfg.Seed))
	topo, err := Generate(cfg.Topology, cfg.Nodes, cfg.Degree, rng)
	if err != nil {
		return nil, err
	}

	s := &network{
		cfg:   cfg,
		rng:   rng,
		topo:  topo,
		meter: NewMeter(),
		track: &tracker{delivered: map[string]time.Time{}, acked: map[string]time.Time{}},
		byID:  map[string]int{},
		stop:  make(chan struct{}),
	}
	defer s.shutdown()

	edges := topo.Edges()
	report := &Report{Config: cfg, Nodes: cfg.Nodes, Edges: len(edges), Diameter: topo.Diameter()}
	for i := 0; i < cfg.Nodes; i++ {
		s.addNode()
		report.MaxDegree = max(report.MaxDegree, topo.Degree(i))
	}
	report.AvgDegree = 2 * float64(len(edges)) / float64(cfg.Nodes)

	// Fase 1: arranque. Los enlaces se crean en el orden de generación (en
	// random, primero el árbol: cada nodo se suma a la red existente).
	before, events := s.meter.Snapshot(), s.track.routeEvents.Load()
	for _, e := range edges {
		if err := s.connect(e[0], e[1]); err != nil {
			return nil, err
		}
		if cfg.JoinInterval > 0 {
			time.Sleep(cfg.JoinInterval)
		}
	}
	report.Phases = append(report.Phases, s.settle("Arranque", time.Now(), before, events))

	report.Probes = s.probe(s.probePairs())

	if cfg.Churn {
		victim := s.busiestNode()
		before, events = s.meter.Snapshot(), s.track.routeEvents.Load()
		s.removeNode(victim)
		report.Phases = append(report.Phases, s.settle(fmt.Sprintf("Salida de %s", nodeName(victim)), time.Now(), before, events))

		newcomer := s.addNode()
		before, events = s.meter.Snapshot(), s.track.routeEvents.Load()
		for _, target := range s.randomAlive(3, newcomer) {
			if err := s.connect(newcomer, target); err != nil {
				return nil, err
			}
		}
		report.Phases = append(report.Phases, s.settle(fmt.Sprintf("Entrada de %s", nodeName(newcomer)), time.Now(), before, events))
	}
	return report, nil
}

func nodeName(i int) string { return fmt.Sprintf("n%03d", i) }

func (s *network) addNode() int {
	idx := len(s.nodes)
	if idx >= s.topo.Len() {
		s.topo.AddNode()
	}
	n := node.NewNode(nodeName(idx), nodeName(idx))
	if s.cfg.RateLimit > 0 {
		n.MessageRateLimit = s.cfg.RateLimit
	}
	if s.cfg.ControlRateLimit > 0 {
		n.ControlRateLimit = s.cfg.ControlRateLimit
	}
	switch {
	case s.cfg.UpdateInterval < 0:
		n.UpdateInterval = 0
	case s.cfg.UpdateInterval > 0:
		n.UpdateInterval = s.cfg.UpdateInterval
	}
	sn := &simNode{idx: idx, n: n, alive: true}
	s.nodes = append(s.nodes, sn)
	s.byID[n.ID] = idx

	s.drainWG.Add(1)
	go func() {
		defer s.drainWG.Done()
		for {
			select {
			case ev := <-n.Events:
				s.handleEvent(ev)
			case <-s.stop:
				return
			}
		}
	}()
	return idx
}

func (s *network) handleEvent(ev node.Event) {
	now := time.Now()
	switch ev.Type {
	case "chat":
		if msg, ok := ev.Data.(protocol.Message); ok && msg.ToID != nil {
			s.track.mu.Lock()
			if _, seen := s.track.delivered[msg.ID]; !seen {
				s.track.delivered[msg.ID] = now
			}
			s.track.mu.Unlock()
		}
	case "ack":
		if id, ok := ev.Data.(string); ok {
			s.track.mu.Lock()
			s.track.acked[id] = now
			s.track.mu.Unlock()
		}
	case "peers":
		s.track.routeEvents.Add(1)
	case "system":
		if text, ok := ev.Data.(string); ok && strings.HasSuffix(text, "desconectado") {
			s.track.disconnects.Add(1)
		}
	}
}

// connect replica lo que hacen Node.Connect y handleNewConnection, pero con
// conexiones medidas.
func (s *network) connect(a, b int) error {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer ln.Close()

	accepted := make(chan net.Conn, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			close(accepted)
			return
		}
		accepted <- conn
	}()
	rawA, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		return err
	}
	var rawB net.Conn
	select {
	case c, ok := <-accepted:
		if !ok {
			rawA.Close()
			return fmt.Errorf("accept falló para %s-%s", nodeName(a), nodeName(b))
		}
		rawB = c
	case <-time.After(5 * time.Second):
		rawA.Close()
		return fmt.Errorf("timeout conectando %s-%s", nodeName(a), nodeName(b))
	}

	s.topo.AddEdge(a, b)
	for _, side := range []struct {
		raw          net.Conn
		owner, other int
	}{{rawA, a, b}, {rawB, b, a}} {
		sn := s.nodes[side.owner]
		mc := s.meter.Wrap(side.raw, side.owner, side.other)
		sn.conns = append(sn.conns, mc)
		p := peer.NewPeer(mc, sn.n)
		sn.n.ConfigurePeer(p)
		// Como el nodo real: el handshake sale antes de empezar a leer.
		p.Send(sn.n.CreateHandshake())
		go p.ReadLoop()
	}
	return nil
}

func (s *network) removeNode(idx int) {
	sn := s.nodes[idx]
	sn.alive = false
	// Los vecinos cierran su extremo al detectar EOF: tampoco es una caída.
	for _, other := range s.nodes {
		for _, c := range other.conns {
			if c.remote == idx {
				c.intentional.Store(true)
			}
		}
	}
	for _, c := range sn.conns {
		_ = c.CloseIntentionally()
	}
	s.topo.RemoveNode(idx)
}

// settle espera a que no haya tráfico durante QuietPeriod y a que las rutas
// de cada nodo coincidan con lo alcanzable en la topología. El tiempo se mide
// desde el último cambio de topología (changedAt); el tráfico, desde before.
func (s *network) settle(name string, changedAt time.Time, before Snapshot, routeEventsBefore int64) Phase {
	start := changedAt
	phase := Phase{Name: name}
	for {
		time.Sleep(25 * time.Millisecond)
		s.syncLostEdges()
		missing, stale := s.routeAccuracy()
		last := s.meter.LastWrite()
		quiet := time.Since(last) >= s.cfg.QuietPeriod
		if quiet && missing == 0 && stale == 0 {
			phase.Converged = true
			phase.Duration = max(0, last.Sub(start))
			break
		}
		if time.Since(start) > s.cfg.Timeout {
			phase.Duration = time.Since(start)
			break
		}
	}
	phase.MissingRoutes, phase.StaleRoutes = s.routeAccuracy()
	phase.WrongHops = s.wrongHops()
	phase.Traffic = s.meter.Snapshot().Sub(before)
	phase.RouteEvents = s.track.routeEvents.Load() - routeEventsBefore
	for idx, b := range phase.Traffic.NodeBytes {
		if b > phase.HotNodeBytes {
			phase.HotNode, phase.HotNodeBytes = nodeName(idx), b
		}
	}
	return phase
}

func (s *network) syncLostEdges() {
	for _, e := range s.meter.LostEdges() {
		s.topo.RemoveEdge(e[0], e[1])
	}
}

// routeAccuracy compara lo que cada nodo cree alcanzable con la realidad.
// Solo cuentan como faltantes los destinos a MaxHops saltos o menos: más lejos
// un mensaje no llega por el TTL, así que no hace falta conocerlos.
func (s *network) routeAccuracy() (missing, stale int) {
	for _, sn := range s.nodes {
		if !sn.alive {
			continue
		}
		dist := s.topo.BFS(sn.idx)
		known := map[int]bool{}
		for _, info := range sn.n.ListPeersConnect() {
			if idx, ok := s.byID[info.ID]; ok {
				known[idx] = true
			}
		}
		for idx, d := range dist {
			if idx != sn.idx && d > 0 && d <= node.MaxHops && s.nodes[idx].alive && !known[idx] {
				missing++
			}
		}
		for idx := range known {
			if dist[idx] <= 0 || !s.nodes[idx].alive {
				stale++
			}
		}
	}
	return missing, stale
}

// wrongHops cuenta las rutas conocidas cuya distancia no es la mínima.
func (s *network) wrongHops() int {
	wrong := 0
	for _, sn := range s.nodes {
		if !sn.alive {
			continue
		}
		dist := s.topo.BFS(sn.idx)
		for _, info := range sn.n.ListPeersConnect() {
			idx, ok := s.byID[info.ID]
			if ok && dist[idx] > 0 && info.Hops != dist[idx] {
				wrong++
			}
		}
	}
	return wrong
}

func (s *network) probePairs() [][2]int {
	pairs := make([][2]int, 0, len(s.cfg.Pairs)+s.cfg.RandomPairs)
	for _, p := range s.cfg.Pairs {
		if p[0] < len(s.nodes) && p[1] < len(s.nodes) && p[0] != p[1] {
			pairs = append(pairs, p)
		}
	}
	for i := 0; i < s.cfg.RandomPairs; i++ {
		a, b := s.rng.Intn(len(s.nodes)), s.rng.Intn(len(s.nodes))
		if a != b {
			pairs = append(pairs, [2]int{a, b})
		}
	}
	return pairs
}

// probe envía un DM por par usando la misma ruta de código que la TUI y mide
// entrega, ACK, transmisiones y latencia.
func (s *network) probe(pairs [][2]int) []Probe {
	type sent struct {
		probe Probe
		id    string
		at    time.Time
	}
	pending := make([]sent, 0, len(pairs))
	for _, p := range pairs {
		src, dst := s.nodes[p[0]], s.nodes[p[1]]
		msg := src.n.CreateChatMessage("sondeo del simulador")
		to := dst.n.ID
		msg.ToID = &to
		src.n.RecordHistory(msg)
		at := time.Now()
		src.n.SendTo(to, msg)
		pending = append(pending, sent{
			probe: Probe{From: p[0], To: p[1], Optimal: s.topo.BFS(p[0])[p[1]]},
			id:    msg.ID,
			at:    at,
		})
		time.Sleep(20 * time.Millisecond) // no saturar el rate limit con los sondeos
	}

	deadline := time.Now().Add(s.cfg.ProbeTimeout)
	for time.Now().Before(deadline) {
		s.track.mu.Lock()
		done := true
		for _, p := range pending {
			if _, ok := s.track.acked[p.id]; !ok {
				done = false
				break
			}
		}
		s.track.mu.Unlock()
		if done {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond) // dejar terminar retransmisiones en vuelo

	out := make([]Probe, 0, len(pending))
	s.track.mu.Lock()
	defer s.track.mu.Unlock()
	for _, p := range pending {
		pr := p.probe
		if t, ok := s.track.delivered[p.id]; ok {
			pr.Delivered = true
			pr.Latency = t.Sub(p.at)
		}
		_, pr.Acked = s.track.acked[p.id]
		pr.Transmissions, pr.AckTransmissions = s.meter.Hops(p.id)
		for _, hop := range s.meter.Path(p.id) {
			pr.Path = append(pr.Path, nodeName(hop[0])+">"+nodeName(hop[1]))
		}
		out = append(out, pr)
	}
	return out
}

// busiestNode elige el nodo vivo con más enlaces: su salida es el peor caso.
func (s *network) busiestNode() int {
	best := -1
	for _, sn := range s.nodes {
		if sn.alive && (best < 0 || s.topo.Degree(sn.idx) > s.topo.Degree(best)) {
			best = sn.idx
		}
	}
	return best
}

func (s *network) randomAlive(k, exclude int) []int {
	var alive []int
	for _, sn := range s.nodes {
		if sn.alive && sn.idx != exclude {
			alive = append(alive, sn.idx)
		}
	}
	s.rng.Shuffle(len(alive), func(i, j int) { alive[i], alive[j] = alive[j], alive[i] })
	alive = alive[:min(k, len(alive))]
	sort.Ints(alive)
	return alive
}

func (s *network) shutdown() {
	s.meter.closing.Store(true)
	for _, sn := range s.nodes {
		for _, c := range sn.conns {
			_ = c.CloseIntentionally()
		}
	}
	// Los ReadLoop que terminan llaman a RemovePeer, que escribe en Events:
	// se sigue drenando un momento para no dejarlos bloqueados.
	time.Sleep(300 * time.Millisecond)
	close(s.stop)
	s.drainWG.Wait()
}
