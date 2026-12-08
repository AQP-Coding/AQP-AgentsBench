package tui

import (
	"charm.land/lipgloss/v2"
)

// Theme slots. The hex values are the logo palette that internal/bench/render.go
// already uses for semantic colors (navy, ice white, circuit blue), so the TUI
// and the CLI reports look like one product. Slots are named by role; view code
// never uses a raw color. Status always comes with a word or symbol, so the
// interface keeps its meaning with NO_COLOR.
var (
	colorAccent = lipgloss.Color("#4AA8FF")
	colorIce    = lipgloss.Color("#DFF3FF")
	colorMuted  = lipgloss.Color("#7C8BA6")
	colorDanger = lipgloss.Color("#FF6B6B")
	colorOK     = lipgloss.Color("#3DDC97")
	colorWarn   = lipgloss.Color("#F5C451")

	styleTitle    = lipgloss.NewStyle().Bold(true).Foreground(colorIce)
	styleAccent   = lipgloss.NewStyle().Bold(true).Foreground(colorAccent)
	styleMuted    = lipgloss.NewStyle().Foreground(colorMuted)
	styleDanger   = lipgloss.NewStyle().Foreground(colorDanger)
	styleOK       = lipgloss.NewStyle().Foreground(colorOK)
	styleWarn     = lipgloss.NewStyle().Foreground(colorWarn)
	styleThinking = lipgloss.NewStyle().Italic(true).Foreground(colorMuted)
	styleSelected = lipgloss.NewStyle().Bold(true).Reverse(true)
	styleKey      = lipgloss.NewStyle().Foreground(colorAccent)
)
