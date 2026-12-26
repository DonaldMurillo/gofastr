package image

import (
	"bytes"
	"encoding/binary"
	stdimage "image"
	"image/png"
	"math"
	"math/rand"
	"testing"

	"golang.org/x/image/tiff"
)

func fuzzRandBytes(n int) []byte {
	b := make([]byte, n)
	rand.New(rand.NewSource(0xC0FFEE)).Read(b)
	return b
}

func fuzzByteAt(b []byte, i int) byte {
	if len(b) == 0 {
		return 0
	}
	return b[i%len(b)]
}

func fuzzDims(wb, hb, shape byte) (int, int) {
	w, h := int(wb)%40+1, int(hb)%40+1
	switch {
	case shape&0x01 != 0:
		return 0, h
	case shape&0x02 != 0:
		return w, 0
	case shape&0x04 != 0:
		return 1, 512 + int(hb)*8
	case shape&0x08 != 0:
		return 512 + int(wb)*8, 1
	case shape&0x40 != 0:
		return 16384, 1
	case shape&0x80 != 0:
		return 16385, 1
	default:
		return w, h
	}
}

func fuzzPixel(mode byte, x, y, o int, pixels []byte) [4]uint8 {
	switch mode {
	case 1:
		return [4]uint8{uint8(x * 16), uint8(y * 16), uint8(x ^ y*8), 255}
	case 2:
		return [4]uint8{fuzzByteAt(pixels, o), fuzzByteAt(pixels, o+1), fuzzByteAt(pixels, o+2), 0}
	case 3:
		return [4]uint8{
			fuzzByteAt(pixels, o) ^ uint8(x*7+y*13), fuzzByteAt(pixels, o+1) ^ uint8(x*5+y*11),
			fuzzByteAt(pixels, o+2) ^ uint8(x*3+y*17), fuzzByteAt(pixels, o+3) ^ uint8(x+y*23),
		}
	default:
		return [4]uint8{fuzzByteAt(pixels, o), fuzzByteAt(pixels, o+1), fuzzByteAt(pixels, o+2), fuzzByteAt(pixels, o+3)}
	}
}

func fuzzBuildImage(wb, hb, flags, shape, opts byte, pixels []byte) *Image {
	w, h := fuzzDims(wb, hb, shape)
	mx, my := 0, 0
	if shape&0x10 != 0 {
		mx, my = 1+int(opts)%6, 1+int(flags)%6
	}
	pix := make([]byte, w*h*4)
	for y := range h {
		for x := range w {
			o := (y*w + x) * 4
			c := fuzzPixel(flags&3, x, y, o, pixels)
			copy(pix[o:o+4], c[:])
		}
	}
	rect := stdimage.Rect(mx, my, mx+w, my+h)
	var src stdimage.Image
	if flags&0x04 != 0 {
		rgba := stdimage.NewRGBA(rect)
		copy(rgba.Pix, pix)
		src = rgba
	} else {
		nrgba := stdimage.NewNRGBA(rect)
		copy(nrgba.Pix, pix)
		src = nrgba
	}
	return fuzzTransform(FromImage(src, FormatPNG), flags, shape, opts, pixels)
}

func fuzzTransform(img *Image, flags, shape, opts byte, pixels []byte) *Image {
	if flags&0x08 != 0 {
		var br, sa float64 = 0, 1
		if len(pixels) >= 8 {
			br = math.Float64frombits(binary.LittleEndian.Uint64(pixels[:8]))
		}
		if len(pixels) >= 16 {
			sa = math.Float64frombits(binary.LittleEndian.Uint64(pixels[8:16]))
		}
		img = img.Modulate(Modulation{Brightness: Float64(br), Saturation: Float64(sa)})
	}
	if flags&0x10 != 0 {
		img = img.Resize(1+int(opts)%36, 1+int(shape)%26)
	}
	if flags&0x20 != 0 {
		img = img.Rotate(int(opts) * 90)
	}
	if flags&0x40 != 0 {
		img = img.Flip().Flop()
	}
	return img
}

func fuzzVerifyEncoders(t *testing.T, img *Image, opts byte) {
	t.Helper()
	want := img.Bounds()
	pngLvl := png.CompressionLevel(int(opts)%4 - 3)
	if opts&0x80 != 0 {
		pngLvl = 9
	}
	for _, tc := range []struct {
		name string
		enc  *Encoder
	}{
		{"jpeg", img.JPEG(JPEGOptions{Quality: int(opts)%121 - 10})},
		{"png", img.PNG(PNGOptions{Compression: pngLvl})},
		{"gif", img.GIF(GIFOptions{NumColors: int(opts) % 300})},
		{"bmp", img.BMP()},
		{"tiff", img.TIFF(TIFFOptions{Compression: tiff.CompressionType(int(opts) % 4), Predictor: opts&1 != 0})},
		{"webp", img.WebP(WebPOptions{Lossy: opts&0x40 != 0})},
	} {
		out, err := tc.enc.Bytes()
		if err != nil || want.Dx() == 0 || want.Dy() == 0 {
			continue
		}
		if dec, derr := DecodeBytes(out); derr != nil || dec.Bounds().Dx() != want.Dx() || dec.Bounds().Dy() != want.Dy() {
			t.Errorf("%s: decode err=%v", tc.name, derr)
		}
	}
}

func FuzzEncodePipeline(f *testing.F) {
	f.Add(uint8(1), uint8(1), uint8(0), uint8(0), uint8(0), []byte{0, 0, 0, 255})
	f.Add(uint8(2), uint8(2), uint8(0), uint8(0), uint8(0), []byte{255, 0, 0, 255, 0, 255, 0, 255, 0, 0, 255, 255, 255, 255, 255, 128})
	f.Add(uint8(16), uint8(16), uint8(1), uint8(0), uint8(0), []byte(nil))
	f.Add(uint8(8), uint8(8), uint8(2), uint8(0), uint8(0), bytes.Repeat([]byte{0xAB, 0xCD, 0xEF, 0}, 64))
	f.Add(uint8(255), uint8(255), uint8(3), uint8(0), uint8(0xFF), fuzzRandBytes(1600*4))
	f.Add(uint8(0), uint8(0), uint8(0), uint8(0x04), uint8(0), []byte(nil))
	f.Add(uint8(0), uint8(0), uint8(0), uint8(0x08), uint8(0), []byte(nil))
	f.Add(uint8(0), uint8(0), uint8(0), uint8(0x40), uint8(0), []byte(nil))
	f.Add(uint8(0), uint8(0), uint8(0), uint8(0x80), uint8(0), []byte(nil))
	f.Add(uint8(3), uint8(3), uint8(0), uint8(0x10), uint8(0), make([]byte, 36))
	f.Add(uint8(0), uint8(0), uint8(0), uint8(0x01), uint8(0), []byte(nil))
	f.Fuzz(func(t *testing.T, wb, hb, flags, shape, opts byte, pixels []byte) {
		fuzzVerifyEncoders(t, fuzzBuildImage(wb, hb, flags, shape, opts, pixels), opts)
	})
}

func FuzzCountGIFFrames(f *testing.F) {
	f.Add([]byte("GIF89a\x01\x00\x01\x00\x00\x00\x00"))
	f.Add([]byte("GIF87a\x00"))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		if n := countGIFFrames(data); n < 1 {
			t.Errorf("frame count %d < 1", n)
		}
	})
}

func FuzzReadJPEGOrientation(f *testing.F) {
	f.Add([]byte{0xFF, 0xD8, 0xFF, 0xE1})
	f.Add([]byte{0xFF, 0xD8})
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		if o := readJPEGOrientation(data); o < 0 || o > 8 {
			t.Errorf("orientation %d out of 0..8", o)
		}
	})
}

func FuzzSniff(f *testing.F) {
	f.Add([]byte{0xFF, 0xD8, 0xFF, 0xE0, 0, 0, 0, 0, 0, 0, 0, 0})
	f.Add([]byte("RIFF\x00\x00\x00\x00WEBP"))
	f.Add([]byte("GIF87a\x00\x00\x00\x00\x00\x00"))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		if got := Sniff(data); got < FormatUnknown || got > FormatWebP {
			t.Errorf("Sniff out-of-range %v", got)
		}
	})
}
