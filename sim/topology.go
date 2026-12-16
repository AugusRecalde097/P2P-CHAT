package sim

import (
	"fmt"
	"math/rand"
	"sort"
)

// Topology es un grafo no dirigido de enlaces TCP entre nodos (por índice).
type Topology struct {
	adj []map[int]bool
}

func NewTopology(n int) *Topology {
	t := &Topology{}
	for i := 0; i < n; i++ {
		t.AddNode()
	}
	return t
}

// AddNode agrega un nodo sin enlaces y devuelve su índice.
func (t *Topology) AddNode() int {
	t.adj = append(t.adj, make(map[int]bool))
	return len(t.adj) - 1
}

func (t *Topology) Len() int { return len(t.adj) }

func (t *Topology) AddEdge(a, b int) bool {
	if a == b || t.adj[a][b] {
		return false
	}
	t.adj[a][b] = true
	t.adj[b][a] = true
	return true
}

func (t *Topology) RemoveEdge(a, b int) {
	delete(t.adj[a], b)
	delete(t.adj[b], a)
}

func (t *Topology) RemoveNode(a int) {
	for b := range t.adj[a] {
		delete(t.adj[b], a)
	}
	t.adj[a] = make(map[int]bool)
}

func (t *Topology) Degree(a int) int { return len(t.adj[a]) }

func (t *Topology) Neighbors(a int) []int {
	out := make([]int, 0, len(t.adj[a]))
	for b := range t.adj[a] {
		out = append(out, b)
	}
	sort.Ints(out)
	return out
}

// Edges devuelve los enlaces con a < b, en orden estable.
func (t *Topology) Edges() [][2]int {
	var edges [][2]int
	for a := range t.adj {
		for _, b := range t.Neighbors(a) {
			if a < b {
				edges = append(edges, [2]int{a, b})
			}
		}
	}
	return edges
}

// BFS devuelve la distancia en saltos desde src a cada nodo (-1 si no hay camino).
// Con enlaces sin peso, BFS da el camino más corto en O(V+E).
func (t *Topology) BFS(src int) []int {
	dist := make([]int, len(t.adj))
	for i := range dist {
		dist[i] = -1
	}
	dist[src] = 0
	queue := []int{src}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for next := range t.adj[cur] {
			if dist[next] < 0 {
				dist[next] = dist[cur] + 1
				queue = append(queue, next)
			}
		}
	}
	return dist
}

// Diameter es el camino más corto más largo entre nodos alcanzables.
func (t *Topology) Diameter() int {
	diameter := 0
	for src := range t.adj {
		for _, d := range t.BFS(src) {
			diameter = max(diameter, d)
		}
	}
	return diameter
}

// Generate construye topologías conexas reproducibles a partir de la semilla.
//
//   - random: árbol aleatorio (cada nodo se une a uno anterior, como si se
//     fueran sumando a la red) más enlaces al azar hasta el grado medio pedido.
//   - ring: anillo; diámetro n/2, el peor caso para el TTL.
//   - star: un hub conectado a todos; el peor caso de carga para un nodo.
//   - smallworld: anillo más atajos aleatorios.
func Generate(kind string, n, degree int, rng *rand.Rand) (*Topology, error) {
	if n < 2 {
		return nil, fmt.Errorf("se necesitan al menos 2 nodos")
	}
	t := NewTopology(n)
	switch kind {
	case "random":
		for i := 1; i < n; i++ {
			t.AddEdge(i, rng.Intn(i))
		}
		t.addRandomEdges(n*degree/2, rng)
	case "ring":
		for i := 0; i < n; i++ {
			t.AddEdge(i, (i+1)%n)
		}
	case "star":
		for i := 1; i < n; i++ {
			t.AddEdge(0, i)
		}
	case "smallworld":
		for i := 0; i < n; i++ {
			t.AddEdge(i, (i+1)%n)
		}
		t.addRandomEdges(n*max(degree, 2)/2, rng)
	default:
		return nil, fmt.Errorf("topología desconocida %q (random, ring, star, smallworld)", kind)
	}
	return t, nil
}

func (t *Topology) addRandomEdges(target int, rng *rand.Rand) {
	n := t.Len()
	maxEdges := n * (n - 1) / 2
	target = min(target, maxEdges)
	count := len(t.Edges())
	for attempts := 0; count < target && attempts < target*50; attempts++ {
		if t.AddEdge(rng.Intn(n), rng.Intn(n)) {
			count++
		}
	}
}
