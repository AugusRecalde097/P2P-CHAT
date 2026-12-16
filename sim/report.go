package sim

import (
	"fmt"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
)

// ProbeSummary agrega los resultados de los sondeos.
type ProbeSummary struct {
	Total, Delivered, Acked int
	Reachable               int     // pares con camino en la topología
	BeyondTTL               int     // pares cuyo camino óptimo supera el TTL (8)
	BeyondTTLDelivered      int     // de esos, cuántos llegaron igual
	AvgTransmissions        float64 // solo entregados
	AvgOptimal              float64 // solo entregados
	Stretch                 float64 // transmisiones / óptimo
	OptimalPaths            int     // entregados por un camino mínimo
	P50, P95, Max           time.Duration
}

const messageTTL = 8

func (r *Report) Summary() ProbeSummary {
	var s ProbeSummary
	var latencies []time.Duration
	var tx, opt int
	for _, p := range r.Probes {
		s.Total++
		if p.Optimal > 0 {
			s.Reachable++
		}
		if p.Optimal > messageTTL {
			s.BeyondTTL++
			if p.Delivered {
				s.BeyondTTLDelivered++
			}
		}
		if p.Acked {
			s.Acked++
		}
		if !p.Delivered {
			continue
		}
		s.Delivered++
		tx += p.Transmissions
		opt += p.Optimal
		if p.Transmissions == p.Optimal {
			s.OptimalPaths++
		}
		latencies = append(latencies, p.Latency)
	}
	if s.Delivered > 0 {
		s.AvgTransmissions = float64(tx) / float64(s.Delivered)
		s.AvgOptimal = float64(opt) / float64(s.Delivered)
		if opt > 0 {
			s.Stretch = float64(tx) / float64(opt)
		}
		sortDurations(latencies)
		s.P50 = latencies[len(latencies)/2]
		s.P95 = latencies[min(len(latencies)-1, len(latencies)*95/100)]
		s.Max = latencies[len(latencies)-1]
	}
	return s
}

func sortDurations(d []time.Duration) { slices.Sort(d) }

func humanBytes(b int64) string {
	switch {
	case b >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(b)/(1<<20))
	case b >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(b)/(1<<10))
	default:
		return fmt.Sprintf("%d B", b)
	}
}

// Text genera el informe legible.
func (r *Report) Text() string {
	var b strings.Builder
	cfg := r.Config
	rate := "20 msg/s por peer (valor del nodo)"
	if cfg.RateLimit > 0 {
		rate = fmt.Sprintf("%d msg/s por peer", cfg.RateLimit)
	}
	control := "50/s (valor del nodo)"
	if cfg.ControlRateLimit > 0 {
		control = fmt.Sprintf("%d/s", cfg.ControlRateLimit)
	}
	debounce := "100ms (valor del nodo)"
	switch {
	case cfg.HandshakeInterval < 0:
		debounce = "sin agrupar"
	case cfg.HandshakeInterval > 0:
		debounce = cfg.HandshakeInterval.String()
	}
	holdDown := "1s (valor del nodo)"
	switch {
	case cfg.RouteHoldDown < 0:
		holdDown = "desactivado"
	case cfg.RouteHoldDown > 0:
		holdDown = cfg.RouteHoldDown.String()
	}
	fmt.Fprintf(&b, "SIMULACIÓN P2P · %d nodos · topología %s · seed %d\n", r.Nodes, cfg.Topology, cfg.Seed)
	fmt.Fprintf(&b, "Enlaces %d · grado medio %.1f · grado máx %d · diámetro %d saltos · TTL %d · rate limit %s\n",
		r.Edges, r.AvgDegree, r.MaxDegree, r.Diameter, messageTTL, rate)
	fmt.Fprintf(&b, "Handshakes: límite de control %s · como mucho una ronda cada %s · hold-down %s\n\n", control, debounce, holdDown)

	tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "FASE\tESTADO\tCONVERGENCIA*\tHANDSHAKES\tBYTES CONTROL\tBYTES/NODO\tENLACES CAÍDOS\tRUTAS FALTAN/FANTASMA\tEVENTOS UI\tNODO MÁS CARGADO")
	for _, p := range r.Phases {
		state := "convergió"
		if !p.Converged {
			state = "NO convergió"
		}
		hs := p.Traffic.Messages["handshake"]
		ctrl := p.Traffic.Bytes["handshake"]
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\t%s\t%d\t%d / %d\t%d\t%s (%s)\n",
			p.Name, state, p.Duration.Round(10*time.Millisecond), hs, humanBytes(ctrl),
			humanBytes(ctrl/int64(max(1, r.Nodes))), p.Traffic.LostEdges,
			p.MissingRoutes, p.StaleRoutes, p.RouteEvents, p.HotNode, humanBytes(p.HotNodeBytes))
	}
	tw.Flush()

	b.WriteString("* tiempo desde el último cambio de topología hasta el último mensaje de control.\n")
	if len(r.Phases) > 0 {
		boot := r.Phases[0].Traffic
		if hs := boot.Messages["handshake"]; hs > 0 {
			fmt.Fprintf(&b, "\nHandshake promedio: %s · %.1f handshakes por enlace en el arranque\n",
				humanBytes(boot.Bytes["handshake"]/int64(hs)), float64(hs)/float64(max(1, r.Edges)))
		}
	}

	if len(r.Probes) == 0 {
		return b.String()
	}
	fmt.Fprintf(&b, "\nENVÍOS DIRECTOS (después del arranque)\n")
	tw = tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ORIGEN → DESTINO\tÓPTIMO\tTRANSMISIONES\tENTREGADO\tACK\tLATENCIA")
	limit := min(len(r.Probes), max(len(cfg.Pairs), 1)+9)
	for _, p := range r.Probes[:limit] {
		fmt.Fprintf(tw, "%s → %s\t%d\t%d\t%s\t%s\t%s\n", nodeName(p.From), nodeName(p.To), p.Optimal,
			p.Transmissions, yesNo(p.Delivered), yesNo(p.Acked), latency(p))
	}
	tw.Flush()
	for _, p := range r.Probes[:min(len(cfg.Pairs), len(r.Probes))] {
		fmt.Fprintf(&b, "Recorrido %s → %s: %s\n", nodeName(p.From), nodeName(p.To), strings.Join(p.Path, " "))
	}
	if len(r.Probes) > limit {
		fmt.Fprintf(&b, "… y %d envíos más\n", len(r.Probes)-limit)
	}

	s := r.Summary()
	fmt.Fprintf(&b, "\nResumen: entregados %d/%d (%.0f%%) · ACK %d/%d · por camino mínimo %d/%d\n",
		s.Delivered, s.Total, pct(s.Delivered, s.Total), s.Acked, s.Total, s.OptimalPaths, s.Delivered)
	if s.Delivered > 0 {
		fmt.Fprintf(&b, "Transmisiones promedio %.2f vs óptimo %.2f (estiramiento %.2fx) · latencia p50 %s · p95 %s · máx %s\n",
			s.AvgTransmissions, s.AvgOptimal, s.Stretch,
			s.P50.Round(10*time.Microsecond), s.P95.Round(10*time.Microsecond), s.Max.Round(10*time.Microsecond))
	}
	if s.BeyondTTL > 0 {
		fmt.Fprintf(&b, "Pares con camino óptimo mayor al TTL (%d): %d · entregados igual: %d", messageTTL, s.BeyondTTL, s.BeyondTTLDelivered)
		if s.BeyondTTLDelivered > 0 {
			b.WriteString(" ← el TTL no limita los DMs ruteados")
		}
		b.WriteString("\n")
	}
	return b.String()
}

func yesNo(v bool) string {
	if v {
		return "sí"
	}
	return "NO"
}

func latency(p Probe) string {
	if !p.Delivered {
		return "-"
	}
	return p.Latency.Round(10 * time.Microsecond).String()
}

func pct(a, b int) float64 {
	if b == 0 {
		return 0
	}
	return 100 * float64(a) / float64(b)
}
