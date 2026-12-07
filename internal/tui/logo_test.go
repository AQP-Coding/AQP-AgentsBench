package tui

import (
	"image/color"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestEmbeddedLogoRendersToRequestedWidth(t *testing.T) {
	for _, cols := range []int{12, 16, 24} {
		lines, err := logoLines(cols)
		if err != nil || len(lines) == 0 {
			t.Fatalf("cols %d: %v lines=%d", cols, err, len(lines))
		}
		for _, line := range lines {
			if w := ansi.StringWidth(line); w != cols {
				t.Fatalf("cols %d: line width %d", cols, w)
			}
		}
		if !strings.Contains(lines[0], "▀") {
			t.Fatal("half-block cells expected")
		}
	}
}

func TestLogoCellsLeaveTransparentPixelsUncolored(t *testing.T) {
	blue := color.RGBA{R: 40, G: 120, B: 220, A: 255}
	clear := color.RGBA{}
	if got := logoCell(clear, clear); got != " " {
		t.Fatalf("both transparent: %q", got)
	}
	if got := logoCell(blue, clear); !strings.Contains(got, "▀") || strings.Contains(got, "48;") {
		t.Fatalf("only the upper pixel: foreground ▀ without background: %q", got)
	}
	if got := logoCell(clear, blue); !strings.Contains(got, "▄") || strings.Contains(got, "48;") {
		t.Fatalf("only the lower pixel: foreground ▄ without background: %q", got)
	}
	if got := logoCell(blue, blue); !strings.Contains(got, "▀") || !strings.Contains(got, "48;") {
		t.Fatalf("both opaque: ▀ with foreground and background: %q", got)
	}
	lines, err := logoLines(28)
	if err != nil || len(lines) == 0 {
		t.Fatal(err)
	}
	if !strings.HasPrefix(lines[0], " ") {
		t.Fatalf("the sky in the top-left corner must be transparent: %q", lines[0])
	}
}
