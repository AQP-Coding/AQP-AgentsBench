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
// mountain) kept small enough to commit. Its sky is transparent, so the
// terminal's own background shows through.
//
//go:embed assets/logo.png
var logoPNG []byte

// logoLines renders the logo with half-block cells: each cell shows two
// vertically stacked pixels (see logoCell). The result is cols cells wide.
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
			line.WriteString(logoCell(pixel(x, row), pixel(x, row+1)))
		}
		lines = append(lines, line.String())
	}
	return lines, nil
}

// logoCell draws two stacked pixels. Mostly transparent pixels (alpha below
// half) get no color, so the terminal background shows: both transparent is a
// space, one opaque pixel is "▀" or "▄" in its color, and two opaque pixels are
// "▀" with the upper color in front of the lower one.
func logoCell(upper, lower color.Color) string {
	opaque := func(c color.Color) bool { _, _, _, a := c.RGBA(); return a >= 0x8000 }
	switch up, down := opaque(upper), opaque(lower); {
	case up && down:
		return lipgloss.NewStyle().Foreground(upper).Background(lower).Render("▀")
	case up:
		return lipgloss.NewStyle().Foreground(upper).Render("▀")
	case down:
		return lipgloss.NewStyle().Foreground(lower).Render("▄")
	default:
		return " "
	}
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
	// Average premultiplied channels, then un-premultiply, so transparent
	// pixels neither darken edges nor count as color.
	var r, g, bl, a, n uint64
	for py := y0; py < y1; py++ {
		for px := x0; px < x1; px++ {
			cr, cg, cb, ca := img.At(px, py).RGBA()
			r, g, bl, a, n = r+uint64(cr>>8), g+uint64(cg>>8), bl+uint64(cb>>8), a+uint64(ca>>8), n+1
		}
	}
	if a == 0 {
		return color.RGBA{}
	}
	return color.NRGBA{R: uint8(r * 255 / a), G: uint8(g * 255 / a), B: uint8(bl * 255 / a), A: uint8(a / n)}
}
