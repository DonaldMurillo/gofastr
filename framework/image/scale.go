package image

import (
	stdimage "image"
	"math"

	"golang.org/x/image/draw"
)

type kernelSource struct {
	i, j               int32
	invTotalWeight     float64
	invTotalWeightFFFF float64
}

type kernelContrib struct {
	coord  int32
	weight float64
}

type kernelDistrib struct {
	sources  []kernelSource
	contribs []kernelContrib
}

func newKernelDistrib(q *draw.Kernel, dw, sw int32) kernelDistrib {
	scale := float64(sw) / float64(dw)
	halfWidth, argScale := q.Support, 1.0
	if scale > 1 {
		halfWidth *= scale
		argScale = 1 / scale
	}
	n := int32(0)
	sources := make([]kernelSource, dw)
	for x := range sources {
		center := (float64(x)+0.5)*scale - 0.5
		lo := max(int32(math.Floor(center-halfWidth)), 0)
		hi := min(int32(math.Ceil(center+halfWidth)), sw)
		if hi < lo {
			hi = lo
		}
		sources[x] = kernelSource{i: lo, j: hi, invTotalWeight: center}
		n += hi - lo
	}
	contribs := make([]kernelContrib, 0, n)
	for k, b := range sources {
		total := 0.0
		start := int32(len(contribs))
		for coord := b.i; coord < b.j; coord++ {
			t := math.Abs((b.invTotalWeight - float64(coord)) * argScale)
			if t >= q.Support {
				continue
			}
			w := q.At(t)
			if w == 0 {
				continue
			}
			total += w
			contribs = append(contribs, kernelContrib{coord: coord, weight: w})
		}
		inv := 0.0
		if total != 0 {
			inv = 1 / total
		}
		sources[k] = kernelSource{
			i:                  start,
			j:                  int32(len(contribs)),
			invTotalWeight:     inv,
			invTotalWeightFFFF: inv / 0xffff,
		}
	}
	return kernelDistrib{sources: sources, contribs: contribs}
}

// scaleKernel performs separable 2D resampling matching golang.org/x/image/draw's
// Kernel.Scale pixel-for-pixel while holding only O(dstWidth) rows in flight
// instead of allocating a dstWidth * srcHeight temporary buffer.
func scaleKernel(dst *stdimage.RGBA, src stdimage.Image, q *draw.Kernel) {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	tw, th := dst.Bounds().Dx(), dst.Bounds().Dy()
	if sw == 0 || sh == 0 || tw == 0 || th == 0 {
		return
	}
	if _, ok := src.(*stdimage.Uniform); ok {
		draw.Draw(dst, dst.Bounds(), src, sb.Min, draw.Src)
		return
	}
	horiz := newKernelDistrib(q, int32(tw), int32(sw))
	vert := newKernelDistrib(q, int32(th), int32(sh))
	if th <= sh {
		scaleKernelDown(dst, src, sb, tw, th, sh, &horiz, &vert)
	} else {
		scaleKernelUp(dst, src, sb, tw, th, &horiz, &vert)
	}
}

func vertBounds(vert *kernelDistrib) (lo, hi []int32) {
	n := len(vert.sources)
	lo = make([]int32, n)
	hi = make([]int32, n)
	for dy, s := range vert.sources {
		if s.i < s.j {
			lo[dy] = vert.contribs[s.i].coord
			hi[dy] = vert.contribs[s.j-1].coord
		} else {
			lo[dy], hi[dy] = -1, -1
		}
	}
	return lo, hi
}

func maxActiveWindow(lo, hi []int32) int {
	win, open := 1, 0
	for dy := range lo {
		if lo[dy] < 0 {
			continue
		}
		for open < dy && (hi[open] < 0 || hi[open] < lo[dy]) {
			open++
		}
		win = max(win, dy-open+1)
	}
	return win
}

func scaleKernelDown(dst *stdimage.RGBA, src stdimage.Image, sb stdimage.Rectangle, tw, th, sh int, horiz, vert *kernelDistrib) {
	lo, hi := vertBounds(vert)
	win := maxActiveWindow(lo, hi)
	acc := make([][4]float64, win*tw)
	cur := make([]int32, win)
	hrow := make([][4]float64, tw)

	nextDY, openDY := 0, 0
	for sy := 0; sy < sh; sy++ {
		for openDY < th && lo[openDY] <= int32(sy) {
			slot := openDY % win
			clear(acc[slot*tw : (slot+1)*tw])
			cur[slot] = vert.sources[openDY].i
			openDY++
		}
		if nextDY < openDY {
			scaleRowX(hrow, src, sb, sy, horiz)
			accumulateDownRow(acc, cur, hrow, vert, nextDY, openDY, win, tw, int32(sy))
		}
		for nextDY < openDY && hi[nextDY] <= int32(sy) {
			slot := nextDY % win
			writeRGBARow(dst, nextDY, acc[slot*tw:(slot+1)*tw], vert.sources[nextDY].invTotalWeight)
			nextDY++
		}
	}
}

func accumulateDownRow(acc [][4]float64, cur []int32, hrow [][4]float64, vert *kernelDistrib, nextDY, openDY, win, tw int, sy int32) {
	for dy := nextDY; dy < openDY; dy++ {
		slot := dy % win
		ci := cur[slot]
		if ci >= vert.sources[dy].j || vert.contribs[ci].coord != sy {
			continue
		}
		addWeightedRow(acc[slot*tw:(slot+1)*tw], hrow, vert.contribs[ci].weight)
		cur[slot] = ci + 1
	}
}

func scaleKernelUp(dst *stdimage.RGBA, src stdimage.Image, sb stdimage.Rectangle, tw, th int, horiz, vert *kernelDistrib) {
	lo, hi := vertBounds(vert)
	win := 1
	for dy := range lo {
		if lo[dy] >= 0 {
			win = max(win, int(hi[dy]-lo[dy]+1))
		}
	}
	cache := make([][4]float64, win*tw)
	cachedSY := make([]int32, win)
	for i := range cachedSY {
		cachedSY[i] = -1
	}
	outRow := make([][4]float64, tw)
	for dy := range th {
		clear(outRow)
		s := vert.sources[dy]
		for _, c := range vert.contribs[s.i:s.j] {
			slot := int(c.coord) % win
			hrow := cache[slot*tw : (slot+1)*tw]
			if cachedSY[slot] != c.coord {
				scaleRowX(hrow, src, sb, int(c.coord), horiz)
				cachedSY[slot] = c.coord
			}
			addWeightedRow(outRow, hrow, c.weight)
		}
		writeRGBARow(dst, dy, outRow, s.invTotalWeight)
	}
}

func addWeightedRow(dst, src [][4]float64, w float64) {
	for x := range dst {
		dst[x][0] += src[x][0] * w
		dst[x][1] += src[x][1] * w
		dst[x][2] += src[x][2] * w
		dst[x][3] += src[x][3] * w
	}
}

func scaleRowX(hrow [][4]float64, src stdimage.Image, sb stdimage.Rectangle, sy int, horiz *kernelDistrib) {
	switch s := src.(type) {
	case *stdimage.RGBA:
		scaleRowXRGBA(hrow, s, sb, sy, horiz)
	case *stdimage.NRGBA:
		scaleRowXNRGBA(hrow, s, sb, sy, horiz)
	default:
		scaleRowXGeneric(hrow, src, sb, sy, horiz)
	}
}

func scaleRowXRGBA(hrow [][4]float64, s *stdimage.RGBA, sb stdimage.Rectangle, sy int, horiz *kernelDistrib) {
	rowOff := (sb.Min.Y + sy - s.Rect.Min.Y) * s.Stride
	baseX := sb.Min.X - s.Rect.Min.X
	for x, sc := range horiz.sources {
		var pr, pg, pb, pa float64
		for _, c := range horiz.contribs[sc.i:sc.j] {
			pi := rowOff + (baseX+int(c.coord))*4
			pr += float64(uint32(s.Pix[pi+0])*0x101) * c.weight
			pg += float64(uint32(s.Pix[pi+1])*0x101) * c.weight
			pb += float64(uint32(s.Pix[pi+2])*0x101) * c.weight
			pa += float64(uint32(s.Pix[pi+3])*0x101) * c.weight
		}
		hrow[x] = [4]float64{
			pr * sc.invTotalWeightFFFF,
			pg * sc.invTotalWeightFFFF,
			pb * sc.invTotalWeightFFFF,
			pa * sc.invTotalWeightFFFF,
		}
	}
}

func scaleRowXNRGBA(hrow [][4]float64, s *stdimage.NRGBA, sb stdimage.Rectangle, sy int, horiz *kernelDistrib) {
	rowOff := (sb.Min.Y + sy - s.Rect.Min.Y) * s.Stride
	baseX := sb.Min.X - s.Rect.Min.X
	for x, sc := range horiz.sources {
		var pr, pg, pb, pa float64
		for _, c := range horiz.contribs[sc.i:sc.j] {
			pi := rowOff + (baseX+int(c.coord))*4
			pau := uint32(s.Pix[pi+3]) * 0x101
			pru := uint32(s.Pix[pi+0]) * pau / 0xff
			pgu := uint32(s.Pix[pi+1]) * pau / 0xff
			pbu := uint32(s.Pix[pi+2]) * pau / 0xff
			pr += float64(pru) * c.weight
			pg += float64(pgu) * c.weight
			pb += float64(pbu) * c.weight
			pa += float64(pau) * c.weight
		}
		hrow[x] = [4]float64{
			pr * sc.invTotalWeightFFFF,
			pg * sc.invTotalWeightFFFF,
			pb * sc.invTotalWeightFFFF,
			pa * sc.invTotalWeightFFFF,
		}
	}
}

func scaleRowXGeneric(hrow [][4]float64, src stdimage.Image, sb stdimage.Rectangle, sy int, horiz *kernelDistrib) {
	y := sb.Min.Y + sy
	for x, sc := range horiz.sources {
		var pr, pg, pb, pa float64
		for _, c := range horiz.contribs[sc.i:sc.j] {
			pru, pgu, pbu, pau := src.At(sb.Min.X+int(c.coord), y).RGBA()
			pr += float64(pru) * c.weight
			pg += float64(pgu) * c.weight
			pb += float64(pbu) * c.weight
			pa += float64(pau) * c.weight
		}
		hrow[x] = [4]float64{
			pr * sc.invTotalWeightFFFF,
			pg * sc.invTotalWeightFFFF,
			pb * sc.invTotalWeightFFFF,
			pa * sc.invTotalWeightFFFF,
		}
	}
}

func writeRGBARow(dst *stdimage.RGBA, dy int, row [][4]float64, invW float64) {
	d := dy * dst.Stride
	for x := range row {
		pr, pg, pb, pa := row[x][0], row[x][1], row[x][2], row[x][3]
		pr = min(pr, pa)
		pg = min(pg, pa)
		pb = min(pb, pa)
		dst.Pix[d+0] = uint8(kernelFtou(pr*invW) >> 8)
		dst.Pix[d+1] = uint8(kernelFtou(pg*invW) >> 8)
		dst.Pix[d+2] = uint8(kernelFtou(pb*invW) >> 8)
		dst.Pix[d+3] = uint8(kernelFtou(pa*invW) >> 8)
		d += 4
	}
}

func kernelFtou(f float64) uint16 {
	i := int32(0xffff*f + 0.5)
	if i > 0xffff {
		return 0xffff
	}
	if i > 0 {
		return uint16(i)
	}
	return 0
}
