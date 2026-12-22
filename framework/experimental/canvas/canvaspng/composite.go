package canvaspng

import (
	"image"
	"math"

	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas"
)

// blend puts a new color over the one that is there.
type blend func(new, old rgba) rgba

// The formulas are from the W3C's Compositing and Blending Level 1.
var blends = map[canvas.Composite]blend{
	canvas.SourceOver:      porterDuff(func(new, _ float32) (float32, float32) { return 1, 1 - new }),
	canvas.SourceIn:        porterDuff(func(_, old float32) (float32, float32) { return old, 0 }),
	canvas.SourceOut:       porterDuff(func(_, old float32) (float32, float32) { return 1 - old, 0 }),
	canvas.SourceAtop:      porterDuff(func(new, old float32) (float32, float32) { return old, 1 - new }),
	canvas.DestinationOver: porterDuff(func(_, old float32) (float32, float32) { return 1 - old, 1 }),
	canvas.DestinationIn:   porterDuff(func(new, _ float32) (float32, float32) { return 0, new }),
	canvas.DestinationOut:  porterDuff(func(new, _ float32) (float32, float32) { return 0, 1 - new }),
	canvas.DestinationAtop: porterDuff(func(new, old float32) (float32, float32) { return 1 - old, new }),
	canvas.Lighter:         porterDuff(func(_, _ float32) (float32, float32) { return 1, 1 }),
	canvas.Copy:            porterDuff(func(_, _ float32) (float32, float32) { return 1, 0 }),
	canvas.Xor:             porterDuff(func(new, old float32) (float32, float32) { return 1 - old, 1 - new }),
	canvas.Multiply:        channels(func(new, old float32) float32 { return new * old }),
	canvas.Screen:          channels(screen),
	canvas.Overlay:         channels(func(new, old float32) float32 { return hardLight(old, new) }),
	canvas.Darken:          channels(func(new, old float32) float32 { return min(new, old) }),
	canvas.Lighten:         channels(func(new, old float32) float32 { return max(new, old) }),
	canvas.ColorDodge:      channels(colorDodge),
	canvas.ColorBurn:       channels(colorBurn),
	canvas.HardLight:       channels(hardLight),
	canvas.SoftLight:       channels(softLight),
	canvas.Difference:      channels(func(new, old float32) float32 { return max(new-old, old-new) }),
	canvas.Exclusion:       channels(func(new, old float32) float32 { return new + old - 2*new*old }),
	canvas.Hue: colors(func(new, old [3]float32) [3]float32 {
		return withLuminosity(withSaturation(new, saturation(old)), luminosity(old))
	}),
	canvas.Saturation: colors(func(new, old [3]float32) [3]float32 {
		return withLuminosity(withSaturation(old, saturation(new)), luminosity(old))
	}),
	canvas.ColorBlend: colors(func(new, old [3]float32) [3]float32 { return withLuminosity(new, luminosity(old)) }),
	canvas.Luminosity: colors(func(new, old [3]float32) [3]float32 { return withLuminosity(old, luminosity(new)) }),
}

// clears are the composites that change the picture outside the new shape too.
var clears = map[canvas.Composite]bool{
	canvas.SourceIn: true, canvas.SourceOut: true, canvas.DestinationIn: true, canvas.DestinationAtop: true, canvas.Copy: true,
}

// porterDuff keeps a share of each color, chosen from their alphas.
func porterDuff(shares func(new, old float32) (float32, float32)) blend {
	return func(new, old rgba) rgba {
		f, g := shares(new[3], old[3])
		var out rgba
		for i := range out {
			out[i] = min(new[i]*f+old[i]*g, 1)
		}
		return out
	}
}

func colors(mix func(new, old [3]float32) [3]float32) blend {
	return func(new, old rgba) rgba {
		if new[3] == 0 {
			return old
		}
		plain := func(c rgba) (out [3]float32) {
			if c[3] > 0 {
				out = [3]float32{c[0] / c[3], c[1] / c[3], c[2] / c[3]}
			}
			return out
		}
		mixed := mix(plain(new), plain(old))
		both := new[3] * old[3]
		out := rgba{3: new[3] + old[3] - both}
		for i, v := range mixed {
			out[i] = new[i]*(1-old[3]) + old[i]*(1-new[3]) + both*v
		}
		return out
	}
}

func channels(mix func(new, old float32) float32) blend {
	return colors(func(new, old [3]float32) [3]float32 {
		return [3]float32{mix(new[0], old[0]), mix(new[1], old[1]), mix(new[2], old[2])}
	})
}

func screen(new, old float32) float32 { return new + old - new*old }

func hardLight(new, old float32) float32 {
	if new <= 0.5 {
		return 2 * new * old
	}
	return screen(2*new-1, old)
}

func colorDodge(new, old float32) float32 {
	switch {
	case old == 0:
		return 0
	case new >= 1:
		return 1
	}
	return min(1, old/(1-new))
}

func colorBurn(new, old float32) float32 {
	switch {
	case old >= 1:
		return 1
	case new <= 0:
		return 0
	}
	return 1 - min(1, (1-old)/new)
}

func softLight(new, old float32) float32 {
	if new <= 0.5 {
		return old - (1-2*new)*old*(1-old)
	}
	d := float32(math.Sqrt(float64(old)))
	if old <= 0.25 {
		d = ((16*old-12)*old + 4) * old
	}
	return old + (2*new-1)*(d-old)
}

func luminosity(c [3]float32) float32 { return 0.3*c[0] + 0.59*c[1] + 0.11*c[2] }

func saturation(c [3]float32) float32 { return max(c[0], c[1], c[2]) - min(c[0], c[1], c[2]) }

func withLuminosity(c [3]float32, l float32) [3]float32 {
	d := l - luminosity(c)
	for i := range c {
		c[i] += d
	}
	lo, hi := min(c[0], c[1], c[2]), max(c[0], c[1], c[2])
	for i := range c {
		if lo < 0 {
			c[i] = l + (c[i]-l)*l/(l-lo)
		}
		if hi > 1 {
			c[i] = l + (c[i]-l)*(1-l)/(hi-l)
		}
	}
	return c
}

func withSaturation(c [3]float32, s float32) [3]float32 {
	lo, wide := min(c[0], c[1], c[2]), saturation(c)
	for i := range c {
		if wide > 0 {
			c[i] = (c[i] - lo) * s / wide
		} else {
			c[i] = 0
		}
	}
	return c
}

// put composites what src paints inside the shape onto the picture.
func (p *painter) put(shape mask, src source, alpha float32) {
	op, area := blends[p.composite], shape.rect
	if clears[p.composite] {
		area = p.out.Rect
	}
	if p.clip != nil {
		area = area.Intersect(p.clip.rect)
	}
	area = area.Intersect(p.out.Rect)
	for y := area.Min.Y; y < area.Max.Y; y++ {
		for x := area.Min.X; x < area.Max.X; x++ {
			cov := shape.at(x, y)
			if cov == 0 && !clears[p.composite] {
				continue
			}
			var new rgba
			if cov > 0 {
				new = src.at(x, y).times(min(cov, 1) * alpha)
			}
			keep := float32(0)
			if p.clip != nil {
				keep = 1 - min(p.clip.at(x, y), 1)
			}
			pixel := p.out.Pix[p.out.PixOffset(x, y):][:4]
			setPixel(pixel, op, new, keep)
		}
	}
}

// setPixel blends new into a pixel and keeps a share of what was there.
func setPixel(pixel []uint8, op blend, new rgba, keep float32) {
	var old rgba
	for i, v := range pixel {
		old[i] = float32(v) / 255
	}
	for i, v := range op(new, old) {
		pixel[i] = uint8(min(max(v+(old[i]-v)*keep, 0), 1)*255 + 0.5)
	}
}

// under paints c behind the whole picture.
func under(out *image.RGBA, c rgba) {
	for i := 0; i < len(out.Pix); i += 4 {
		setPixel(out.Pix[i:i+4], blends[canvas.DestinationOver], c, 0)
	}
}
