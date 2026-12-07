package tui

import (
	"bytes"
	_ "embed"
	"image"
	"image/color"
	_ "image/png" // the embedded logo is a PNG
	"strings"

	"charm.land/lipgloss/v2"
)

// logoPNG is a downscaled, cropped copy of the project logo (the circuit
// mountain on navy) kept small enough to commit.
//
//go:embed assets/logo.png
var logoPNG []byte

// logoLines renders the logo with half-block cells: each cell shows two
// vertically stacked pixels, the upper one as foreground and the lower one as
// background of "▀". The result is cols cells wide.
func logoLines(cols int) ([]string, error) {
	img, _, err := image.Decode(bytes.NewReader(logoPNG))
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
	if cols < 1 || b.Dx() == 0 || b.Dy() == 0 {
		return nil, nil
	}
	pixelRows := cols * b.Dy() / b.Dx()
	pixelRows += pixelRows % 2
	if pixelRows < 2 {
		pixelRows = 2
	}
	pixel := func(x, y int) color.Color { return areaAverage(img, b, x, y, cols, pixelRows) }
	lines := make([]string, 0, pixelRows/2)
	for row := 0; row < pixelRows; row += 2 {
		var line strings.Builder
		for x := 0; x < cols; x++ {
			cell := lipgloss.NewStyle().Foreground(pixel(x, row)).Background(pixel(x, row+1))
			line.WriteString(cell.Render("▀"))
		}
		lines = append(lines, line.String())
	}
	return lines, nil
}

// areaAverage averages the source pixels covered by target pixel (x, y).
func areaAverage(img image.Image, b image.Rectangle, x, y, cols, rows int) color.Color {
	x0, x1 := b.Min.X+x*b.Dx()/cols, b.Min.X+(x+1)*b.Dx()/cols
	y0, y1 := b.Min.Y+y*b.Dy()/rows, b.Min.Y+(y+1)*b.Dy()/rows
	if x1 <= x0 {
		x1 = x0 + 1
	}
	if y1 <= y0 {
		y1 = y0 + 1
	}
	var r, g, bl, n uint64
	for py := y0; py < y1; py++ {
		for px := x0; px < x1; px++ {
			cr, cg, cb, _ := img.At(px, py).RGBA()
			r, g, bl, n = r+uint64(cr>>8), g+uint64(cg>>8), bl+uint64(cb>>8), n+1
		}
	}
	return color.RGBA{R: uint8(r / n), G: uint8(g / n), B: uint8(bl / n), A: 255}
}
