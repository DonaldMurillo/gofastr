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

// rgba is a color with its alpha multiplied in, each from 0 to 1.
type rgba [4]float32

func (c rgba) times(f float32) rgba { return rgba{c[0] * f, c[1] * f, c[2] * f, c[3] * f} }

// source is the color of the center of a pixel.
type source interface{ at(x, y int) rgba }

// paint is a fill or stroke style. It becomes a source at the transform that
// is current when it paints.
type paint interface{ under(m matrix) source }

type solid rgba

func (s solid) at(int, int) rgba      { return rgba(s) }
func (s solid) under(m matrix) source { return s }

type stop struct {
	at    float64
	color [4]float64
}

// gradient blends stops along the position its shape gives a point.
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

// positionOf is nil for a gradient that paints nothing.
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

// picture samples part of an image stretched over a rectangle.
type picture struct {
	back matrix
	img  *image.RGBA
}

// newPicture draws the part of an image inside from into to.
func (p *painter) newPicture(url canvas.ImageURL, from, to canvas.Rect) source {
	b := p.images[url].Bounds()
	part := image.Rect(int(math.Floor(from.X)), int(math.Floor(from.Y)), int(math.Ceil(from.X+from.W)), int(math.Ceil(from.Y+from.H))).Add(b.Min).Intersect(b)
	back, ok := p.m.mul(matrix{to.W / from.W, 0, 0, to.H / from.H, to.X, to.Y}).inverse()
	if part.Empty() || !ok {
		return solid{}
	}
	// A picture shrunk to less than half is averaged down first, so no pixel
	// of it is skipped.
	w, h := part.Dx(), part.Dy()
	shrink := func(size int, a, b float64) int {
		if by := math.Hypot(a, b); by > 2 {
			return max(1, int(math.Round(float64(size)/by)))
		}
		return size
	}
	small := p.resized.get(p.images[url], imageSize{url, part, shrink(w, back.a, back.c), shrink(h, back.b, back.d)})
	sx, sy := float64(small.Rect.Dx())/float64(w), float64(small.Rect.Dy())/float64(h)
	local := matrix{sx, 0, 0, sy, (from.X - float64(part.Min.X-b.Min.X)) * sx, (from.Y - float64(part.Min.Y-b.Min.Y)) * sy}
	return picture{back: local.mul(back), img: small}
}

// imageSize is a part of an image at a width and height in pixels.
type imageSize struct {
	url  canvas.ImageURL
	part image.Rectangle
	w, h int
}

// resized keeps what it made for an image that is drawn again, up to
// maxPixels.
type resized struct {
	kept   map[imageSize]*image.RGBA
	pixels int
}

func (r *resized) get(img image.Image, size imageSize) *image.RGBA {
	if small := r.kept[size]; small != nil {
		return small
	}
	small := image.NewRGBA(image.Rect(0, 0, size.w, size.h))
	draw.BiLinear.Scale(small, small.Rect, img, size.part, draw.Src, nil)
	if r.pixels += size.w * size.h; r.kept == nil || r.pixels > maxPixels {
		r.kept, r.pixels = map[imageSize]*image.RGBA{}, size.w*size.h
	}
	r.kept[size] = small
	return small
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
