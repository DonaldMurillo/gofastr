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

// AnalyzeScreenshotPixels decodes a settled viewport PNG in pure Go, downsamples it to 160px
// width using area averaging, masks out media/code/chart/opposite-scheme regions, and computes
// perceptual OKLab figure-ground whitespace, 4x4 Sobel focal-asymmetry Gini, right-rail empty
// void ratio, dark-mode bright-island ratio, and chrome chroma/hue-cluster metrics.
func AnalyzeScreenshotPixels(pngBytes []byte, vw, vh int, scheme, primaryCSS string, masks []TasteMediaMask) (PixelTasteMetrics, error) {
	img, _, err := image.Decode(bytes.NewReader(pngBytes))
	if err != nil {
		return PixelTasteMetrics{}, fmt.Errorf("decode screenshot png: %w", err)
	}
	return analyzeDecodedImage(img, vw, vh, scheme, primaryCSS, masks), nil
}

// AnalyzePNGFilePixels loads a PNG from disk and computes pixel taste metrics directly.
// Useful for offline pairwise labeling (`gofastr audit taste label`).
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

	// Downsample to <= 160px wide while keeping aspect ratio for fast (~5-12ms) analysis.
	dstW := 160
	if srcW < dstW {
		dstW = srcW
	}
	dstH := int(math.Round(float64(srcH) * float64(dstW) / float64(srcW)))
	if dstH < 1 {
		dstH = 1
	}

	nPix := dstW * dstH
	pixL := make([]float64, nPix)
	pixA := make([]float64, nPix)
	pixB := make([]float64, nPix)
	pixC := make([]float64, nPix)
	pixHue := make([]float64, nPix) // radians in [-pi, pi]
	masked := make([]bool, nPix)

	// Project viewport-space masks into downsampled grid coordinates.
	for _, m := range masks {
		if m.Width <= 0 || m.Height <= 0 {
			continue
		}
		x0 := int(math.Floor(m.X / float64(vw) * float64(dstW)))
		x1 := int(math.Ceil((m.X + m.Width) / float64(vw) * float64(dstW)))
		y0 := int(math.Floor(m.Y / float64(vh) * float64(dstH)))
		y1 := int(math.Ceil((m.Y + m.Height) / float64(vh) * float64(dstH)))
		if x0 < 0 {
			x0 = 0
		}
		if y0 < 0 {
			y0 = 0
		}
		if x1 > dstW {
			x1 = dstW
		}
		if y1 > dstH {
			y1 = dstH
		}
		for y := y0; y < y1; y++ {
			row := y * dstW
			for x := x0; x < x1; x++ {
				masked[row+x] = true
			}
		}
	}

	// Area-averaged downsample & convert to OKLab.
	// Also build 5-bit quantized RGB histogram of unmasked pixels to find modal canvas background.
	bgHist := make(map[uint16]int, 256)
	bgSumR := make(map[uint16]float64, 256)
	bgSumG := make(map[uint16]float64, 256)
	bgSumB := make(map[uint16]float64, 256)

	scaleX := float64(srcW) / float64(dstW)
	scaleY := float64(srcH) / float64(dstH)

	for dy := 0; dy < dstH; dy++ {
		sy0 := bounds.Min.Y + int(float64(dy)*scaleY)
		sy1 := bounds.Min.Y + int(float64(dy+1)*scaleY)
		if sy1 <= sy0 {
			sy1 = sy0 + 1
		}
		if sy1 > bounds.Max.Y {
			sy1 = bounds.Max.Y
		}
		// Stride inside large blocks to keep runtime flat even on 2x/3x Retina captures.
		stepY := max(1, (sy1-sy0)/2)
		for dx := 0; dx < dstW; dx++ {
			sx0 := bounds.Min.X + int(float64(dx)*scaleX)
			sx1 := bounds.Min.X + int(float64(dx+1)*scaleX)
			if sx1 <= sx0 {
				sx1 = sx0 + 1
			}
			if sx1 > bounds.Max.X {
				sx1 = bounds.Max.X
			}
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
				continue
			}
			r, g, b := rSum/float64(cnt), gSum/float64(cnt), bSum/float64(cnt)
			l, a, bb := csscolor.OKLab(r, g, b)
			idx := dy*dstW + dx
			pixL[idx] = l
			pixA[idx] = a
			pixB[idx] = bb
			pixC[idx] = math.Hypot(a, bb)
			pixHue[idx] = math.Atan2(bb, a)

			if !masked[idx] {
				key := (uint16(r*31) << 10) | (uint16(g*31) << 5) | uint16(b*31)
				bgHist[key]++
				bgSumR[key] += r
				bgSumG[key] += g
				bgSumB[key] += b
			}
		}
	}

	// Modal canvas background in OKLab.
	var modalKey uint16
	maxCount := -1
	for k, c := range bgHist {
		if c > maxCount {
			maxCount = c
			modalKey = k
		}
	}
	var bgL, bgA, bgB float64
	if maxCount > 0 {
		cnt := float64(maxCount)
		bgL, bgA, bgB = csscolor.OKLab(bgSumR[modalKey]/cnt, bgSumG[modalKey]/cnt, bgSumB[modalKey]/cnt)
	}

	// Optional primary token hue for accent alignment.
	hasPrimaryHue := false
	primaryHueRad := 0.0
	if primaryCSS != "" {
		if pr, pg, pb, _, ok := csscolor.Parse(primaryCSS); ok {
			_, pa, pbb := csscolor.OKLab(pr, pg, pb)
			if math.Hypot(pa, pbb) > 0.03 {
				hasPrimaryHue = true
				primaryHueRad = math.Atan2(pbb, pa)
			}
		}
	}

	// Fold line in downsampled coordinates.
	foldY := dstH
	if srcH > vh && vh > 0 {
		foldY = int(math.Round(float64(vh) / float64(srcH) * float64(dstH)))
		if foldY > dstH {
			foldY = dstH
		}
		if foldY < 1 {
			foldY = 1
		}
	}

	isDark := strings.EqualFold(scheme, "dark")
	const bgDeltaThreshold = 0.025
	const chromaThreshold = 0.06
	const overSatThreshold = 0.16
	const primaryHueTolRad = 25.0 * math.Pi / 180.0

	var wsFull, wsFold, foldTotal int
	var unmaskedTotal, darkBrightCount, chromeChromaCount, primaryAlignedCount, overSatCount int
	var hueBins [12]int

	for y := 0; y < dstH; y++ {
		row := y * dstW
		inFold := y < foldY
		for x := 0; x < dstW; x++ {
			idx := row + x
			dl := pixL[idx] - bgL
			da := pixA[idx] - bgA
			db := pixB[idx] - bgB
			dE := math.Sqrt(dl*dl + da*da + db*db)
			if dE < bgDeltaThreshold {
				wsFull++
				if inFold {
					wsFold++
				}
			}
			if inFold {
				foldTotal++
			}
			if masked[idx] {
				continue
			}
			unmaskedTotal++
			if isDark && pixL[idx] > 0.85 {
				darkBrightCount++
			}
			if pixC[idx] > chromaThreshold {
				chromeChromaCount++
				if hasPrimaryHue && circularAngleDiff(pixHue[idx], primaryHueRad) <= primaryHueTolRad {
					primaryAlignedCount++
				}
				deg := pixHue[idx] * 180.0 / math.Pi
				if deg < 0 {
					deg += 360.0
				}
				bin := int(deg/30.0) % 12
				hueBins[bin]++
			}
			if pixC[idx] > overSatThreshold {
				overSatCount++
			}
		}
	}

	// Count distinct chromatic hue clusters (peaks / non-adjacent active bins >= 3% of chromatic pixels
	// and >= 0.4% of total unmasked chrome pixels).
	hueClusters := countCircularHueClusters(hueBins, chromeChromaCount, unmaskedTotal)

	// 4x4 Sobel edge-energy map over luminance channel pixL (above fold).
	var cellEnergy [16]float64
	var cellCounts [16]int
	totalEdge := 0.0
	edgePixels := 0
	for y := 1; y < foldY-1; y++ {
		cy := min(3, y*4/max(1, foldY))
		for x := 1; x < dstW-1; x++ {
			cx := min(3, x*4/dstW)
			tl := pixL[(y-1)*dstW+(x-1)]
			tc := pixL[(y-1)*dstW+x]
			tr := pixL[(y-1)*dstW+(x+1)]
			ml := pixL[y*dstW+(x-1)]
			mr := pixL[y*dstW+(x+1)]
			bl := pixL[(y+1)*dstW+(x-1)]
			bc := pixL[(y+1)*dstW+x]
			br := pixL[(y+1)*dstW+(x+1)]
			gx := -tl + tr - 2*ml + 2*mr - bl + br
			gy := -tl - 2*tc - tr + bl + 2*bc + br
			mag := math.Hypot(gx, gy)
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
	edgeGini := ComputeGini(cellMeans)

	// Right-side empty rail ratio on desktop viewports (>= 1024px):
	// measures how much of the right-most 35% of the canvas (below top header 12%) is pure background
	// while the left half holds content.
	rightEmptyRail := 0.0
	if vw >= 1024 && dstW >= 40 && foldY >= 20 {
		yStart := foldY * 12 / 100
		xSplit := dstW * 65 / 100
		rightBg, rightTotal := 0, 0
		leftContent, leftTotal := 0, 0
		for y := yStart; y < foldY; y++ {
			row := y * dstW
			for x := 0; x < dstW; x++ {
				idx := row + x
				dl := pixL[idx] - bgL
				da := pixA[idx] - bgA
				db := pixB[idx] - bgB
				isBG := math.Sqrt(dl*dl+da*da+db*db) < bgDeltaThreshold
				if x >= xSplit {
					rightTotal++
					if isBG {
						rightBg++
					}
				} else if x < dstW/2 {
					leftTotal++
					if !isBG {
						leftContent++
					}
				}
			}
		}
		// Only flag an empty right rail if the left side actually has content (not a centered splash page).
		if rightTotal > 0 && leftTotal > 0 && float64(leftContent)/float64(leftTotal) >= 0.12 {
			// Also check if the layout is roughly symmetric (left margin empty too => centered container, not right-rail void).
			leftMarginBg, leftMarginTotal := 0, 0
			xLeftMargin := dstW * 15 / 100
			for y := yStart; y < foldY; y++ {
				row := y * dstW
				for x := 0; x < xLeftMargin; x++ {
					idx := row + x
					dl := pixL[idx] - bgL
					da := pixA[idx] - bgA
					db := pixB[idx] - bgB
					leftMarginTotal++
					if math.Sqrt(dl*dl+da*da+db*db) < bgDeltaThreshold {
						leftMarginBg++
					}
				}
			}
			leftMarginEmpty := 0.0
			if leftMarginTotal > 0 {
				leftMarginEmpty = float64(leftMarginBg) / float64(leftMarginTotal)
			}
			rightEmpty := float64(rightBg) / float64(rightTotal)
			// Asymmetric right void: right 35% is overwhelmingly empty while left edge is anchored with content.
			if leftMarginEmpty < 0.85 && rightEmpty > 0.90 {
				// Report fraction of viewport width that is empty on the right.
				emptyCols := 0
				for x := dstW - 1; x >= dstW/4; x-- {
					colBG := 0
					for y := yStart; y < foldY; y++ {
						idx := y*dstW + x
						dl := pixL[idx] - bgL
						da := pixA[idx] - bgA
						db := pixB[idx] - bgB
						if math.Sqrt(dl*dl+da*da+db*db) < bgDeltaThreshold {
							colBG++
						}
					}
					if float64(colBG)/float64(max(1, foldY-yStart)) >= 0.94 {
						emptyCols++
					} else {
						break
					}
				}
				rightEmptyRail = float64(emptyCols) / float64(dstW)
			}
		}
	}

	out := PixelTasteMetrics{
		WhitespaceRatioFull:  float64(wsFull) / float64(max(1, nPix)),
		SobelMeanEdgeDensity: meanEdge,
		SobelEdgeGini:        edgeGini,
		RightEmptyRailRatio:  rightEmptyRail,
		ChromeHueClusters:    hueClusters,
	}
	if foldTotal > 0 {
		out.WhitespaceRatioAboveFold = float64(wsFold) / float64(foldTotal)
	}
	if unmaskedTotal > 0 {
		out.DarkBrightIslandRatio = float64(darkBrightCount) / float64(unmaskedTotal)
		out.ChromeChromaShare = float64(chromeChromaCount) / float64(unmaskedTotal)
		out.OverSaturatedFillRatio = float64(overSatCount) / float64(unmaskedTotal)
	}
	if chromeChromaCount > 0 && hasPrimaryHue {
		out.PrimaryHueAlignmentShare = float64(primaryAlignedCount) / float64(chromeChromaCount)
	}
	return out
}

func circularAngleDiff(a, b float64) float64 {
	d := math.Abs(a - b)
	for d > math.Pi {
		d = math.Abs(d - 2*math.Pi)
	}
	return d
}

// countCircularHueClusters groups contiguous active 30° bins on the 12-bin hue wheel into
// distinct hue clusters so a slightly shifted tint doesn't double-count as two hues.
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
		return 6 // full rainbow spectrum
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
