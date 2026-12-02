package image

import (
	"bytes"
	"testing"
)

// Every encoder reads its options through firstOption: no options is the
// zero value, and only the first of several counts.
func TestEncodersTakeTheFirstOption(t *testing.T) {
	img := FromImage(gradient(16, 16), FormatPNG)
	same := func(a, b *Encoder, what string) {
		t.Helper()
		x, err1 := a.Bytes()
		y, err2 := b.Bytes()
		if err1 != nil || err2 != nil || !bytes.Equal(x, y) {
			t.Errorf("%s: errors %v %v, equal %v", what, err1, err2, bytes.Equal(x, y))
		}
	}
	same(img.GIF(), img.GIF(GIFOptions{NumColors: 256}), "GIF default is 256 colors")
	same(img.GIF(GIFOptions{NumColors: 4}, GIFOptions{NumColors: 256}), img.GIF(GIFOptions{NumColors: 4}), "GIF takes the first option")
	same(img.JPEG(JPEGOptions{Quality: 20}, JPEGOptions{Quality: 90}), img.JPEG(JPEGOptions{Quality: 20}), "JPEG takes the first option")
	same(img.PNG(PNGOptions{Compression: -2}, PNGOptions{Compression: 7}), img.PNG(PNGOptions{Compression: -2}), "PNG takes the first option")
	same(img.TIFF(), img.TIFF(TIFFOptions{}), "TIFF default is the zero options")
	same(img.WebP(WebPOptions{}, WebPOptions{Lossy: true}), img.WebP(), "WebP takes the first option")
	differ := func(a, b *Encoder, what string) {
		t.Helper()
		x, err1 := a.Bytes()
		y, err2 := b.Bytes()
		if err1 != nil || err2 != nil || bytes.Equal(x, y) {
			t.Errorf("%s: errors %v %v, equal %v", what, err1, err2, bytes.Equal(x, y))
		}
	}
	differ(img.GIF(GIFOptions{NumColors: 4}), img.GIF(), "GIF honours its first option")
	differ(img.JPEG(JPEGOptions{Quality: 20}), img.JPEG(), "JPEG honours its first option")
	if e := img.BMP(); e.Format() != FormatBMP {
		t.Errorf("BMP format %v", e.Format())
	} else if _, err := e.Bytes(); err != nil {
		t.Errorf("BMP: %v", err)
	}
}
