package tui

import (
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
