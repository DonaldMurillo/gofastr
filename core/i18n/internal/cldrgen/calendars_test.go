//gofastr:test-reads core/i18n/cldr_langnames.bin.gz

package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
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

func gunzip(t *testing.T, gz []byte) []byte {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(zr)
	if err != nil {
		_ = zr.Close()
		t.Fatal(err)
	}
	if err := zr.Close(); err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestEncodeLangNamesBinMatchesCheckedInFile(t *testing.T) {
	gotGZ, err := encodeLangNamesBin()
	if err != nil {
		t.Fatal(err)
	}
	wantPath := filepath.Join("..", "..", "cldr_langnames.bin.gz")
	wantGZ, err := os.ReadFile(wantPath)
	if err != nil {
		t.Fatal(err)
	}
	got := gunzip(t, gotGZ)
	want := gunzip(t, wantGZ)
	if !bytes.Equal(got, want) {
		t.Fatalf("encodeLangNamesBin() payload (%d B) differs from %s (%d B); run `go run ./core/i18n/internal/cldrgen` from the repo root", len(got), wantPath, len(want))
	}
}

func TestSupplementalChainsPluralsAndDayPeriods(t *testing.T) {
	sup := &supplemental{
		rules:   map[string]pluralRules{"pt": {samples: [6]string{"", "1", "", "", "", "2"}}, "und": {}},
		ids:     []string{"pt", "und"},
		parents: map[string]string{"pt-ao": "pt-pt"},
	}
	const rules = `{"pt":{"am":{"_from":"00:00","_before":"12:00"},"noon":{"_at":"12:00"},
		"morning1":{"_from":"06:00","_before":"12:00"},"night1":{"_from":"19:00","_before":"24:00"}},"xx":{"bad":{"_at":"25:00"}}}`
	if err := json.Unmarshal([]byte(rules), &sup.periods); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(sup.chain("pt-AO"), " "); got != "pt-ao pt-pt pt" || sup.chain("root") != nil {
		t.Fatalf("chain(pt-AO) = %q, chain(root) = %v", got, sup.chain("root"))
	}
	for loc, want := range map[string]string{"pt-AO": "pt", "zz-ZZ": "und"} {
		if id, ok := sup.pluralID(loc); id != want || !ok {
			t.Errorf("pluralID(%s) = %q, %v; want %q", loc, id, ok, want)
		}
	}
	names := map[string]string{"noon": "meio-dia", "morning1": "da manhã", "night1": "da noite", "bad": "x"}
	got, err := sup.periodsFor("pt-AO", names)
	if want := []period{{360, 720, "da manhã"}, {720, 720, "meio-dia"}, {1140, 1440, "da noite"}}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("periodsFor(pt-AO) = %v, %v; want %v", got, err, want)
	}
	for wantErr, call := range map[string]func() ([]period, error){
		"en: a B pattern and no day-period rules": func() ([]period, error) { return sup.periodsFor("en", names) },
		"pt: no name for day period morning1":     func() ([]period, error) { return sup.periodsFor("pt", nil) },
		`xx bad: time "25:00"`:                    func() ([]period, error) { return sup.periodsFor("xx", names) },
	} {
		if got, err := call(); got != nil || err == nil || err.Error() != wantErr {
			t.Errorf("periodsFor = %v, %v; want error %q", got, err, wantErr)
		}
	}
}

func TestSamplesAndInheritedDayPeriods(t *testing.T) {
	sup := &supplemental{rules: map[string]pluralRules{"pt": {samples: [6]string{"", "1", "", "", "", "2"}}, "und": {}}, ids: []string{"pt", "und"}}
	samples, err := renderSamples(sup)
	if err != nil || !strings.Contains(string(samples), `"pt": [6]string{"", "1", "", "", "", "2"},`) || strings.Contains(string(samples), `"und"`) {
		t.Errorf("renderSamples = %s, %v", samples, err)
	}
	records := []record{{clocks: [4]string{"h:mm:ss a", "h:mm a"}}, {clocks: [4]string{"h:mm:ss", "h:mm"}}}
	if err := inheritDayPeriods(records, []string{"pt", "pt-AO"}, sup); err != nil || records[1].clocks != records[0].clocks {
		t.Errorf("pt-AO clocks = %v (%v), want its parent's %v", records[1].clocks, err, records[0].clocks)
	}
	if err := inheritDayPeriods(records[1:], []string{"de"}, &supplemental{}); err != nil {
		t.Errorf("a pattern that already names a day period: %v", err)
	}
	orphan := []record{{clocks: [4]string{"h:mm:ss", "h:mm"}}}
	if err := inheritDayPeriods(orphan, []string{"de"}, sup); err == nil || err.Error() != `de: no day period in "h:mm:ss" or a parent's` {
		t.Errorf("inheritDayPeriods without a parent pattern: %v", err)
	}
}

func TestGeneratorValueParsers(t *testing.T) {
	for hm, want := range map[string]int{"00:00": 0, "06:30": 390, "24:00": 1440, "24:01": -1, "12:60": -1, "6": -1, "a:b": -1, "-1:00": -1} {
		if got, err := minutes(hm); (err != nil) != (want < 0) || (err == nil && got != want) {
			t.Errorf("minutes(%q) = %d, %v; want %d", hm, got, err, want)
		}
	}
	for digits, want := range map[string]int{"0": 0, "20": 20, "21": -1, "-1": -1, "two": -1} {
		got, err := currencyDigits("JPY", digits)
		if (err != nil) != (want < 0) || (err == nil && got != want) || (err != nil && err.Error() != fmt.Sprintf("currencyData JPY: digits %q", digits)) {
			t.Errorf("currencyDigits(%q) = %d, %v; want %d", digits, got, err, want)
		}
	}
}

func TestPatternFieldsAndFormatHelpers(t *testing.T) {
	if !upperLetters("USD", 3) || upperLetters("usd", 3) || upperLetters("USDT", 3) || upperLetters("U1D", 3) {
		t.Error("upperLetters accepts exactly size upper-case ASCII letters")
	}
	if !hasField("h:mm B", "B") || hasField("h:mm 'B' a", "B") || !usesFlexiblePeriod(&record{clocks: [4]string{"h:mm B"}}) || usesFlexiblePeriod(&record{time: [4]string{"h:mm a"}}) {
		t.Error("a B field counts only outside quotes")
	}
	var formats dateTimeFormats
	if err := json.Unmarshal([]byte(`{"full":"{1} {0}","availableFormats":{"yMMM":"MMM y"},"appendItems":{"Day":"x"}}`), &formats); err != nil {
		t.Fatal(err)
	}
	if av := formats.available(); len(formats) != 2 || formats["full"] != "{1} {0}" || len(av) != 1 || av["yMMM"] != "MMM y" {
		t.Errorf("dateTimeFormats = %v, available = %v", formats, av)
	}
	for _, bad := range []string{`[]`, `{"availableFormats":[1]}`} {
		if err := json.Unmarshal([]byte(bad), &formats); err == nil {
			t.Errorf("dateTimeFormats accepted %s", bad)
		}
	}
	if got := listParts(map[string]string{"start": "a", "middle": "b", "end": "c", "2": "d"}); got != [4]string{"a", "b", "c", "d"} {
		t.Errorf("listParts = %v", got)
	}
	if weekdayConst(1) != "time.Monday" || strs([]string{"a", `b"`}) != `[2]string{"a", "b\""}` {
		t.Errorf("weekdayConst(1) = %s, strs = %s", weekdayConst(1), strs([]string{"a", `b"`}))
	}
}

func TestCheckCompleteNamesTheEmptyField(t *testing.T) {
	full := record{am: "AM", pm: "PM", gmt: "GMT{0}", gmtZero: "GMT", hour: "+HH:mm", numbering: "latn", decimal: ".", group: ",",
		minus: "-", percentSign: "%", nan: "NaN", decimalPattern: "#,##0.###", percentPattern: "#,##0%", currencyPattern: "¤#,##0.00",
		clocks: [4]string{"h:mm:ss a", "h:mm a", "HH:mm:ss", "HH:mm"}}
	for _, f := range full.fields() {
		if entries, ok := f.value.([]string); ok && f.name != "plural" {
			for i := range entries {
				entries[i] = f.name
			}
		}
	}
	if err := full.checkComplete("en"); err != nil {
		t.Fatalf("a record with only its plural conditions empty: %v", err)
	}
	for want, breakIt := range map[string]func(*record){
		"en: CLDR has an empty entry in clocks": func(r *record) { r.clocks[3] = "" },
		"en: CLDR has no am":                    func(r *record) { r.am = "" },
		"en: CLDR has an empty entry in months": func(r *record) { r.months[11] = "" },
	} {
		r := full
		breakIt(&r)
		if err := r.checkComplete("en"); err == nil || err.Error() != want {
			t.Errorf("checkComplete = %v, want %q", err, want)
		}
	}
}

func TestRecordKeysAndCalendarLabels(t *testing.T) {
	full := record{am: "AM", pm: "PM"}
	other := full
	other.pm = "p.m."
	if recordKey(&other) == recordKey(&full) {
		t.Error("two records with different text share a key and would be merged")
	}
	if got := monthLabels(map[string]string{"1": "Jan", "12": "Dec"}); len(got) != 12 || got[0] != "Jan" || got[11] != "Dec" || got[5] != "" {
		t.Errorf("monthLabels = %v", got)
	}
	eras := map[string]map[string]string{"eraAbbr": {"0": "BC", "232": "Meiji", "x": "?"}, "eraNames": {"232": "Meiji era"}, "eraNarrow": {"232": "M"}}
	modern, all := buildEraLabels(eras, true), buildEraLabels(eras, false)
	if len(modern) != 1 || modern[232] != [3]string{"Meiji", "Meiji era", "M"} || len(all) != 2 || all[0][0] != "BC" {
		t.Errorf("era labels: modern=%v all=%v", modern, all)
	}
}
