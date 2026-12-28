package image

import (
	"fmt"
	stdimage "image"
	"image/draw"
	"log/slog"
	"slices"
	"sort"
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
	if err := validateAppIconSizes(sizes); err != nil {
		return nil, err
	}
	src, err := DecodeBytes(source)
	if err != nil {
		return nil, err
	}
	sq := squareCrop(src.AutoOrient())
	ordered := slices.Clone(sizes)
	sort.Slice(ordered, func(i, j int) bool { return ordered[j] < ordered[i] })
	return encodeAppIcons(sq, ordered)
}

func validateAppIconSizes(sizes []int) error {
	for _, size := range sizes {
		if size <= 0 {
			return fmt.Errorf("image: DeriveAppIcons size must be positive, got %d", size)
		}
	}
	return nil
}

func encodeAppIcons(sq *Image, ordered []int) (map[int][]byte, error) {
	icons := make(map[int][]byte, len(ordered))
	cur := sq
	for _, size := range ordered {
		if _, dup := icons[size]; dup {
			continue
		}
		if err := sq.checkResize(size, size); err != nil {
			return nil, fmt.Errorf("image: DeriveAppIcons size %dpx: %w", size, err)
		}
		resized, nextCur := resizeAppIcon(sq, cur, size)
		cur = nextCur
		b, err := resized.PNG().Bytes()
		if err != nil {
			return nil, fmt.Errorf("image: DeriveAppIcons encode %dpx: %w", size, err)
		}
		icons[size] = b
	}
	return icons, nil
}

func resizeAppIcon(sq, cur *Image, size int) (resized, nextCur *Image) {
	base := sq
	if cur.Bounds().Dx() >= size && cur.Bounds().Dx() < sq.Bounds().Dx() {
		base = cur
	}
	resized = base
	if base.Bounds().Dx() != size || base.Bounds().Dy() != size {
		resized = base.Resize(size, size)
	}
	nextCur = cur
	if size < sq.Bounds().Dx() {
		nextCur = resized
	}
	return resized, nextCur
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
