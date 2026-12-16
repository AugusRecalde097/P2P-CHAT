package tui

import (
	"hash/fnv"
	"image/color"

	"charm.land/lipgloss/v2"
)

// Paleta base de la interfaz.
var (
	colorFocus  = lipgloss.Color("#38BDF8") // borde del panel con foco
	colorBorder = lipgloss.Color("#374151") // borde inactivo
	colorSecure = lipgloss.Color("#10B981") // peer directo / AES-GCM
	colorRouted = lipgloss.Color("#F59E0B") // peer indirecto / salto a salto
	colorAccent = lipgloss.Color("#7DD3FC")
	colorMuted  = lipgloss.Color("#9CA3AF")
	colorDim    = lipgloss.Color("#6B7280")
	colorDark   = lipgloss.Color("#111827")
	colorDev    = lipgloss.Color("#FACC15")
	colorProd   = lipgloss.Color("#22C55E")
	colorUnread = lipgloss.Color("#F472B6")
)

// Paleta legible para nicks; el color se elige de forma determinista por ID.
var nickPalette = []color.Color{
	lipgloss.Color("#F472B6"),
	lipgloss.Color("#A78BFA"),
	lipgloss.Color("#60A5FA"),
	lipgloss.Color("#34D399"),
	lipgloss.Color("#FBBF24"),
	lipgloss.Color("#F87171"),
	lipgloss.Color("#2DD4BF"),
	lipgloss.Color("#FB923C"),
}

var (
	brandStyle   = lipgloss.NewStyle().Bold(true).Foreground(colorAccent)
	textStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("#E5E7EB"))
	mutedStyle   = lipgloss.NewStyle().Foreground(colorMuted)
	dimStyle     = lipgloss.NewStyle().Foreground(colorDim)
	systemStyle  = lipgloss.NewStyle().Foreground(colorDim).Italic(true)
	secureStyle  = lipgloss.NewStyle().Foreground(colorSecure)
	routedStyle  = lipgloss.NewStyle().Foreground(colorRouted)
	focusStyle   = lipgloss.NewStyle().Foreground(colorFocus).Bold(true)
	unreadStyle  = lipgloss.NewStyle().Foreground(colorUnread).Bold(true)
	ownNickStyle = lipgloss.NewStyle().Foreground(colorAccent).Bold(true)
	keyStyle     = lipgloss.NewStyle().Foreground(colorFocus)
	sectionStyle = lipgloss.NewStyle().Foreground(colorMuted).Bold(true)
)

func badge(text string, bg color.Color) string {
	return lipgloss.NewStyle().
		Bold(true).
		Foreground(colorDark).
		Background(bg).
		Padding(0, 1).
		Render(text)
}

// nickColor devuelve siempre el mismo color para un mismo ID de peer.
func nickColor(id string) color.Color {
	h := fnv.New32a()
	_, _ = h.Write([]byte(id))
	return nickPalette[h.Sum32()%uint32(len(nickPalette))]
}

func nickStyle(id string) lipgloss.Style {
	return lipgloss.NewStyle().Bold(true).Foreground(nickColor(id))
}
