package uiaudit

import (
	"bytes"
	"fmt"
	"image"
	_ "image/png"
	"math"
	"os"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/csscolor"
)

const (
	pixelBGDeltaThreshold = 0.025
	pixelChromaThreshold  = 0.06
	pixelOverSatThreshold = 0.16
	pixelPrimaryHueTolRad = 25.0 * math.Pi / 180.0
)

type pixelGrid struct {
	w, h          int
	foldY         int
	l, a, b       []float64
	c, hue        []float64
	masked        []bool
	bgL, bgA, bgB float64
}

type pixelColorAccum struct {
	wsFull, wsFold, foldTotal int
	unmaskedTotal             int
	darkBrightCount           int
	chromeChromaCount         int
	primaryAlignedCount       int
	overSatCount              int
	hueBins                   [12]int
}

// AnalyzeScreenshotPixels decodes a viewport PNG and computes media-masked OKLab pixel taste metrics.
func AnalyzeScreenshotPixels(pngBytes []byte, vw, vh int, scheme, primaryCSS string, masks []TasteMediaMask) (PixelTasteMetrics, error) {
	img, _, err := image.Decode(bytes.NewReader(pngBytes))
	if err != nil {
		return PixelTasteMetrics{}, fmt.Errorf("decode screenshot png: %w", err)
	}
	return analyzeDecodedImage(img, vw, vh, scheme, primaryCSS, masks), nil
}

// AnalyzePNGFilePixels loads a PNG from disk and computes pixel taste metrics directly.
func AnalyzePNGFilePixels(path, scheme string) (PixelTasteMetrics, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return PixelTasteMetrics{}, err
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return PixelTasteMetrics{}, err
	}
	b := img.Bounds()
	return analyzeDecodedImage(img, b.Dx(), b.Dy(), scheme, "", nil), nil
}

func analyzeDecodedImage(img image.Image, vw, vh int, scheme, primaryCSS string, masks []TasteMediaMask) PixelTasteMetrics {
	bounds := img.Bounds()
	srcW, srcH := bounds.Dx(), bounds.Dy()
	if srcW <= 0 || srcH <= 0 {
		return PixelTasteMetrics{}
	}
	if vw <= 0 {
		vw = srcW
	}
	if vh <= 0 {
		vh = srcH
	}
	dstW, dstH := downsampleDims(srcW, srcH, 160)
	masked := buildPixelMasks(masks, vw, vh, dstW, dstH)
	grid := downsampleToOKLab(img, dstW, dstH, masked)
	grid.foldY = computeFoldY(srcH, vh, dstH)

	primaryHueRad, hasPrimaryHue := parsePrimaryHue(primaryCSS)
	isDark := strings.EqualFold(scheme, "dark")
	acc := grid.accumulateColorMetrics(isDark, hasPrimaryHue, primaryHueRad)
	meanEdge, edgeGini := grid.computeSobelEdgeStats()

	out := PixelTasteMetrics{
		SobelMeanEdgeDensity: meanEdge,
		SobelEdgeGini:        edgeGini,
		RightEmptyRailRatio:  grid.computeRightEmptyRail(vw),
		ChromeHueClusters:    countCircularHueClusters(acc.hueBins, acc.chromeChromaCount, acc.unmaskedTotal),
	}
	if acc.foldTotal > 0 {
		out.HasFoldPixels = true
		out.WhitespaceRatioAboveFold = float64(acc.wsFold) / float64(acc.foldTotal)
	}
	if acc.unmaskedTotal > 0 {
		out.WhitespaceRatioFull = float64(acc.wsFull) / float64(acc.unmaskedTotal)
		out.DarkBrightIslandRatio = float64(acc.darkBrightCount) / float64(acc.unmaskedTotal)
		out.ChromeChromaShare = float64(acc.chromeChromaCount) / float64(acc.unmaskedTotal)
		out.OverSaturatedFillRatio = float64(acc.overSatCount) / float64(acc.unmaskedTotal)
	}
	if acc.chromeChromaCount > 0 && hasPrimaryHue {
		out.PrimaryHueAlignmentShare = float64(acc.primaryAlignedCount) / float64(acc.chromeChromaCount)
	}
	return out
}

func downsampleDims(srcW, srcH, maxW int) (int, int) {
	dstW := min(srcW, maxW)
	dstH := max(1, int(math.Round(float64(srcH)*float64(dstW)/float64(srcW))))
	return dstW, dstH
}

func buildPixelMasks(masks []TasteMediaMask, vw, vh, dstW, dstH int) []bool {
	masked := make([]bool, dstW*dstH)
	for _, m := range masks {
		if m.Width <= 0 || m.Height <= 0 {
			continue
		}
		markMaskRect(masked, dstW, dstH, m, vw, vh)
	}
	return masked
}

func markMaskRect(masked []bool, dstW, dstH int, m TasteMediaMask, vw, vh int) {
	x0 := clampInt(int(math.Floor(m.X/float64(vw)*float64(dstW))), 0, dstW)
	x1 := clampInt(int(math.Ceil((m.X+m.Width)/float64(vw)*float64(dstW))), 0, dstW)
	y0 := clampInt(int(math.Floor(m.Y/float64(vh)*float64(dstH))), 0, dstH)
	y1 := clampInt(int(math.Ceil((m.Y+m.Height)/float64(vh)*float64(dstH))), 0, dstH)
	for y := y0; y < y1; y++ {
		row := y * dstW
		for x := x0; x < x1; x++ {
			masked[row+x] = true
		}
	}
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func downsampleToOKLab(img image.Image, dstW, dstH int, masked []bool) pixelGrid {
	bounds := img.Bounds()
	nPix := dstW * dstH
	grid := pixelGrid{
		w:      dstW,
		h:      dstH,
		l:      make([]float64, nPix),
		a:      make([]float64, nPix),
		b:      make([]float64, nPix),
		c:      make([]float64, nPix),
		hue:    make([]float64, nPix),
		masked: masked,
	}
	bgHist := make(map[uint16]int, 256)
	bgSumR := make(map[uint16]float64, 256)
	bgSumG := make(map[uint16]float64, 256)
	bgSumB := make(map[uint16]float64, 256)
	scaleX := float64(bounds.Dx()) / float64(dstW)
	scaleY := float64(bounds.Dy()) / float64(dstH)

	for dy := 0; dy < dstH; dy++ {
		sy0, sy1 := sampleAxisBounds(bounds.Min.Y, bounds.Max.Y, dy, scaleY)
		for dx := 0; dx < dstW; dx++ {
			sx0, sx1 := sampleAxisBounds(bounds.Min.X, bounds.Max.X, dx, scaleX)
			r, g, b, ok := sampleBlockRGB(img, sx0, sy0, sx1, sy1)
			if !ok {
				continue
			}
			l, a, bb := csscolor.OKLab(r, g, b)
			idx := dy*dstW + dx
			grid.l[idx] = l
			grid.a[idx] = a
			grid.b[idx] = bb
			grid.c[idx] = math.Hypot(a, bb)
			grid.hue[idx] = math.Atan2(bb, a)
			if !masked[idx] {
				key := (uint16(r*31) << 10) | (uint16(g*31) << 5) | uint16(b*31)
				bgHist[key]++
				bgSumR[key] += r
				bgSumG[key] += g
				bgSumB[key] += b
			}
		}
	}
	grid.bgL, grid.bgA, grid.bgB = modalOKLabBG(bgHist, bgSumR, bgSumG, bgSumB)
	return grid
}

func sampleAxisBounds(minVal, maxVal, idx int, scale float64) (int, int) {
	lo := minVal + int(float64(idx)*scale)
	hi := minVal + int(float64(idx+1)*scale)
	if hi <= lo {
		hi = lo + 1
	}
	if hi > maxVal {
		hi = maxVal
	}
	return lo, hi
}

func sampleBlockRGB(img image.Image, sx0, sy0, sx1, sy1 int) (float64, float64, float64, bool) {
	stepY := max(1, (sy1-sy0)/2)
	stepX := max(1, (sx1-sx0)/2)
	var rSum, gSum, bSum float64
	cnt := 0
	for sy := sy0; sy < sy1; sy += stepY {
		for sx := sx0; sx < sx1; sx += stepX {
			r16, g16, b16, _ := img.At(sx, sy).RGBA()
			rSum += float64(r16) / 65535.0
			gSum += float64(g16) / 65535.0
			bSum += float64(b16) / 65535.0
			cnt++
		}
	}
	if cnt == 0 {
		return 0, 0, 0, false
	}
	f := float64(cnt)
	return rSum / f, gSum / f, bSum / f, true
}

func modalOKLabBG(hist map[uint16]int, sumR, sumG, sumB map[uint16]float64) (float64, float64, float64) {
	var modalKey uint16
	maxCount := -1
	for k, c := range hist {
		if c > maxCount || (c == maxCount && k < modalKey) {
			maxCount = c
			modalKey = k
		}
	}
	if maxCount <= 0 {
		return 0, 0, 0
	}
	cnt := float64(maxCount)
	return csscolor.OKLab(sumR[modalKey]/cnt, sumG[modalKey]/cnt, sumB[modalKey]/cnt)
}

func parsePrimaryHue(primaryCSS string) (float64, bool) {
	if primaryCSS == "" {
		return 0, false
	}
	pr, pg, pb, _, ok := csscolor.Parse(primaryCSS)
	if !ok {
		return 0, false
	}
	_, pa, pbb := csscolor.OKLab(pr, pg, pb)
	if math.Hypot(pa, pbb) <= 0.03 {
		return 0, false
	}
	return math.Atan2(pbb, pa), true
}

func computeFoldY(srcH, vh, dstH int) int {
	if srcH <= vh || vh <= 0 {
		return dstH
	}
	foldY := int(math.Round(float64(vh) / float64(srcH) * float64(dstH)))
	return clampInt(foldY, 1, dstH)
}

func (g *pixelGrid) isNearBG(idx int) bool {
	dl := g.l[idx] - g.bgL
	da := g.a[idx] - g.bgA
	db := g.b[idx] - g.bgB
	return math.Sqrt(dl*dl+da*da+db*db) < pixelBGDeltaThreshold
}

func (g *pixelGrid) accumulateColorMetrics(isDark, hasPrimaryHue bool, primaryHueRad float64) pixelColorAccum {
	var acc pixelColorAccum
	for y := 0; y < g.h; y++ {
		row := y * g.w
		inFold := y < g.foldY
		for x := 0; x < g.w; x++ {
			g.accumulatePixel(&acc, row+x, inFold, isDark, hasPrimaryHue, primaryHueRad)
		}
	}
	return acc
}

func (g *pixelGrid) accumulatePixel(acc *pixelColorAccum, idx int, inFold, isDark, hasPrimaryHue bool, primaryHueRad float64) {
	if g.masked[idx] {
		return
	}
	acc.unmaskedTotal++
	if inFold {
		acc.foldTotal++
	}
	if g.isNearBG(idx) {
		acc.wsFull++
		if inFold {
			acc.wsFold++
		}
	}
	if isDark && g.l[idx] > 0.85 {
		acc.darkBrightCount++
	}
	if g.c[idx] > pixelChromaThreshold {
		acc.chromeChromaCount++
		if hasPrimaryHue && circularAngleDiff(g.hue[idx], primaryHueRad) <= pixelPrimaryHueTolRad {
			acc.primaryAlignedCount++
		}
		acc.hueBins[hueBinIndex(g.hue[idx])]++
	}
	if g.c[idx] > pixelOverSatThreshold {
		acc.overSatCount++
	}
}

func hueBinIndex(hueRad float64) int {
	deg := hueRad * 180.0 / math.Pi
	if deg < 0 {
		deg += 360.0
	}
	return int(deg/30.0) % 12
}

func (g *pixelGrid) computeSobelEdgeStats() (float64, float64) {
	var cellEnergy [16]float64
	var cellCounts [16]int
	totalEdge := 0.0
	edgePixels := 0
	for y := 1; y < g.foldY-1; y++ {
		cy := min(3, y*4/max(1, g.foldY))
		for x := 1; x < g.w-1; x++ {
			cx := min(3, x*4/g.w)
			mag := g.sobelMagnitude(x, y)
			cellIdx := cy*4 + cx
			cellEnergy[cellIdx] += mag
			cellCounts[cellIdx]++
			totalEdge += mag
			edgePixels++
		}
	}
	cellMeans := make([]float64, 16)
	for i := 0; i < 16; i++ {
		if cellCounts[i] > 0 {
			cellMeans[i] = cellEnergy[i] / float64(cellCounts[i])
		}
	}
	meanEdge := 0.0
	if edgePixels > 0 {
		meanEdge = totalEdge / float64(edgePixels)
	}
	return meanEdge, ComputeGini(cellMeans)
}

func (g *pixelGrid) sobelMagnitude(x, y int) float64 {
	row := y * g.w
	prev := row - g.w
	next := row + g.w
	tl := g.l[prev+x-1]
	tc := g.l[prev+x]
	tr := g.l[prev+x+1]
	ml := g.l[row+x-1]
	mr := g.l[row+x+1]
	bl := g.l[next+x-1]
	bc := g.l[next+x]
	br := g.l[next+x+1]
	gx := -tl + tr - 2*ml + 2*mr - bl + br
	gy := -tl - 2*tc - tr + bl + 2*bc + br
	return math.Hypot(gx, gy)
}

func (g *pixelGrid) computeRightEmptyRail(vw int) float64 {
	if vw < 1024 || g.w < 40 || g.foldY < 20 {
		return 0
	}
	yStart := g.foldY * 12 / 100
	xSplit := g.w * 65 / 100
	rightBg, rightTotal, leftContent, leftTotal := g.leftRightBGStats(yStart, xSplit)
	if rightTotal == 0 || leftTotal == 0 || float64(leftContent)/float64(leftTotal) < 0.12 {
		return 0
	}
	leftMarginEmpty := g.bgRatioInRect(0, g.w*15/100, yStart, g.foldY)
	rightEmpty := float64(rightBg) / float64(rightTotal)
	if leftMarginEmpty >= 0.85 || rightEmpty <= 0.90 {
		return 0
	}
	return float64(g.countRightEmptyCols(yStart)) / float64(g.w)
}

func (g *pixelGrid) leftRightBGStats(yStart, xSplit int) (rightBg, rightTotal, leftContent, leftTotal int) {
	halfW := g.w / 2
	for y := yStart; y < g.foldY; y++ {
		row := y * g.w
		for x := 0; x < g.w; x++ {
			isBG := g.isNearBG(row + x)
			if x >= xSplit {
				rightTotal++
				if isBG {
					rightBg++
				}
			} else if x < halfW {
				leftTotal++
				if !isBG {
					leftContent++
				}
			}
		}
	}
	return rightBg, rightTotal, leftContent, leftTotal
}

func (g *pixelGrid) bgRatioInRect(x0, x1, y0, y1 int) float64 {
	bg, total := 0, 0
	for y := y0; y < y1; y++ {
		row := y * g.w
		for x := x0; x < x1; x++ {
			total++
			if g.isNearBG(row + x) {
				bg++
			}
		}
	}
	if total == 0 {
		return 0
	}
	return float64(bg) / float64(total)
}

func (g *pixelGrid) countRightEmptyCols(yStart int) int {
	emptyCols := 0
	spanH := float64(max(1, g.foldY-yStart))
	for x := g.w - 1; x >= g.w/4; x-- {
		colBG := 0
		for y := yStart; y < g.foldY; y++ {
			if g.isNearBG(y*g.w + x) {
				colBG++
			}
		}
		if float64(colBG)/spanH < 0.94 {
			break
		}
		emptyCols++
	}
	return emptyCols
}

func circularAngleDiff(a, b float64) float64 {
	d := math.Abs(a - b)
	for d > math.Pi {
		d = math.Abs(d - 2*math.Pi)
	}
	return d
}

func countCircularHueClusters(bins [12]int, totalChromatic, totalUnmasked int) int {
	if totalChromatic == 0 || totalUnmasked == 0 {
		return 0
	}
	minChromatic := max(2, int(math.Ceil(float64(totalChromatic)*0.05)))
	minAbsolute := max(2, int(math.Ceil(float64(totalUnmasked)*0.004)))
	thresh := max(minChromatic, minAbsolute)
	var active [12]bool
	activeCount := 0
	for i := 0; i < 12; i++ {
		if bins[i] >= thresh {
			active[i] = true
			activeCount++
		}
	}
	if activeCount == 0 {
		return 0
	}
	if activeCount == 12 {
		return 6
	}
	clusters := 0
	for i := 0; i < 12; i++ {
		prev := (i + 11) % 12
		if active[i] && !active[prev] {
			clusters++
		}
	}
	return clusters
}
