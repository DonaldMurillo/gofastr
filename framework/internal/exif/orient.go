package exif

import (
	"image"
	"image/draw"
)

// Orient returns img with an EXIF orientation of 2 to 8 baked into its pixels, drawn into newDst of the turned
// bounds; any other orientation returns img itself.
func Orient(img image.Image, orient int, newDst func(image.Rectangle) draw.Image) image.Image {
	if orient < 2 || orient > 8 {
		return img
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	rect := image.Rect(0, 0, w, h)
	if orient >= 5 {
		rect = image.Rect(0, 0, h, w)
	}
	dst := newDst(rect)
	for y := range h {
		for x := range w {
			dx, dy := orientedCoordinates(orient, x, y, w, h)
			dst.Set(dx, dy, img.At(b.Min.X+x, b.Min.Y+y))
		}
	}
	return dst
}

func orientedCoordinates(orient, x, y, w, h int) (int, int) {
	switch orient {
	case 2:
		return w - 1 - x, y
	case 3:
		return w - 1 - x, h - 1 - y
	case 4:
		return x, h - 1 - y
	case 5:
		return y, x
	case 6:
		return h - 1 - y, x
	case 7:
		return h - 1 - y, w - 1 - x
	case 8:
		return y, w - 1 - x
	}
	return x, y
}
