package jpegcost

import (
	"errors"
	"math"
	"strings"
	"testing"
)

func TestScanBudgetSaturates(t *testing.T) {
	if got := (Limits{MaxPixels: math.MaxInt64 / 2}).withDefaults().MaxScanPixels; got != math.MaxInt64 {
		t.Fatalf("budget %d, want MaxInt64", got)
	}
	if got := (Limits{MaxPixels: 100}).withDefaults().MaxScanPixels; got != 1000 {
		t.Fatalf("budget %d, want ten walks of the pixel cap", got)
	}
}

func TestScanCountSkipsFillBytes(t *testing.T) {
	d := []byte{0xFF, 0xD8, 0xFF, 0xFF, 0xDA, 0x00, 0x02, 0xFF, 0xD9}
	if got := CountScans(d); got != 1 {
		t.Fatalf("scans %d, want 1", got)
	}
}

// sof builds SOI, an APP0 whose payload holds marker-shaped bytes, then a
// frame header of the given marker over the given components (sampling
// bytes, one per component).
func sof(marker byte, w, h int, sampling ...byte) []byte {
	d := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x06, 0xFF, 0xC2, 0xFF, 0xDA}
	n := 8 + 3*len(sampling)
	d = append(d, 0xFF, marker, byte(n>>8), byte(n), 8, byte(h>>8), byte(h), byte(w>>8), byte(w), byte(len(sampling)))
	for i, hv := range sampling {
		d = append(d, byte(i+1), hv, 0)
	}
	return d
}

func TestProgressiveCoeffBytes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		data   []byte
		want   int64
		wantOK bool
	}{
		// 4:2:0 over 16×16: one MCU, four luma blocks and one per chroma.
		{"4:2:0", sof(0xC2, 16, 16, 0x22, 0x11, 0x11), 6 * 256, true},
		// 4:4:4 over 17×9 rounds up to whole blocks: 3×2 per component.
		{"4:4:4 partial blocks", sof(0xC2, 17, 9, 0x11, 0x11, 0x11), 3 * 6 * 256, true},
		// A grayscale frame declaring 2×2 is read as 1×1.
		{"gray 2x2", sof(0xC2, 16, 8, 0x22), 2 * 256, true},
		{"8192 square 4:4:4", sof(0xC2, 8192, 8192, 0x11, 0x11, 0x11), 3 * 1024 * 1024 * 256, true},
		{"baseline", sof(0xC0, 8192, 8192, 0x11, 0x11, 0x11), 0, true},
		{"truncated", sof(0xC2, 16, 16, 0x11, 0x11, 0x11)[:20], 0, false},
	} {
		got, ok := ProgressiveCoeffBytes(tc.data)
		if got != tc.want || ok != tc.wantOK {
			t.Errorf("%s: got (%d, %v), want (%d, %v)", tc.name, got, ok, tc.want, tc.wantOK)
		}
	}
}

func TestJPEGCostSkipsExtraneousBytes(t *testing.T) {
	clean := sof(0xC2, 64, 64, 0x11, 0x11, 0x11)
	for _, junk := range [][]byte{{0x42}, {0xFF, 0}, {0x42, 0xFF, 0, 0x55}, {0xFF, 0xFF, 0xFF}} {
		data := append(append(append([]byte{}, clean[:10]...), junk...), clean[10:]...)
		if cost, ok := ProgressiveCoeffBytes(data); !ok || cost != 192*256 {
			t.Errorf("junk %x: cost=(%d, %v), want (49152, true)", junk, cost, ok)
		}
	}
}

func TestProgressiveCoeffBytesRefusals(t *testing.T) {
	dac := []byte{0xFF, 0xD8, 0xFF, 0xCC, 0x00, 0x04, 0, 0}
	for _, tc := range []struct {
		name   string
		data   []byte
		want   int64
		wantOK bool
	}{
		{"extended sequential", sof(0xC1, 16, 16, 0x11), 0, true},
		{"lossless frame", sof(0xC3, 16, 16, 0x11), 0, false},
		{"no SOI", append([]byte{0xFF, 0x00}, sof(0xC2, 16, 16, 0x11)[2:]...), 0, false},
		{"scan before frame", []byte{0xFF, 0xD8, 0xFF, 0xDA, 0x00, 0x02, 0xFF, 0xD9}, 0, false},
		{"zero width", sof(0xC2, 0, 16, 0x11), 0, false},
		{"zero sampling", sof(0xC2, 16, 16, 0x01, 0x11), 0, false},
		{"DAC is skipped", append(dac, sof(0xC2, 16, 16, 0x11)[2:]...), 4 * 256, true},
		{"DHT is skipped", append([]byte{0xFF, 0xD8, 0xFF, 0xC4, 0x00, 0x04, 0, 0}, sof(0xC2, 16, 16, 0x11)[2:]...), 4 * 256, true},
	} {
		got, ok := ProgressiveCoeffBytes(tc.data)
		if got != tc.want || ok != tc.wantOK {
			t.Errorf("%s: got (%d, %v), want (%d, %v)", tc.name, got, ok, tc.want, tc.wantOK)
		}
	}
}

func TestCheckDecodeRefusesInCostOrderBeforeReadingDims(t *testing.T) {
	withScans := func(d []byte, n int) []byte {
		for range n {
			d = append(d, 0xFF, 0xDA, 0x00, 0x02)
		}
		return append(d, 0xFF, 0xD9, 0xFF, 0xDA)
	}
	progressive := sof(0xC2, 16, 16, 0x22, 0x11, 0x11)
	baseline := withScans(sof(0xC0, 100, 100, 0x11), 2)
	errDims := errors.New("header unreadable")
	for _, tc := range []struct {
		name     string
		data     []byte
		w, h     int
		dimsErr  error
		limits   Limits
		want     string
		readDims bool
	}{
		{"scan cap", withScans(sof(0xC0, 8, 8, 0x11), 3), 8, 8, nil, Limits{MaxScans: 2}, "carries 3 scans, over the 2-scan decode cap", false},
		{"no frame header", []byte{0xFF, 0xD8}, 8, 8, nil, Limits{}, "cannot estimate JPEG coefficient memory", false},
		{"coefficient cap", progressive, 16, 16, nil, Limits{MaxCoeffBytes: 1535}, "needs 1536 bytes of coefficients, over the 1535-byte decode cap", false},
		{"coefficients at the cap", progressive, 16, 16, nil, Limits{MaxCoeffBytes: 1536}, "", true},
		{"dims error", baseline, 0, 0, errDims, Limits{}, "header unreadable", true},
		{"zero width", baseline, 0, 100, nil, Limits{}, "invalid image dimensions in header", true},
		{"negative height", baseline, 100, -1, nil, Limits{}, "invalid image dimensions in header", true},
		{"pixel cap", baseline, 100, 100, nil, Limits{MaxPixels: 9999}, "100x100 header exceeds the 9999-pixel decode cap", true},
		{"pixels at the cap", baseline, 100, 100, nil, Limits{MaxPixels: 10000}, "", true},
		{"scan budget", baseline, 100, 100, nil, Limits{MaxScanPixels: 19999}, "carries 2 scans of a 100x100 frame, over the 19999 pixel-scan decode budget", true},
		{"scans at the budget", baseline, 100, 100, nil, Limits{MaxScanPixels: 20000}, "", true},
		{"defaults", baseline, 100, 100, nil, Limits{}, "", true},
	} {
		read := false
		err := CheckDecode(tc.data, func() (int, int, error) {
			read = true
			return tc.w, tc.h, tc.dimsErr
		}, tc.limits)
		got := ""
		if err != nil {
			got = err.Error()
		}
		if !strings.Contains(got, tc.want) || (tc.want == "") != (err == nil) || read != tc.readDims {
			t.Errorf("%s: err %q (dims read: %v), want %q (dims read: %v)", tc.name, got, read, tc.want, tc.readDims)
		}
		if tc.dimsErr != nil && !errors.Is(err, tc.dimsErr) {
			t.Errorf("%s: the dims error was not returned as is: %v", tc.name, err)
		}
	}
}
