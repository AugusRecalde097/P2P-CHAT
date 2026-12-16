// Comando p2p-sim: corre el simulador de red y muestra el informe.
//
//	go run ./cmd/p2p-sim                         # 100 nodos, random grado 4, envío n003 → n050
//	go run ./cmd/p2p-sim -topology ring          # peor caso de TTL
//	go run ./cmd/p2p-sim -rate 1000 -json base.json
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"p2p-chat/sim"
)

func main() {
	cfg := sim.Config{}
	var pairs, jsonPath string
	var verbose bool
	flag.IntVar(&cfg.Nodes, "nodes", 100, "cantidad de nodos")
	flag.StringVar(&cfg.Topology, "topology", "random", "random | ring | star | smallworld")
	flag.IntVar(&cfg.Degree, "degree", 4, "grado medio (random/smallworld)")
	flag.Int64Var(&cfg.Seed, "seed", 1, "semilla de la topología")
	flag.IntVar(&cfg.RateLimit, "rate", 0, "rate limit por peer en msg/s (0 = el del nodo)")
	flag.IntVar(&cfg.ControlRateLimit, "control-rate", 0, "límite de handshakes por peer en msg/s (0 = el del nodo)")
	flag.DurationVar(&cfg.HandshakeInterval, "hs-interval", 0, "mínimo entre rondas de handshakes (0 = el del nodo, negativo = sin agrupar)")
	flag.DurationVar(&cfg.RouteHoldDown, "holddown", 0, "hold-down de rutas retiradas (0 = el del nodo, negativo = desactivado)")
	flag.DurationVar(&cfg.JoinInterval, "join", 10*time.Millisecond, "pausa entre enlaces durante el arranque")
	flag.DurationVar(&cfg.QuietPeriod, "quiet", time.Second, "tiempo sin tráfico para dar por estable la red")
	flag.DurationVar(&cfg.Timeout, "timeout", 90*time.Second, "tiempo máximo por fase")
	flag.StringVar(&pairs, "pairs", "3:50", "envíos fijos origen:destino separados por coma")
	flag.IntVar(&cfg.RandomPairs, "random-pairs", 30, "envíos adicionales al azar")
	flag.BoolVar(&cfg.Churn, "churn", true, "medir salida y entrada de un nodo")
	flag.StringVar(&jsonPath, "json", "", "guardar el informe en JSON")
	flag.BoolVar(&verbose, "v", false, "mostrar los logs internos de los nodos")
	flag.Parse()

	var err error
	if cfg.Pairs, err = parsePairs(pairs); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	// Los nodos escriben errores con fmt.Printf; sin -v se descartan para que
	// el informe quede legible.
	stdout := os.Stdout
	if !verbose {
		if devNull, err := os.Open(os.DevNull); err == nil {
			os.Stdout = devNull
		}
	}
	started := time.Now()
	report, err := sim.Run(cfg)
	os.Stdout = stdout
	if err != nil {
		fmt.Fprintln(os.Stderr, "simulación:", err)
		os.Exit(1)
	}

	fmt.Print(report.Text())
	fmt.Printf("\n(simulación completa en %s)\n", time.Since(started).Round(time.Millisecond))

	if jsonPath != "" {
		if err := writeJSON(jsonPath, report); err != nil {
			fmt.Fprintln(os.Stderr, "json:", err)
			os.Exit(1)
		}
	}
}

func parsePairs(value string) ([][2]int, error) {
	var out [][2]int
	for _, part := range strings.Split(value, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		a, b, ok := strings.Cut(part, ":")
		from, errA := strconv.Atoi(a)
		to, errB := strconv.Atoi(b)
		if !ok || errA != nil || errB != nil {
			return nil, fmt.Errorf("par inválido %q: usá origen:destino", part)
		}
		out = append(out, [2]int{from, to})
	}
	return out, nil
}

func writeJSON(path string, report *sim.Report) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var w io.Writer = f
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(report)
}
