package canvaspng

import "image"

// Fit is the size an image of w by h is resized to when a step of one pixel
// in the picture is (a, b) in it to the right and (c, d) down.
func Fit(w, h int, a, b, c, d float64) (int, int) {
	size := fit(image.Pt(w, h), matrix{a, b, c, d, 0, 0})
	return size.X, size.Y
}

var Resize = resize
