package sim

import (
	"math/rand"
	"strings"
	"testing"
	"time"
)

func TestGenerateTopologies(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	ring, err := Generate("ring", 10, 0, rng)
	if err != nil {
		t.Fatal(err)
	}
	if got := ring.Diameter(); got != 5 {
		t.Fatalf("ring of 10 should have diameter 5, got %d", got)
	}
	star, _ := Generate("star", 10, 0, rng)
	if star.Degree(0) != 9 || star.Diameter() != 2 {
		t.Fatalf("unexpected star: degree %d, diameter %d", star.Degree(0), star.Diameter())
	}
	random, _ := Generate("random", 50, 4, rng)
	for i, d := range random.BFS(0) {
		if d < 0 {
			t.Fatalf("random topology must be connected, node %d unreachable", i)
		}
	}
	if got := len(random.Edges()); got != 100 {
		t.Fatalf("expected 100 edges for degree 4, got %d", got)
	}
	if _, err := Generate("nope", 5, 2, rng); err == nil {
		t.Fatal("expected unknown topology error")
	}
}

func TestSmallNetworkConvergesAndDelivers(t *testing.T) {
	if testing.Short() {
		t.Skip("simulación de red")
	}
	report, err := Run(Config{
		Nodes:        8,
		Topology:     "star", // árbol: sin ciclos el ruteo actual siempre entrega
		Seed:         7,
		RateLimit:    1000, // la red chica no mide rate limit, solo el circuito
		JoinInterval: 2 * time.Millisecond,
		QuietPeriod:  300 * time.Millisecond,
		Timeout:      20 * time.Second,
		Pairs:        [][2]int{{3, 6}},
		RandomPairs:  5,
		Churn:        true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Phases) != 3 {
		t.Fatalf("expected bootstrap + churn phases, got %d", len(report.Phases))
	}
	boot := report.Phases[0]
	if !boot.Converged || boot.MissingRoutes != 0 || boot.StaleRoutes != 0 {
		t.Fatalf("expected bootstrap to converge: %+v", boot)
	}
	if boot.Traffic.Messages["handshake"] == 0 {
		t.Fatal("expected handshake traffic to be measured")
	}
	first := report.Probes[0]
	if !first.Delivered || !first.Acked || first.Transmissions != 2 || len(first.Path) != 2 {
		t.Fatalf("expected n003 → n006 via the hub in 2 hops: %+v", first)
	}
	if first.Path[0] != "n003>n000" || first.Path[1] != "n000>n006" {
		t.Fatalf("unexpected path %v", first.Path)
	}
	for _, p := range report.Phases {
		if !p.Converged {
			t.Fatalf("expected phase %q to converge on a tree: %+v", p.Name, p)
		}
	}
	if text := report.Text(); !strings.Contains(text, "n003 → n006") || !strings.Contains(text, "Arranque") {
		t.Fatalf("report missing expected sections:\n%s", text)
	}
}
