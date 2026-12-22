package canvaspng

import (
	"cmp"
	"image"
	"math"
	"slices"

	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas"
	"github.com/DonaldMurillo/gofastr/internal/csscolor"
	"golang.org/x/image/draw"
)

// rgba is a color with its alpha multiplied in.
type rgba [4]float32

func (c rgba) times(f float32) rgba { return rgba{c[0] * f, c[1] * f, c[2] * f, c[3] * f} }

type source interface{ at(x, y int) rgba }

type paint interface{ under(m matrix) source }

type solid rgba

func (s solid) at(int, int) rgba      { return rgba(s) }
func (s solid) under(m matrix) source { return s }

type stop struct {
	at    float64
	color [4]float64
}

type gradient struct {
	back     matrix
	position func(x, y float64) (t float64, ok bool)
	stops    []stop
	// oklab blends in OKLab, as Chrome does when one of the colors is written
	// in a color space of its own. Color.Alpha writes such a color.
	oklab bool
}

func (t tokens) gradient(g *canvas.Gradient) (gradient, error) {
	out := gradient{position: positionOf(g.Coords())}
	for _, s := range g.Stops() {
		color, spaced, err := t.lookup(s.Color)
		if err != nil {
			return gradient{}, err
		}
		out.stops = append(out.stops, stop{s.At, color})
		out.oklab = out.oklab || spaced
	}
	if out.oklab {
		for i, s := range out.stops {
			c := &out.stops[i].color
			c[0], c[1], c[2] = csscolor.OKLab(s.color[0], s.color[1], s.color[2])
		}
	}
	slices.SortStableFunc(out.stops, func(a, b stop) int { return cmp.Compare(a.at, b.at) })
	return out, nil
}

func (g gradient) under(m matrix) source {
	back, ok := m.inverse()
	if !ok || g.position == nil {
		return solid{}
	}
	g.back = back
	return g
}

func positionOf(c []float64) func(x, y float64) (float64, bool) {
	switch len(c) {
	case 3:
		return func(x, y float64) (float64, bool) {
			turn := (math.Atan2(y-c[2], x-c[1]) - c[0]) / (2 * math.Pi)
			return turn - math.Floor(turn), true
		}
	case 4:
		dx, dy := c[2]-c[0], c[3]-c[1]
		if dx == 0 && dy == 0 {
			return nil
		}
		return func(x, y float64) (float64, bool) {
			return ((x-c[0])*dx + (y-c[1])*dy) / (dx*dx + dy*dy), true
		}
	}
	return radial(c[0], c[1], c[2], c[3], c[4], c[5])
}

// radial finds the last circle between the two that passes through a point and
// has a radius.
func radial(x0, y0, r0, x1, y1, r1 float64) func(x, y float64) (float64, bool) {
	dx, dy, dr := x1-x0, y1-y0, r1-r0
	if dx == 0 && dy == 0 && dr == 0 {
		return nil
	}
	a := dx*dx + dy*dy - dr*dr
	return func(x, y float64) (float64, bool) {
		px, py := x-x0, y-y0
		b, c := px*dx+py*dy+r0*dr, px*px+py*py-r0*r0
		first, last, ok := roots(a, b, c)
		if !ok {
			return 0, false
		}
		if r0+last*dr >= 0 {
			return last, true
		}
		return first, r0+first*dr >= 0
	}
}

// roots solves a·t² - 2b·t + c = 0.
func roots(a, b, c float64) (first, last float64, ok bool) {
	if math.Abs(a) < 1e-9 {
		t := c / (2 * b)
		return t, t, b != 0
	}
	under := b*b - a*c
	if under < 0 {
		return 0, 0, false
	}
	root := math.Sqrt(under)
	t, u := (b+root)/a, (b-root)/a
	return min(t, u), max(t, u), true
}

func (g gradient) at(x, y int) rgba {
	p := g.back.at(float64(x)+0.5, float64(y)+0.5)
	t, ok := g.position(p.x, p.y)
	if !ok {
		return rgba{}
	}
	color := g.stops[len(g.stops)-1].color
	for i, s := range g.stops {
		if t >= s.at {
			continue
		}
		color = s.color
		if i > 0 {
			from := g.stops[i-1]
			share := (t - from.at) / (s.at - from.at)
			for k := range color {
				color[k] = from.color[k] + (s.color[k]-from.color[k])*share
			}
		}
		break
	}
	if g.oklab {
		color[0], color[1], color[2] = csscolor.FromOKLab(color[0], color[1], color[2])
	}
	return premultiply(color)
}

func premultiply(c [4]float64) rgba {
	return rgba{float32(c[0] * c[3]), float32(c[1] * c[3]), float32(c[2] * c[3]), float32(c[3])}
}

type picture struct {
	back matrix
	img  *image.RGBA
}

func (p *painter) newPicture(url canvas.ImageURL, from, to canvas.Rect) source {
	img := p.images[url]
	from.X, from.Y = from.X+float64(img.Bounds().Min.X), from.Y+float64(img.Bounds().Min.Y)
	part := image.Rect(int(math.Floor(from.X)), int(math.Floor(from.Y)), int(math.Ceil(from.X+from.W)), int(math.Ceil(from.Y+from.H))).Intersect(img.Bounds())
	sx, sy := to.W/from.W, to.H/from.H
	back, ok := p.m.mul(matrix{sx, 0, 0, sy, to.X - from.X*sx, to.Y - from.Y*sy}).inverse()
	if part.Dx()*part.Dy() > maxPixels {
		part = part.Intersect(p.inSight(back))
	}
	if part.Empty() || !ok {
		return solid{}
	}
	size := fit(part.Size(), back)
	small := p.resized.get(img, imageSize{url, part, size})
	sx, sy = float64(size.X)/float64(part.Dx()), float64(size.Y)/float64(part.Dy())
	local := matrix{sx, 0, 0, sy, -float64(part.Min.X) * sx, -float64(part.Min.Y) * sy}
	return picture{back: local.mul(back), img: small}
}

// fit is the size to resize an image to. Up to twice as many pixels each way
// as the picture has are left to picture.at.
func fit(size image.Point, back matrix) image.Point {
	if by := math.Hypot(back.a, back.c); by > 2 {
		size.X = max(1, int(math.Round(float64(size.X)/by)))
	}
	if by := math.Hypot(back.b, back.d); by > 2 {
		size.Y = max(1, int(math.Round(float64(size.Y)/by)))
	}
	// The part of a turned image that is in sight has corners that are not.
	if over := math.Sqrt(float64(size.X) * float64(size.Y) / maxResized); over > 1 {
		size.X, size.Y = int(float64(size.X)/over), int(float64(size.Y)/over)
	}
	return size
}

// inSight is the part of an image the views show, and what is blended into it.
func (p *painter) inSight(back matrix) image.Rectangle {
	var corners polygon
	for _, v := range p.views() {
		for _, q := range []point{v.lo, v.hi, {v.lo.x, v.hi.y}, {v.hi.x, v.lo.y}} {
			corners = append(corners, back.at(q.x, q.y))
		}
	}
	return pixelBounds([]polygon{corners}).Inset(-int(math.Ceil(back.size())) - 2)
}

type imageSize struct {
	url  canvas.ImageURL
	part image.Rectangle
	to   image.Point
}

type resized struct {
	kept   map[imageSize]*image.RGBA
	pixels int
}

func (r *resized) get(img image.Image, size imageSize) *image.RGBA {
	if small := r.kept[size]; small != nil {
		return small
	}
	small := resize(img, size.part, size.to)
	pixels := size.to.X * size.to.Y
	if r.pixels += pixels; r.kept == nil || r.pixels > maxPixels {
		r.kept, r.pixels = map[imageSize]*image.RGBA{}, pixels
	}
	r.kept[size] = small
	return small
}

// resize is draw.BiLinear.Scale, which would hold 32 bytes for each column of
// the result in each row of the part, for a size no larger than the part.
func resize(img image.Image, part image.Rectangle, to image.Point) *image.RGBA {
	small := image.NewRGBA(image.Rectangle{Max: to})
	line := image.NewRGBA64(image.Rect(0, 0, to.X, 1))
	across := draw.BiLinear.NewScaler(to.X, 1, part.Dx(), 1)
	upper, lower := mean{sum: make([]float32, 4*to.X)}, mean{sum: make([]float32, 4*to.X)}
	row := -1
	for y := range part.Dy() {
		across.Scale(line, line.Rect, img, image.Rect(part.Min.X, part.Min.Y+y, part.Max.X, part.Min.Y+y+1), draw.Src, nil)
		at := (float64(y)+0.5)*float64(to.Y)/float64(part.Dy()) - 0.5
		if top := int(math.Floor(at)); top > row {
			upper.write(small, row)
			upper, lower, row = lower, upper, top
		}
		share := float32(at - float64(row))
		upper.add(line, 1-share)
		lower.add(line, share)
	}
	upper.write(small, row)
	return small
}

type mean struct {
	sum    []float32
	weight float32
}

func (m *mean) add(line *image.RGBA64, weight float32) {
	if weight == 0 {
		return
	}
	for i := range m.sum {
		m.sum[i] += weight * float32(uint16(line.Pix[2*i])<<8|uint16(line.Pix[2*i+1]))
	}
	m.weight += weight
}

// write puts the mean in a row, if there is such a row, and starts again.
func (m *mean) write(img *image.RGBA, row int) {
	if row >= 0 {
		for i, v := range m.sum {
			img.Pix[row*img.Stride+i] = uint8(uint32(min(v/m.weight+0.5, 65535)) >> 8)
		}
	}
	clear(m.sum)
	m.weight = 0
}

func (p picture) at(x, y int) rgba {
	at := p.back.at(float64(x)+0.5, float64(y)+0.5)
	at.x, at.y = at.x-0.5, at.y-0.5
	left, top := math.Floor(at.x), math.Floor(at.y)
	fx, fy := float32(at.x-left), float32(at.y-top)
	var out rgba
	for i, weight := range []float32{(1 - fx) * (1 - fy), fx * (1 - fy), (1 - fx) * fy, fx * fy} {
		px := min(max(int(left)+i%2, 0), p.img.Rect.Dx()-1)
		py := min(max(int(top)+i/2, 0), p.img.Rect.Dy()-1)
		for k, v := range p.img.Pix[p.img.PixOffset(px, py):][:4] {
			out[k] += float32(v) / 255 * weight
		}
	}
	return out
}
