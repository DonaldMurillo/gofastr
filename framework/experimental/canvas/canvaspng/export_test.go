package canvaspng

import "image"

// Fit is the size an image of w by h is resized to when a step of one pixel
// in the picture is (a, b) in it to the right and (c, d) down.
func Fit(w, h int, a, b, c, d float64) (int, int) {
	size := fit(image.Pt(w, h), matrix{a, b, c, d, 0, 0})
	return size.X, size.Y
}

var Resize = resize

// Kept is how many pixels are kept after img is resized to each size in turn.
func Kept(img image.Image, to ...image.Point) int {
	var r resized
	for _, size := range to {
		r.get(img, imageSize{part: img.Bounds(), to: size})
	}
	pixels := 0
	for _, small := range r.kept {
		pixels += len(small.Pix) / 4
	}
	return pixels
}
