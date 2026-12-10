package image

import (
	"fmt"
	stdimage "image"
	"image/draw"
	"log/slog"
)

var defaultAppIconSizes = []int{32, 180, 192, 512}

// DeriveAppIcons decodes source, applies its EXIF orientation, center-crops it
// to a square, and encodes a PNG for each requested pixel size (defaulting to
// 32, 180, 192 and 512 when sizes is empty). Pass the returned map to
// uihost.WithAppIcons.
func DeriveAppIcons(source []byte, sizes ...int) (map[int][]byte, error) {
	if len(sizes) == 0 {
		sizes = defaultAppIconSizes
	}
	for _, size := range sizes {
		if size <= 0 {
			return nil, fmt.Errorf("image: DeriveAppIcons size must be positive, got %d", size)
		}
	}
	src, err := DecodeBytes(source)
	if err != nil {
		return nil, err
	}
	sq := squareCrop(src.AutoOrient())
	icons := make(map[int][]byte, len(sizes))
	for _, size := range sizes {
		if err := sq.checkResize(size, size); err != nil {
			return nil, fmt.Errorf("image: DeriveAppIcons size %dpx: %w", size, err)
		}
		b, err := sq.Resize(size, size).PNG().Bytes()
		if err != nil {
			return nil, fmt.Errorf("image: DeriveAppIcons encode %dpx: %w", size, err)
		}
		icons[size] = b
	}
	return icons, nil
}

// AppIcons derives the standard 32, 180, 192 and 512 px PNG app icons from one
// source image for uihost.WithAppIcons; an undecodable or unencodable source
// logs a warning and returns nil so startup never fails.
func AppIcons(source []byte) map[int][]byte {
	icons, err := DeriveAppIcons(source)
	if err != nil {
		slog.Default().Warn("image: AppIcons source is not a decodable image; skipping icon generation", "err", err)
		return nil
	}
	return icons
}

func squareCrop(img *Image) *Image {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w == h {
		return img
	}
	side := min(h, w)
	x0 := b.Min.X + (w-side)/2
	y0 := b.Min.Y + (h-side)/2
	dst := stdimage.NewNRGBA(stdimage.Rect(0, 0, side, side))
	draw.Draw(dst, dst.Bounds(), img.GoImage(), stdimage.Pt(x0, y0), draw.Src)
	return FromImage(dst, img.Format())
}
