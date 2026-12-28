package canvaspng

import "image"

func Fit(w, h int, a, b, c, d float64) (int, int) {
	s := fit(image.Pt(w, h), matrix{a, b, c, d, 0, 0})
	return s.X, s.Y
}

var Resize = resize

func Kept(img image.Image, to ...image.Point) (pixels int) {
	var r resized
	for _, s := range to {
		r.get(img, imageSize{part: img.Bounds(), to: s})
	}
	for _, small := range r.kept {
		pixels += len(small.Pix) / 4
	}
	return pixels
}
