package image

import (
	stdimage "image"
	"image/draw"
	"math"
)

type scaleKernel struct {
	support float64
	at      func(float64) float64
	widen   bool
}

func linearAt(t float64) float64 {
	if t < 0 {
		t = -t
	}
	if t >= 1 {
		return 0
	}
	return 1 - t
}

func catmullRomAt(t float64) float64 {
	if t < 0 {
		t = -t
	}
	if t < 1 {
		return (1.5*t-2.5)*t*t + 1
	}
	if t < 2 {
		return ((-0.5*t+2.5)*t-4)*t + 2
	}
	return 0
}

func (k filterKind) scaleRGBA(dst *stdimage.RGBA, src stdimage.Image) {
	dr, sr := dst.Bounds(), src.Bounds()
	if dr.Empty() || sr.Empty() {
		return
	}
	rgba := asRGBA(src, sr)
	if k == filterNearest {
		scaleNearestRGBA(dst, rgba)
		return
	}
	kern := kernelForFilter(k)
	scaleSeparableRGBA(dst, rgba, kern)
}

func kernelForFilter(k filterKind) scaleKernel {
	switch k {
	case filterBiLinear:
		return scaleKernel{support: 1, at: linearAt, widen: true}
	case filterApproxBiLinear:
		return scaleKernel{support: 1, at: linearAt, widen: false}
	default:
		return scaleKernel{support: 2, at: catmullRomAt, widen: true}
	}
}

func asRGBA(src stdimage.Image, sr stdimage.Rectangle) *stdimage.RGBA {
	if r, ok := src.(*stdimage.RGBA); ok && r.Bounds() == sr {
		return r
	}
	out := stdimage.NewRGBA(stdimage.Rect(0, 0, sr.Dx(), sr.Dy()))
	draw.Draw(out, out.Bounds(), src, sr.Min, draw.Src)
	return out
}

func scaleNearestRGBA(dst, src *stdimage.RGBA) {
	dr, sr := dst.Bounds(), src.Bounds()
	dw, dh := dr.Dx(), dr.Dy()
	sw, sh := sr.Dx(), sr.Dy()
	for y := range dh {
		sy := (2*y + 1) * sh / (2 * dh)
		srcRow := src.Pix[sy*src.Stride:]
		dstRow := dst.Pix[y*dst.Stride:]
		for x := range dw {
			sx := (2*x + 1) * sw / (2 * dw)
			si, di := sx*4, x*4
			copy(dstRow[di:di+4], srcRow[si:si+4])
		}
	}
}

type tapSpan struct {
	start   int
	weights []float32
}

func buildTaps(srcLen, dstLen int, kern scaleKernel) []tapSpan {
	scale := 1.0
	if kern.widen && srcLen > dstLen {
		scale = float64(srcLen) / float64(dstLen)
	}
	radius := kern.support * scale
	invScale := 1.0 / scale
	maxTaps := int(math.Ceil(radius*2)) + 2
	pool := make([]float32, 0, dstLen*maxTaps)
	spans := make([]tapSpan, dstLen)
	ratio := float64(srcLen) / float64(dstLen)
	for i := range dstLen {
		center := (float64(i)+0.5)*ratio - 0.5
		lo := max(int(math.Floor(center-radius)), 0)
		hi := min(int(math.Ceil(center+radius)), srcLen-1)
		base := len(pool)
		var sum float64
		for j := lo; j <= hi; j++ {
			w := kern.at((float64(j) - center) * invScale)
			pool = append(pool, float32(w))
			sum += w
		}
		ws := pool[base:]
		if sum != 0 {
			inv := float32(1.0 / sum)
			for idx := range ws {
				ws[idx] *= inv
			}
		}
		spans[i] = tapSpan{start: lo, weights: ws}
	}
	return spans
}

func scaleSeparableRGBA(dst, src *stdimage.RGBA, kern scaleKernel) {
	dw, dh := dst.Bounds().Dx(), dst.Bounds().Dy()
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	xTaps := buildTaps(sw, dw, kern)
	yTaps := buildTaps(sh, dh, kern)
	tmp := make([]float32, sh*dw*4)
	horizPass(tmp, src, xTaps, dw, sh)
	vertPass(dst, tmp, yTaps, dw, dh)
}

func horizPass(tmp []float32, src *stdimage.RGBA, xTaps []tapSpan, dw, sh int) {
	for y := range sh {
		sRow := src.Pix[y*src.Stride:]
		tRow := tmp[y*dw*4:]
		for x, sp := range xTaps {
			var r, g, b, a float32
			off := sp.start * 4
			for _, w := range sp.weights {
				r += float32(sRow[off]) * w
				g += float32(sRow[off+1]) * w
				b += float32(sRow[off+2]) * w
				a += float32(sRow[off+3]) * w
				off += 4
			}
			di := x * 4
			tRow[di], tRow[di+1], tRow[di+2], tRow[di+3] = r, g, b, a
		}
	}
}

func vertPass(dst *stdimage.RGBA, tmp []float32, yTaps []tapSpan, dw, dh int) {
	rowFloats := dw * 4
	for y, sp := range yTaps {
		dRow := dst.Pix[y*dst.Stride:]
		for x := range dw {
			var r, g, b, a float32
			xOff := x * 4
			for k, w := range sp.weights {
				ti := (sp.start+k)*rowFloats + xOff
				r += tmp[ti] * w
				g += tmp[ti+1] * w
				b += tmp[ti+2] * w
				a += tmp[ti+3] * w
			}
			di := x * 4
			dRow[di] = clampByte(min(r, a))
			dRow[di+1] = clampByte(min(g, a))
			dRow[di+2] = clampByte(min(b, a))
			dRow[di+3] = clampByte(a)
		}
	}
}

func clampByte(v float32) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(v + 0.5)
}
