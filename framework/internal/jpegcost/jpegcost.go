// Package jpegcost estimates what image/jpeg will allocate for a JPEG from its header alone, and refuses one past the decode caps: CheckDecode.
package jpegcost

import (
	"errors"
	"fmt"
	"math"
)

// The decode caps a zero Limits field takes.
const (
	DefaultMaxPixels     int64 = 64 * 1024 * 1024
	DefaultMaxScans            = 64
	ScanWalksAtPixelCap        = 10
	DefaultMaxCoeffBytes int64 = 512 << 20
)

// Limits are the caps CheckDecode applies; a zero field takes its default, and MaxScanPixels defaults to ScanWalksAtPixelCap times MaxPixels.
type Limits struct {
	MaxPixels     int64
	MaxScans      int
	MaxScanPixels int64
	MaxCoeffBytes int64
}

// CheckDecode refuses a JPEG whose scans pass MaxScans, whose progressive coefficients pass MaxCoeffBytes or cannot be
// estimated, and then, with dims read only once those pass, whose area passes MaxPixels or whose scans times area pass
// MaxScanPixels; an error from dims is returned as is.
func CheckDecode(data []byte, dims func() (width, height int, err error), l Limits) error {
	l = l.withDefaults()
	scans := CountScans(data)
	if scans > l.MaxScans {
		return fmt.Errorf("JPEG carries %d scans, over the %d-scan decode cap", scans, l.MaxScans)
	}
	n, ok := ProgressiveCoeffBytes(data)
	if !ok {
		return errors.New("cannot estimate JPEG coefficient memory")
	}
	if n > l.MaxCoeffBytes {
		return fmt.Errorf("progressive JPEG needs %d bytes of coefficients, over the %d-byte decode cap", n, l.MaxCoeffBytes)
	}
	width, height, err := dims()
	if err != nil {
		return err
	}
	if width <= 0 || height <= 0 {
		return errors.New("invalid image dimensions in header")
	}
	if int64(width) > l.MaxPixels/int64(height) {
		return fmt.Errorf("%dx%d header exceeds the %d-pixel decode cap", width, height, l.MaxPixels)
	}
	if int64(scans) > l.MaxScanPixels/(int64(width)*int64(height)) {
		return fmt.Errorf("JPEG carries %d scans of a %dx%d frame, over the %d pixel-scan decode budget", scans, width, height, l.MaxScanPixels)
	}
	return nil
}

func (l Limits) withDefaults() Limits {
	if l.MaxPixels <= 0 {
		l.MaxPixels = DefaultMaxPixels
	}
	if l.MaxScans <= 0 {
		l.MaxScans = DefaultMaxScans
	}
	if l.MaxScanPixels <= 0 {
		l.MaxScanPixels = math.MaxInt64
		if l.MaxPixels <= math.MaxInt64/ScanWalksAtPixelCap {
			l.MaxScanPixels = ScanWalksAtPixelCap * l.MaxPixels
		}
	}
	if l.MaxCoeffBytes <= 0 {
		l.MaxCoeffBytes = DefaultMaxCoeffBytes
	}
	return l
}

// CountScans counts a JPEG's start-of-scan markers, stopping at its end-of-image marker.
func CountScans(d []byte) int {
	n := 0
	for i := 2; i+1 < len(d); {
		if d[i] != 0xFF {
			i++
			continue
		}
		m := d[i+1]
		switch {
		case m == 0xFF:
			i++
			continue
		case m == 0x00 || m == 0x01 || m == 0xD8 || (m >= 0xD0 && m <= 0xD7):
			i += 2
			continue
		case m == 0xD9:
			return n
		}
		if m == 0xDA {
			n++
		}
		if i+3 >= len(d) {
			return n
		}
		i += 2 + (int(d[i+2])<<8 | int(d[i+3]))
	}
	return n
}

const blockBytes = 64 * 4

// ProgressiveCoeffBytes returns the bytes image/jpeg keeps for a progressive frame's coefficients, zero for a
// sequential one; false means the header is unreadable and the caller must refuse to decode.
func ProgressiveCoeffBytes(d []byte) (int64, bool) {
	if len(d) < 2 || d[0] != 0xFF || d[1] != 0xD8 {
		return 0, false
	}
	for i := 2; i+3 < len(d); {
		if d[i] != 0xFF {
			i++
			continue
		}
		m := d[i+1]
		switch {
		case m == 0xFF:
			i++
			continue
		case m == 0x00 || m == 0x01 || (m >= 0xD0 && m <= 0xD7):
			i += 2
			continue
		case m == 0xD9 || m == 0xDA:
			return 0, false
		}
		n := int(d[i+2])<<8 | int(d[i+3])
		end := i + 2 + n
		if n < 2 || end > len(d) {
			return 0, false
		}
		if m >= 0xC0 && m <= 0xCF && m != 0xC4 && m != 0xC8 && m != 0xCC {
			if m == 0xC0 || m == 0xC1 {
				return 0, true
			}
			if m != 0xC2 {
				return 0, false
			}
			return sof2CoeffBytes(d[i+4 : end])
		}
		i += 2 + n
	}
	return 0, false
}

func sof2CoeffBytes(p []byte) (int64, bool) {
	if len(p) < 6 {
		return 0, false
	}
	height := int64(p[1])<<8 | int64(p[2])
	width := int64(p[3])<<8 | int64(p[4])
	nComp := int(p[5])
	if height == 0 || width == 0 || nComp == 0 || len(p) < 6+3*nComp {
		return 0, false
	}
	hs := make([]int64, nComp)
	vs := make([]int64, nComp)
	maxH, maxV := int64(1), int64(1)
	for c := range nComp {
		hv := p[7+3*c]
		h, v := int64(hv>>4), int64(hv&0x0F)
		if h < 1 || v < 1 {
			return 0, false
		}
		if nComp == 1 {
			h, v = 1, 1
		}
		hs[c], vs[c] = h, v
		maxH, maxV = max(maxH, h), max(maxV, v)
	}
	mxx := (width + 8*maxH - 1) / (8 * maxH)
	myy := (height + 8*maxV - 1) / (8 * maxV)
	var blocks int64
	for c := range nComp {
		blocks += mxx * myy * hs[c] * vs[c]
	}
	return blocks * blockBytes, true
}
