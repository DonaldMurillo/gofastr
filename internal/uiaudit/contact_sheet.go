package uiaudit

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"os"
	"strings"
)

// ContactTile is one labeled screenshot panel in a composite Tier 2 contact sheet.
type ContactTile struct {
	Label string
	PNG   []byte
}

type decodedContactTile struct {
	label string
	img   *image.RGBA
}

// BuildContactSheet stitches viewport/scheme screenshots and optional anchors into one labeled PNG.
func BuildContactSheet(tiles []ContactTile) ([]byte, error) {
	const (
		tileW   = 420
		maxH    = 520
		hdrH    = 28
		gutter  = 16
		maxCols = 4
	)
	decoded := decodeContactTiles(tiles, tileW, maxH)
	if len(decoded) == 0 {
		return nil, fmt.Errorf("contact sheet has no valid PNG tiles")
	}

	cols := min(len(decoded), maxCols)
	rows := (len(decoded) + cols - 1) / cols
	rowHeights := computeContactRowHeights(decoded, cols, rows, hdrH)

	totalW := gutter + cols*(tileW+gutter)
	totalH := gutter
	for _, rh := range rowHeights {
		totalH += rh + gutter
	}

	canvas := image.NewRGBA(image.Rect(0, 0, totalW, totalH))
	bgCol := color.RGBA{R: 15, G: 15, B: 18, A: 255}
	draw.Draw(canvas, canvas.Bounds(), &image.Uniform{C: bgCol}, image.Point{}, draw.Src)

	yOff := gutter
	for r := 0; r < rows; r++ {
		for c := 0; c < cols; c++ {
			idx := r*cols + c
			if idx >= len(decoded) {
				break
			}
			drawContactTile(canvas, decoded[idx], gutter+c*(tileW+gutter), yOff, tileW, hdrH)
		}
		yOff += rowHeights[r] + gutter
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, canvas); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func decodeContactTiles(tiles []ContactTile, tileW, maxH int) []decodedContactTile {
	decoded := make([]decodedContactTile, 0, len(tiles))
	for _, t := range tiles {
		if len(t.PNG) == 0 {
			continue
		}
		src, _, err := image.Decode(bytes.NewReader(t.PNG))
		if err != nil {
			continue
		}
		decoded = append(decoded, decodedContactTile{
			label: strings.ToUpper(strings.TrimSpace(t.Label)),
			img:   resizeNearestArea(src, tileW, maxH),
		})
	}
	return decoded
}

func computeContactRowHeights(decoded []decodedContactTile, cols, rows, hdrH int) []int {
	rowHeights := make([]int, rows)
	for i, dt := range decoded {
		r := i / cols
		if h := hdrH + dt.img.Bounds().Dy(); h > rowHeights[r] {
			rowHeights[r] = h
		}
	}
	return rowHeights
}

func drawContactTile(canvas *image.RGBA, dt decodedContactTile, x, y, tileW, hdrH int) {
	hdrCol := color.RGBA{R: 28, G: 28, B: 34, A: 255}
	borderCol := color.RGBA{R: 63, G: 63, B: 70, A: 255}
	labelCol := color.RGBA{R: 244, G: 244, B: 245, A: 255}
	imgH := dt.img.Bounds().Dy()

	draw.Draw(canvas, image.Rect(x, y, x+tileW, y+hdrH), &image.Uniform{C: hdrCol}, image.Point{}, draw.Src)
	drawBitmapLabel(canvas, x+10, y+7, dt.label, labelCol, 2)
	draw.Draw(canvas, image.Rect(x, y+hdrH, x+dt.img.Bounds().Dx(), y+hdrH+imgH), dt.img, image.Point{}, draw.Src)
	drawRectBorder(canvas, image.Rect(x, y, x+tileW, y+hdrH+imgH), borderCol)
}

// BuildRouteContactSheet assembles standard route screenshots and anchors into one composite PNG.
func BuildRouteContactSheet(nodes []AuditNode, route string, anchors TasteAnchors) ([]byte, []string, error) {
	var tiles []ContactTile
	var labels []string
	appendTile := func(label string, pngBytes []byte) {
		if len(pngBytes) > 0 {
			tiles = append(tiles, ContactTile{Label: label, PNG: pngBytes})
			labels = append(labels, label)
		}
	}

	appendTile("DESKTOP-LIGHT", findRouteScreenshot(nodes, route, "desktop", "light"))
	appendTile("DESKTOP-DARK", findRouteScreenshot(nodes, route, "desktop", "dark"))
	appendTile("MOBILE-LIGHT", findRouteScreenshot(nodes, route, "mobile", "light"))
	if len(tiles) == 0 {
		tiles, labels = collectFallbackRouteTiles(nodes, route)
	}
	appendAnchorTile(&tiles, &labels, "ANCHOR-GOLDEN", anchors.Golden)
	appendAnchorTile(&tiles, &labels, "ANCHOR-ANTI", anchors.AntiGolden)

	if len(tiles) == 0 {
		return nil, nil, fmt.Errorf("no screenshots available for route %s", route)
	}
	sheet, err := BuildContactSheet(tiles)
	return sheet, labels, err
}

func findRouteScreenshot(nodes []AuditNode, route, vp, scheme string) []byte {
	for _, n := range nodes {
		if n.Route == route && n.Viewport == vp && n.Scheme == scheme && n.Snapshot != nil && len(n.Snapshot.ScreenshotPNG) > 0 {
			return n.Snapshot.ScreenshotPNG
		}
	}
	return nil
}

func collectFallbackRouteTiles(nodes []AuditNode, route string) ([]ContactTile, []string) {
	var tiles []ContactTile
	var labels []string
	for _, n := range nodes {
		if n.Route != route || n.Snapshot == nil || len(n.Snapshot.ScreenshotPNG) == 0 {
			continue
		}
		lbl := strings.ToUpper(n.Viewport + "-" + n.Scheme)
		tiles = append(tiles, ContactTile{Label: lbl, PNG: n.Snapshot.ScreenshotPNG})
		labels = append(labels, lbl)
		if len(tiles) >= 3 {
			break
		}
	}
	return tiles, labels
}

func appendAnchorTile(tiles *[]ContactTile, labels *[]string, label, path string) {
	if path == "" {
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return
	}
	*tiles = append(*tiles, ContactTile{Label: label, PNG: raw})
	*labels = append(*labels, label)
}

func resizeNearestArea(src image.Image, dstW, maxH int) *image.RGBA {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	if sw <= 0 || sh <= 0 {
		return image.NewRGBA(image.Rect(0, 0, dstW, 100))
	}
	dstH := clampInt(int(math.Round(float64(sh)*float64(dstW)/float64(sw))), 1, maxH)
	out := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	sx := float64(sw) / float64(dstW)
	sy := float64(sh) / float64(dstH)
	for y := 0; y < dstH; y++ {
		y0, y1 := sampleAxisBounds(sb.Min.Y, sb.Max.Y, y, sy)
		for x := 0; x < dstW; x++ {
			x0, x1 := sampleAxisBounds(sb.Min.X, sb.Max.X, x, sx)
			if c, ok := averageRectRGBA(src, x0, y0, x1, y1); ok {
				out.SetRGBA(x, y, c)
			}
		}
	}
	return out
}

func averageRectRGBA(src image.Image, x0, y0, x1, y1 int) (color.RGBA, bool) {
	stepY := max(1, (y1-y0)/2)
	stepX := max(1, (x1-x0)/2)
	var rSum, gSum, bSum, aSum, cnt uint64
	for py := y0; py < y1; py += stepY {
		for px := x0; px < x1; px += stepX {
			r, g, b, a := src.At(px, py).RGBA()
			rSum += uint64(r)
			gSum += uint64(g)
			bSum += uint64(b)
			aSum += uint64(a)
			cnt++
		}
	}
	if cnt == 0 {
		return color.RGBA{}, false
	}
	return color.RGBA{
		R: uint8((rSum / cnt) >> 8),
		G: uint8((gSum / cnt) >> 8),
		B: uint8((bSum / cnt) >> 8),
		A: uint8((aSum / cnt) >> 8),
	}, true
}

func drawRectBorder(dst *image.RGBA, r image.Rectangle, c color.RGBA) {
	for x := r.Min.X; x < r.Max.X; x++ {
		dst.SetRGBA(x, r.Min.Y, c)
		dst.SetRGBA(x, r.Max.Y-1, c)
	}
	for y := r.Min.Y; y < r.Max.Y; y++ {
		dst.SetRGBA(r.Min.X, y, c)
		dst.SetRGBA(r.Max.X-1, y, c)
	}
}

var tinyFont5x7 = map[rune][7]uint8{
	'A': {0x0E, 0x11, 0x11, 0x1F, 0x11, 0x11, 0x11},
	'B': {0x1E, 0x11, 0x11, 0x1E, 0x11, 0x11, 0x1E},
	'C': {0x0E, 0x11, 0x10, 0x10, 0x10, 0x11, 0x0E},
	'D': {0x1C, 0x12, 0x11, 0x11, 0x11, 0x12, 0x1C},
	'E': {0x1F, 0x10, 0x10, 0x1E, 0x10, 0x10, 0x1F},
	'F': {0x1F, 0x10, 0x10, 0x1E, 0x10, 0x10, 0x10},
	'G': {0x0E, 0x11, 0x10, 0x17, 0x11, 0x11, 0x0E},
	'H': {0x11, 0x11, 0x11, 0x1F, 0x11, 0x11, 0x11},
	'I': {0x0E, 0x04, 0x04, 0x04, 0x04, 0x04, 0x0E},
	'J': {0x07, 0x02, 0x02, 0x02, 0x12, 0x12, 0x0C},
	'K': {0x11, 0x12, 0x14, 0x18, 0x14, 0x12, 0x11},
	'L': {0x10, 0x10, 0x10, 0x10, 0x10, 0x10, 0x1F},
	'M': {0x11, 0x1B, 0x15, 0x15, 0x11, 0x11, 0x11},
	'N': {0x11, 0x19, 0x15, 0x13, 0x11, 0x11, 0x11},
	'O': {0x0E, 0x11, 0x11, 0x11, 0x11, 0x11, 0x0E},
	'P': {0x1E, 0x11, 0x11, 0x1E, 0x10, 0x10, 0x10},
	'Q': {0x0E, 0x11, 0x11, 0x11, 0x15, 0x12, 0x0D},
	'R': {0x1E, 0x11, 0x11, 0x1E, 0x14, 0x12, 0x11},
	'S': {0x0F, 0x10, 0x10, 0x0E, 0x01, 0x01, 0x1E},
	'T': {0x1F, 0x04, 0x04, 0x04, 0x04, 0x04, 0x04},
	'U': {0x11, 0x11, 0x11, 0x11, 0x11, 0x11, 0x0E},
	'V': {0x11, 0x11, 0x11, 0x11, 0x11, 0x0A, 0x04},
	'W': {0x11, 0x11, 0x11, 0x15, 0x15, 0x1B, 0x11},
	'X': {0x11, 0x11, 0x0A, 0x04, 0x0A, 0x11, 0x11},
	'Y': {0x11, 0x11, 0x0A, 0x04, 0x04, 0x04, 0x04},
	'Z': {0x1F, 0x01, 0x02, 0x04, 0x08, 0x10, 0x1F},
	'0': {0x0E, 0x11, 0x13, 0x15, 0x19, 0x11, 0x0E},
	'1': {0x04, 0x0C, 0x04, 0x04, 0x04, 0x04, 0x0E},
	'2': {0x0E, 0x11, 0x01, 0x06, 0x08, 0x10, 0x1F},
	'3': {0x1E, 0x01, 0x01, 0x0E, 0x01, 0x01, 0x1E},
	'4': {0x02, 0x06, 0x0A, 0x12, 0x1F, 0x02, 0x02},
	'5': {0x1F, 0x10, 0x1E, 0x01, 0x01, 0x11, 0x0E},
	'6': {0x0E, 0x10, 0x10, 0x1E, 0x11, 0x11, 0x0E},
	'7': {0x1F, 0x01, 0x02, 0x04, 0x08, 0x08, 0x08},
	'8': {0x0E, 0x11, 0x11, 0x0E, 0x11, 0x11, 0x0E},
	'9': {0x0E, 0x11, 0x11, 0x0F, 0x01, 0x01, 0x0E},
	'-': {0x00, 0x00, 0x00, 0x1F, 0x00, 0x00, 0x00},
	'_': {0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x1F},
	':': {0x00, 0x04, 0x04, 0x00, 0x04, 0x04, 0x00},
	'/': {0x01, 0x02, 0x02, 0x04, 0x08, 0x08, 0x10},
	' ': {0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00},
}

func drawBitmapLabel(dst *image.RGBA, x0, y0 int, text string, c color.RGBA, scale int) {
	if scale < 1 {
		scale = 1
	}
	cx := x0
	for _, ch := range strings.ToUpper(text) {
		glyph, ok := tinyFont5x7[ch]
		if !ok {
			glyph = tinyFont5x7[' ']
		}
		drawBitmapGlyph(dst, cx, y0, glyph, c, scale)
		cx += 6 * scale
	}
}

func drawBitmapGlyph(dst *image.RGBA, cx, y0 int, glyph [7]uint8, c color.RGBA, scale int) {
	for row := 0; row < 7; row++ {
		bits := glyph[row]
		for col := 0; col < 5; col++ {
			if (bits & (1 << (4 - col))) != 0 {
				fillScaledPixel(dst, cx+col*scale, y0+row*scale, scale, c)
			}
		}
	}
}

func fillScaledPixel(dst *image.RGBA, px0, py0, scale int, c color.RGBA) {
	bounds := dst.Bounds()
	for sy := 0; sy < scale; sy++ {
		for sx := 0; sx < scale; sx++ {
			px, py := px0+sx, py0+sy
			if image.Pt(px, py).In(bounds) {
				dst.SetRGBA(px, py, c)
			}
		}
	}
}
