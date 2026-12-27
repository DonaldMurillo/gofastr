//gofastr:test-reads core/i18n/cldr_langnames.bin.gz

package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUmmAlQuraRejectsOutOfRangeValues(t *testing.T) {
	for _, tc := range []struct{ name, mask, correction, invalidTable string }{
		{"valid", "0xFFF", "-1", ""},
		{"mask", "0x1000", "0", "UMALQURA_MONTHLENGTH"},
		{"correction", "0xFFF", "999999999999999999999", "umAlQuraYrStartEstimateFix"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const tables = "UMALQURA_MONTHLENGTH[] = {%s%s}; umAlQuraYrStartEstimateFix[] = {%s%s};"
			src := fmt.Sprintf(tables, tc.mask, strings.Repeat(",0xFFF", 300), tc.correction, strings.Repeat(",0", 300))
			var out bytes.Buffer
			err := emitUmmAlQura(&out, []byte(src))
			if tc.invalidTable == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.invalidTable+" year 1300") {
				t.Fatalf("error = %v, want table %s and year 1300", err, tc.invalidTable)
			}
		})
	}
}

func TestWidenMonth(t *testing.T) {
	for pattern, want := range map[string]string{
		"LLL y":           "LLLL y",
		"y MMMM":          "y MMMM",
		"'MMM' MMM ''LLL": "'MMM' MMMM ''LLLL",
	} {
		if got := widenMonth(pattern); got != want {
			t.Errorf("widenMonth(%q) = %q, want %q", pattern, got, want)
		}
	}
}

func TestEncodeLangNamesBinMatchesCheckedInFile(t *testing.T) {
	got, err := encodeLangNamesBin()
	if err != nil {
		t.Fatal(err)
	}
	wantPath := filepath.Join("..", "..", "cldr_langnames.bin.gz")
	want, err := os.ReadFile(wantPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("encodeLangNamesBin() output (%d B) differs from %s (%d B)", len(got), wantPath, len(want))
	}
}
