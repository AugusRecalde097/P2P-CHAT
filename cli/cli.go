package cli

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"p2p-chat/node"
	"p2p-chat/protocol"
	"p2p-chat/ui"

	"github.com/fatih/color"
)

var (
	colorGreen   = color.New(color.FgGreen).SprintFunc()
	colorCyan    = color.New(color.FgCyan).SprintFunc()
	colorYellow  = color.New(color.FgYellow).SprintFunc()
	colorRed     = color.New(color.FgRed).SprintFunc()
	colorMagenta = color.New(color.FgMagenta).SprintFunc()
	colorGray    = color.New(color.FgWhite).SprintFunc()
)

type CLI struct {
	node *node.Node
	mu   sync.Mutex
}

func NewCLI(n *node.Node) *CLI {
	return &CLI{node: n}
}

func (c *CLI) printPromptLocked() {
	peers := len(c.node.ListPeers())
	status := colorGreen("●")
	if peers == 0 {
		status = colorRed("●")
	}
	fmt.Printf("[%s %d peers] > ", status, peers)
}

func (c *CLI) printIncoming(line string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	fmt.Print("\r\033[2K")
	fmt.Println(line)
	c.printPromptLocked()
}

func padRightRunes(s string, width int) string {
	n := utf8.RuneCountInString(s)
	if n >= width {
		return s
	}
	return s + strings.Repeat(" ", width-n)
}

func printWelcomeBanner() {
	const pad = 2
	title := "P2P CHAT V1.0.0"
	art := []string{
		"█████▄ ████▄ █████▄   ▄█████ ██  ██ ▄████▄ ██████",
		"██▄▄█▀  ▄██▀ ██▄▄█▀   ██     ██████ ██▄▄██   ██",
		"██     ███▄▄ ██       ▀█████ ██  ██ ██  ██   ██",
	}

	inner := 0
	for _, line := range art {
		if n := utf8.RuneCountInString(line); n > inner {
			inner = n
		}
	}
	inner += pad * 2

	indent := "        "
	top := "╔" + strings.Repeat("═", inner) + "╗"
	empty := "║" + strings.Repeat(" ", inner) + "║"
	bot := "╚" + strings.Repeat("═", inner) + "╝"

	fmt.Println()
	fmt.Println(colorCyan(indent + title))
	fmt.Println(colorCyan(indent + top))
	fmt.Println(colorCyan(indent + empty))
	for _, line := range art {
		content := padRightRunes(strings.Repeat(" ", pad)+line, inner)
		fmt.Println(colorCyan(indent + "║" + content + "║"))
	}
	fmt.Println(colorCyan(indent + empty))
	fmt.Println(colorCyan(indent + bot))
	fmt.Println()
}

func (c *CLI) showWelcome() {
	printWelcomeBanner()
	fmt.Printf("%s Tu ID: %s\n", colorGreen("➜"), colorYellow(c.node.ID[:8]))
	fmt.Printf("%s Nick: %s\n", colorGreen("➜"), colorYellow(c.node.Nick))
	fmt.Println(colorGray("───────────────────────────────────────"))
	fmt.Println(colorGray("Comandos disponibles:"))
	fmt.Printf("  %s - Conectar a un peer\n", colorCyan("/connect <ip:port>"))
	fmt.Printf("  %s - Ejemplo de conexión\n", colorCyan("/connect 127.0.0.1:5000"))
	fmt.Printf("  %s - Listar peers conectados\n", colorCyan("/peers"))
	fmt.Printf("  %s - Enviar mensaje directo\n", colorCyan("/msg <id> <mensaje>"))
	fmt.Printf("  %s - Enviar al chat global\n", colorCyan("/broadcast <mensaje>"))
	fmt.Printf("  %s - Cambiar nick\n", colorCyan("/nick <nuevoNick>"))
	fmt.Printf("  %s - Mostrar historial de conversación\n", colorCyan("/history"))
	fmt.Printf("  %s - Salir del chat\n", colorCyan("/exit"))
	fmt.Println(colorGray("───────────────────────────────────────\n"))
}

func (c *CLI) Start() {
	c.showWelcome()
	reader := bufio.NewReader(os.Stdin)

	for {
		c.mu.Lock()
		c.printPromptLocked()
		c.mu.Unlock()

		input, _ := reader.ReadString('\n')
		input = strings.TrimSpace(input)

		if input == "" {
			continue
		}

		if !strings.HasPrefix(input, "/") {
			msg := c.node.CreateChatMessage(input)
			c.node.RecordHistory(msg)
			c.node.Broadcast(msg, "")
			continue
		}

		c.handleCommand(input)
	}
}

func (c *CLI) handleCommand(line string) {
	parts := strings.Split(line, " ")

	cmd := parts[0]
	args := parts[1:]

	switch cmd {

	case "/connect":
		if len(args) != 1 {
			fmt.Println(colorRed("✗ Uso: /connect ip:port"))
			return
		}
		addr := args[0]
		parts := strings.Split(addr, ":")
		if len(parts) != 2 {
			fmt.Println(colorRed("✗ Formato inválido: usa ip:port"))
			return
		}
		ip := parts[0]
		port := parts[1]
		if port == c.node.Port && (ip == "127.0.0.1" || ip == "localhost") {
			fmt.Println(colorRed("✗ No puedes conectarte a tu propio puerto"))
			return
		}
		err := c.node.Connect(addr)
		if err != nil {
			fmt.Printf("%s Error al conectar: %s\n", colorRed("✗"), err.Error())
			return
		}

		fmt.Printf("%s Conectando a %s...\n", colorGreen("→"), colorYellow(addr))

	case "/peers":
		peers := c.node.ListPeers()
		if len(peers) == 0 {
			fmt.Println(colorYellow("⚠ No hay peers conectados"))
			return
		}
		fmt.Println(colorGreen("Peers conectados:"))
		for _, p := range peers {
			fmt.Printf("  %s %s\n", colorCyan("●"), colorMagenta(p))
		}

	case "/graph":
		c.renderNetworkView()

	case "/nick":
		if len(args) == 0 {
			fmt.Println(colorRed("✗ Uso: /nick <nuevoNick>"))
			return
		}
		newNick := strings.Join(args, " ")
		c.node.UpdateNick(newNick)
		fmt.Printf("%s Nick actualizado a %s\n", colorGreen("✓"), colorYellow(newNick))

	case "/msg":
		if len(args) < 2 {
			fmt.Println(colorRed("✗ Uso: /msg <id> <mensaje>"))
			return
		}

		shortID := args[0]
		text := strings.Join(args[1:], " ")

		fullID, ok := c.node.ResolveShortID(shortID)
		if !ok {
			fmt.Println(colorRed("✗ Peer no encontrado"))
			return
		}

		msg := c.node.CreateChatMessage(text)
		msg.ToID = &fullID
		c.node.RecordHistory(msg)
		c.node.SendTo(fullID, msg)

	case "/broadcast":
		if len(args) == 0 {
			fmt.Println(colorRed("✗ Uso: /broadcast <mensaje>"))
			return
		}
		text := strings.Join(args, " ")
		msg := c.node.CreateChatMessage(text)
		c.node.RecordHistory(msg)
		c.node.Broadcast(msg, "")

	case "/history":
		history := c.node.History()
		if len(history) == 0 {
			fmt.Println(colorYellow("No hay historial todavía"))
			return
		}

		fmt.Println(colorGreen("Historial de conversación:"))
		for _, msg := range history {
			var payload protocol.ChatPayload
			json.Unmarshal(msg.Payload, &payload)

			timestamp := time.Unix(msg.Timestamp, 0).Format("15:04:05")
			direction := ""
			if msg.ToID != nil {
				if msg.FromID == c.node.ID {
					direction = fmt.Sprintf("[DM → %s]", (*msg.ToID)[:6])
				} else {
					direction = fmt.Sprintf("[DM ← %s]", msg.FromNick)
				}
			} else {
				direction = "[CHAT]"
			}

			fmt.Printf("  %s %s %s\n", colorCyan(direction), colorYellow(timestamp), colorGray(payload.Message))
		}

	case "/exit":
		fmt.Println(colorGreen("Saliendo del chat..."))
		os.Exit(0)

	default:
		fmt.Println(colorRed("✗ Comando desconocido: " + cmd))
	}
}

func (c *CLI) renderNetworkView() {
	peerInfos := make([]ui.PeerInfo, 0)
	for _, p := range c.node.ListPeersConnect() {
		peerInfos = append(peerInfos, ui.PeerInfo{
			Nick:      p.Nick,
			Connected: p.Connected,
			Known:     p.Known,
		})
	}

	view := ui.RenderNetwork(c.node.Nick, peerInfos)
	fmt.Println(colorCyan(view))
}

func (c *CLI) ListenEvents() {
	for ev := range c.node.Events {

		switch ev.Type {

		case "chat":
			msg := ev.Data.(protocol.Message)

			var payload protocol.ChatPayload
			json.Unmarshal(msg.Payload, &payload)

			encrypted := ""
			// if msg.Encrypted {
			// 	encrypted = " 🔒"
			// }

			formattedTime := time.Unix(msg.Timestamp, 0).Format("15:04:05")

			if msg.ToID != nil {
				c.printIncoming(fmt.Sprintf("%s %s %s%s %s",
					colorMagenta("[DM]"),
					colorYellow(formattedTime),
					colorCyan(msg.FromNick),
					encrypted,
					colorGray(payload.Message),
				))
			} else {
				c.printIncoming(fmt.Sprintf("%s %s %s%s %s",
					colorGreen("[CHAT]"),
					colorYellow(formattedTime),
					colorCyan(msg.FromNick),
					encrypted,
					colorGray(payload.Message),
				))
			}

		case "ack":
			c.printIncoming(fmt.Sprintf("%s Mensaje entregado", colorGreen("✓")))

		case "system":
			c.printIncoming(fmt.Sprintf("%s %s", colorYellow("[SYSTEM]"), colorGray(ev.Data)))
		}
	}
}
