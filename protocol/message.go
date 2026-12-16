package protocol

import "encoding/json"

type Message struct {
	ID        string          `json:"id"`
	Type      string          `json:"type"`
	FromID    string          `json:"from_id"`
	FromNick  string          `json:"from_nick"`
	ToID      *string         `json:"to_id,omitempty"`
	Timestamp int64           `json:"timestamp"`
	TTL       int             `json:"ttl,omitempty"`
	Payload   json.RawMessage `json:"payload"`
	IV        string          `json:"iv,omitempty"`
	Encrypted bool            `json:"encrypted,omitempty"`
	// Caps anuncia capacidades opcionales del emisor (va en el handshake
	// inicial). No es parte de la firma: los nodos viejos lo ignoran.
	Caps []string `json:"caps,omitempty"`
}

// CapRoutes: el emisor entiende el mensaje "routes".
const CapRoutes = "routes"

// HasCap indica si el mensaje anuncia una capacidad.
func (m Message) HasCap(name string) bool {
	for _, c := range m.Caps {
		if c == name {
			return true
		}
	}
	return false
}

type ChatPayload struct {
	Message string `json:"message"`
}

type PeerInfo struct {
	NodeID string `json:"node_id"`
	Nick   string `json:"nick"`
}

type HandshakePayload struct {
	NodeID        string     `json:"node_id"`
	Nick          string     `json:"nick"`
	PublicKey     string     `json:"public_key"`
	KnownPeers    []PeerInfo `json:"known_peers,omitempty"`
	SignPublicKey string     `json:"sign_public_key"`
	Signature     string     `json:"signature,omitempty"`
}

type AckPayload struct {
	MessageID string `json:"message_id"`
}

// RouteEntry es un destino anunciado con su distancia en saltos desde quien
// lo anuncia.
type RouteEntry struct {
	NodeID string `json:"node_id"`
	Nick   string `json:"nick,omitempty"`
	Hops   int    `json:"hops"`
}

// RoutesPayload es lo que un nodo anuncia a un vecino (mensaje "routes").
// Sin Delta es la tabla completa y lo que no aparece se considera retirado.
// Con Delta trae solo los cambios desde el anuncio anterior por la misma
// conexión; un destino con Hops mayor o igual al máximo (8) se retira.
type RoutesPayload struct {
	Delta  bool         `json:"delta,omitempty"`
	Routes []RouteEntry `json:"routes"`
}
