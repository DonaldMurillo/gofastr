package placement

import (
	"math"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
)

// MinVisibleWidth and MinVisibleHeight are how much of a remembered frame must lie on one screen, in points, for it to be restored.
const (
	MinVisibleWidth  = 100.0
	MinVisibleHeight = 50.0
)

// Rect is a rectangle in one platform's screen units.
type Rect struct{ X, Y, W, H float64 }

// Meets reports whether frame overlaps screen by at least MinVisibleWidth by MinVisibleHeight, each times scale (the screen's units per point) and rounded.
func Meets(frame, screen Rect, scale float64) bool {
	w := math.Min(frame.X+frame.W, screen.X+screen.W) - math.Max(frame.X, screen.X)
	h := math.Min(frame.Y+frame.H, screen.Y+screen.H) - math.Max(frame.Y, screen.Y)
	return w >= math.Round(MinVisibleWidth*scale) && h >= math.Round(MinVisibleHeight*scale)
}

func rectOf(f desktop.Frame) Rect {
	return Rect{X: float64(f.X), Y: float64(f.Y), W: float64(f.Width), H: float64(f.Height)}
}

// Restore chooses the initial remembered frame in top-left screen points.
func Restore(frame *desktop.Frame, screens []desktop.Frame, defaultWidth, defaultHeight int) *desktop.Frame {
	if frame == nil {
		return nil
	}
	if frame.Width > 0 && frame.Height > 0 && frame.Width <= 32767 && frame.Height <= 32767 {
		for _, screen := range screens {
			if screen.Width <= 0 || screen.Height <= 0 {
				continue
			}
			if Meets(rectOf(*frame), rectOf(screen), 1) {
				copy := *frame
				return &copy
			}
		}
	}
	for _, screen := range screens {
		if screen.Width <= 0 || screen.Height <= 0 {
			continue
		}
		width := min(max(defaultWidth, 1), screen.Width, 32767)
		height := min(max(defaultHeight, 1), screen.Height, 32767)
		return &desktop.Frame{
			X: screen.X + (screen.Width-width)/2, Y: screen.Y + (screen.Height-height)/2,
			Width: width, Height: height,
		}
	}
	return nil
}
