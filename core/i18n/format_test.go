package i18n

import (
	"context"
	"math"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func inLocale(tag string) context.Context {
	return WithContext(context.Background(), Locale{Tag: tag})
}

func inHourCycle(tag string, h HourCycle) context.Context {
	return WithHourCycle(inLocale(tag), h)
}

type cents int64

var sample = time.Date(2026, 3, 5, 14, 5, 9, 123_000_000, time.FixedZone("CET", 3600))

func assertPairs(t *testing.T, pairs [][2]string) {
	t.Helper()
	for _, p := range pairs {
		if p[0] != p[1] {
			t.Errorf("got %q want %q", p[0], p[1])
		}
	}
}

func TestNumberPerLocale(t *testing.T) {
	for _, tc := range []struct {
		tag  string
		v    float64
		want string
	}{
		{"en", 1234567.891, "1,234,567.891"}, {"", 1234567.891, "1,234,567.891"},
		{"fr", 1234567.891, "1 234 567,891"}, {"de", 1234567.891, "1.234.567,891"},
		{"de-CH", 1234567.891, "1’234’567.891"}, {"en-IN", 1234567.891, "12,34,567.891"},
		{"es", 1234, "1234"}, {"es", 12345, "12.345"}, {"ar", -42, "‎-42"},
		{"ar-EG", 1234.5, "١٬٢٣٤٫٥"}, {"fa", -42, "‎−۴۲"}, {"en", 0.1 + 0.2, "0.3"}, {"en", -0.0001, "0"},
	} {
		if got := Number(inLocale(tc.tag), tc.v); got != tc.want {
			t.Errorf("%s %v: got %q want %q", tc.tag, tc.v, got, tc.want)
		}
	}
}

func TestNumberIntegerKinds(t *testing.T) {
	ctx := inLocale("en")
	assertPairs(t, [][2]string{
		{Number(ctx, 1234), "1,234"}, {Number(ctx, int8(-128)), "-128"},
		{Number(ctx, uint64(math.MaxUint64)), "18,446,744,073,709,551,615"},
		{Number(ctx, int64(math.MinInt64)), "-9,223,372,036,854,775,808"},
		{Number(ctx, cents(150000)), "150,000"}, {Number(ctx, float32(0.1)), "0.1"},
	})
}

func TestNumberFractionOptions(t *testing.T) {
	ctx := inLocale("en")
	assertPairs(t, [][2]string{
		{Number(ctx, 2.5, MaxFraction(0)), "2"}, {Number(ctx, 3.14159, MaxFraction(2)), "3.14"},
		{Number(ctx, 7, MinFraction(2)), "7.00"}, {Number(ctx, 1.23456, MinFraction(5)), "1.23456"},
		{Number(ctx, 1.5, MinFraction(2), MaxFraction(1)), "1.50"}, {Number(ctx, 1.5, MaxFraction(-3)), "2"},
		{Number(ctx, 1, MinFraction(99)), "1.00000000000000000000"},
	})
}

func TestDecimalExact(t *testing.T) {
	for _, tc := range []struct {
		ctx  context.Context
		s    string
		opts []NumberOption
		want string
	}{
		{inLocale("en"), "12345678901234567.89", []NumberOption{MinFraction(2), MaxFraction(2)}, "12,345,678,901,234,567.89"},
		{inLocale("fr"), "-1234.5", []NumberOption{MinFraction(2)}, "-1 234,50"},
		{inLocale("en"), "0.125", []NumberOption{MaxFraction(2)}, "0.13"},
		{inLocale("en"), "-0.125", []NumberOption{MaxFraction(2)}, "-0.13"},
		{inLocale("en"), "+.5", nil, "0.5"}, {inLocale("ar-EG"), "42", nil, "٤٢"},
	} {
		if got, ok := Decimal(tc.ctx, tc.s, tc.opts...); !ok || got != tc.want {
			t.Errorf("%q: got %q, %v want %q", tc.s, got, ok, tc.want)
		}
	}
	for _, bad := range []string{"", "-", ".", "1e9", "1/3", "12a", " 1", "--1", strings.Repeat("9", 600)} {
		if got, ok := Decimal(inLocale("en"), bad); ok {
			t.Errorf("%q: accepted as %q", bad, got)
		}
	}
}

func TestDirFromScript(t *testing.T) {
	for tag, want := range map[string]string{
		"ar": "rtl", "ar-EG": "rtl", "he": "rtl", "fa": "rtl", "ur": "rtl", "dv": "rtl",
		"az-Arab": "rtl", "en": "ltr", "fr-CA": "ltr", "sr-Latn": "ltr", "ja": "ltr", "": "ltr", "not a tag!": "ltr",
	} {
		if got := Dir(tag); got != want {
			t.Errorf("Dir(%q) = %q, want %q", tag, got, want)
		}
	}
}

func TestNumberNonFinite(t *testing.T) {
	ctx := inLocale("en")
	assertPairs(t, [][2]string{
		{Number(ctx, math.NaN()), "NaN"}, {Number(ctx, math.Inf(1)), "∞"}, {Number(ctx, math.Inf(-1)), "-∞"},
		{Currency(ctx, math.Inf(1), "USD"), "$∞"}, {Currency(ctx, math.Inf(-1), "USD"), "-$∞"},
		{Percent(ctx, math.Inf(1)), "∞%"}, {Percent(inLocale("fr"), math.NaN()), "NaN %"},
	})
}

func TestNumberNoGrouping(t *testing.T) {
	assertPairs(t, [][2]string{
		{Number(inLocale("en"), 2026, NoGrouping()), "2026"},
		{Number(inLocale("ar-EG"), 2026, NoGrouping()), "٢٠٢٦"},
		{Number(inLocale("en"), 1234.5, NoGrouping()), "1234.5"},
		{Number(inLocale("en"), 2026), "2,026"},
	})
}

func TestPercent(t *testing.T) {
	assertPairs(t, [][2]string{
		{Percent(inLocale("en"), 0.256), "26%"}, {Percent(inLocale("en"), 0.07), "7%"},
		{Percent(inLocale("en"), 1), "100%"}, {Percent(inLocale("en"), 0.12345, MaxFraction(1)), "12.3%"},
		{Percent(inLocale("fr"), 0.256), "26 %"}, {Percent(inLocale("en"), -0.5), "-50%"},
	})
}

func TestCurrency(t *testing.T) {
	assertPairs(t, [][2]string{
		{Currency(inLocale("en"), 1234.5, "EUR"), "€1,234.50"}, {Currency(inLocale("en"), -1234.5, "USD"), "-$1,234.50"},
		{Currency(inLocale("fr"), 1234.5, "EUR"), "1 234,50 €"}, {Currency(inLocale("en"), 1234.4, "JPY"), "¥1,234"},
		{Currency(inLocale("en"), 1234, "CHF"), "CHF 1,234.00"}, {Currency(inLocale("de-CH"), -1234.5, "USD"), "$-1’234.50"},
		{Currency(inLocale("nl"), 5, "EUR"), "€ 5,00"}, {Currency(inLocale("en"), 5, "nope"), "5.00"}, {Currency(inLocale("en"), 5, "eur"), "€5.00"},
	})
}

func TestUnknownCurrencyOmitsAffixSpacing(t *testing.T) {
	if got := Currency(inLocale("fr"), 12, "invalid"); got != "12,00" {
		t.Fatalf("unknown currency = %q", got)
	}
}

func TestDateStyles(t *testing.T) {
	for _, tc := range []struct {
		tag   string
		style DateStyle
		want  string
	}{
		{"en", DateShort, "3/5/26"}, {"en", DateMedium, "Mar 5, 2026"}, {"en", DateLong, "March 5, 2026"},
		{"en", DateFull, "Thursday, March 5, 2026"}, {"en", DateYearMonth, "Mar 2026"}, {"en", DateMonthDay, "Mar 5"},
		{"en", DateWeekdayMonthDay, "Thu, Mar 5"}, {"en", DateStyle(99), "Mar 5, 2026"},
		{"fr", DateFull, "jeudi 5 mars 2026"}, {"de", DateShort, "05.03.26"}, {"ja", DateFull, "2026年3月5日木曜日"},
		{"ar-EG", DateMedium, "٠٥‏/٠٣‏/٢٠٢٦"}, {"zh-TW", DateFull, "2026年3月5日 星期四"}, {"sr-Latn", DateFull, "četvrtak, 5. mart 2026."},
	} {
		if got := Date(inLocale(tc.tag), sample, tc.style); got != tc.want {
			t.Errorf("%s %d: got %q want %q", tc.tag, tc.style, got, tc.want)
		}
	}
}

func TestDateYearMonthLong(t *testing.T) {
	for _, tc := range []struct{ tag, want string }{
		{"en", "March 2026"}, {"fr", "mars 2026"}, {"ja", "2026年3月"}, {"ru", "март 2026\u202fг."},
		{"es", "marzo de 2026"}, {"el", "Μάρτιος 2026"}, {"ka", "მარტი, 2026"}, {"bg", "март 2026\u202fг."},
	} {
		if got := Date(inLocale(tc.tag), sample, DateYearMonthLong); got != tc.want {
			t.Errorf("%s: got %q want %q", tc.tag, got, tc.want)
		}
	}
}

func TestWeekdayNames(t *testing.T) {
	for _, tc := range []struct {
		tag        string
		d          time.Weekday
		name, abbr string
	}{
		{"en", time.Thursday, "Thursday", "Thu"}, {"fr", time.Thursday, "jeudi", "jeu."},
		{"en", time.Weekday(7), "Sunday", "Sun"}, {"en", time.Weekday(-1), "Saturday", "Sat"},
	} {
		ctx := inLocale(tc.tag)
		if got := WeekdayName(ctx, tc.d); got != tc.name {
			t.Errorf("%s %d name: got %q want %q", tc.tag, tc.d, got, tc.name)
		}
		if got := WeekdayAbbr(ctx, tc.d); got != tc.abbr {
			t.Errorf("%s %d abbr: got %q want %q", tc.tag, tc.d, got, tc.abbr)
		}
	}
}

func TestFirstWeekday(t *testing.T) {
	for _, tc := range []struct {
		tag  string
		want time.Weekday
	}{
		{"", time.Sunday}, {"en", time.Sunday}, {"en-US", time.Sunday}, {"en-GB", time.Monday},
		{"fr", time.Monday}, {"es", time.Monday}, {"es-MX", time.Sunday}, {"ar", time.Saturday},
		{"ar-MA", time.Monday}, {"dv", time.Friday}, {"ja", time.Sunday}, {"not a tag", time.Sunday},
		{"en-GB-u-fw-sun", time.Sunday}, {"en-US-u-fw-mon", time.Monday}, {"fr-u-fw-xyz", time.Monday},
	} {
		if got := FirstWeekday(inLocale(tc.tag)); got != tc.want {
			t.Errorf("%q: got %v want %v", tc.tag, got, tc.want)
		}
	}
	if got := FirstWeekday(context.Background()); got != time.Sunday {
		t.Errorf("no locale: got %v want Sunday", got)
	}
}

func TestTimeAndZones(t *testing.T) {
	ist, utc := sample.In(time.FixedZone("+0530", 5*3600+30*60)), sample.UTC()
	assertPairs(t, [][2]string{
		{Time(inLocale("en"), sample, TimeShort), "2:05 PM"},
		{Time(inLocale("en"), sample, TimeLong), "2:05:09 PM CET"},
		{Time(inLocale("en"), sample, TimeFull), "2:05:09 PM GMT+01:00"},
		{Time(inLocale("fr"), sample, TimeLong), "14:05:09 UTC+1"},
		{Time(inLocale("fr"), ist, TimeLong), "18:35:09 UTC+5:30"},
		{Time(inLocale("en"), ist, TimeLong), "6:35:09 PM GMT+5:30"},
		{Time(inLocale("fr"), utc, TimeLong), "13:05:09 UTC"},
		{Time(inLocale("da"), sample, TimeShort), "14.05"},
		{Time(inLocale("en"), sample.In(time.FixedZone("", -3*3600)), TimeFull), "10:05:09 AM GMT-03:00"},
	})
}

func TestDateTimeJoin(t *testing.T) {
	assertPairs(t, [][2]string{
		{DateTime(inLocale("en"), sample, DateMedium, TimeShort), "Mar 5, 2026, 2:05 PM"},
		{DateTime(inLocale("fr"), sample, DateMedium, TimeShort), "5 mars 2026, 14:05"},
		{DateTime(inLocale("nn"), sample, DateLong, TimeShort), "5. mars 2026 kl. 14:05"},
	})
}

func TestDatePatternFields(t *testing.T) {
	m, bc := resolveCLDR("en"), time.Date(-43, 3, 15, 0, 7, 0, 0, time.UTC)
	for _, tc := range []struct {
		pattern string
		t       time.Time
		want    string
	}{
		{"G y", bc, "BC 44"}, {"G yy", sample, "AD 26"}, {"HH:mm:ss.SSS", sample, "14:05:09.123"},
		{"K k h", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), "0 24 12"}, {"D Q w", sample, "64 1 10"},
		{"'o''clock' ''", sample, "o'clock '"}, {"X", sample.UTC(), "Z"}, {"x", sample, "+01:00"},
		{"OOOO", sample, "GMT+01:00"}, {"LLLL ccc", sample, "March Thu"}, {"J", sample, "J"},
	} {
		if got := m.formatDate(tc.pattern, tc.t); got != tc.want {
			t.Errorf("%q: got %q want %q", tc.pattern, got, tc.want)
		}
	}
}

func TestFlexibleDayPeriod(t *testing.T) {
	ctx := inLocale("zh-Hant")
	for _, tc := range []struct {
		h, m int
		want string
	}{{0, 0, "午夜"}, {3, 0, "凌晨"}, {6, 30, "清晨"}, {9, 15, "上午"}, {12, 30, "中午"}, {15, 4, "下午"}, {21, 0, "晚上"}} {
		at := time.Date(2026, 3, 5, tc.h, tc.m, 0, 0, time.UTC)
		if got := Time(ctx, at, TimeShort); !strings.HasPrefix(got, tc.want) {
			t.Errorf("%02d:%02d: got %q, want prefix %q", tc.h, tc.m, got, tc.want)
		}
	}
}

func TestList(t *testing.T) {
	en, fr, ja := inLocale("en"), inLocale("fr"), inLocale("ja")
	assertPairs(t, [][2]string{
		{List(en, nil), ""}, {List(en, []string{"a"}), "a"}, {List(en, []string{"a", "b"}), "a and b"},
		{List(en, []string{"a", "b", "c"}), "a, b, and c"}, {List(en, []string{"a", "b", "c", "d"}), "a, b, c, and d"},
		{ListOr(en, []string{"a", "b", "c"}), "a, b, or c"}, {List(fr, []string{"a", "b", "c"}), "a, b et c"},
		{List(ja, []string{"a", "b", "c"}), "a、b、c"}, {List(en, []string{"{1}", "{0}"}), "{1} and {0}"},
	})
}

func TestMatchCLDR(t *testing.T) {
	for _, tc := range []struct{ tag, want string }{
		{"ar", "ar"}, {"ar-EG", "ar-eg"}, {"zh-TW", "zh-hant"}, {"zh-Hant", "zh-hant"}, {"zh", "zh-hans"},
		{"sr-Latn", "sr-latn"}, {"sr", "sr-cyrl"}, {"pt-PT", "pt-pt"}, {"pt-BR", "pt"}, {"en-US", "en"},
		{"EN-gb", "en-gb"}, {"fr-XX", "fr"}, {"tlh", "en"}, {"!!", "en"}, {"", "en"}, {"en-" + string(make([]byte, 100)), "en"},
	} {
		if got := matchCLDR(tc.tag).id; got != tc.want {
			t.Errorf("%q: got %q want %q", tc.tag, got, tc.want)
		}
	}
}

func TestNumberingSystemsKnown(t *testing.T) {
	tbl := loadCLDRTables()
	for id, i := range tbl.localeIndex {
		if _, ok := zeroDigits[tbl.locales[i].numbering]; !ok {
			t.Errorf("%s: numbering system %q has no zero digit", id, tbl.locales[i].numbering)
		}
	}
}

func clearCLDRCaches() {
	cldrCache.Clear()
	cldrCacheSize.Store(0)
	scriptCache.Clear()
	scriptCacheSize.Store(0)
}

func checkCLDRCacheRound(t *testing.T, round int) {
	t.Helper()
	clearCLDRCaches()
	for i := range cldrCacheMax - 1 {
		cldrCache.Store("en-x-"+strconv.Itoa(i), cldrMatch{})
		scriptCache.Store("en-x-"+strconv.Itoa(i), scriptStep{})
	}
	cldrCacheSize.Store(cldrCacheMax - 1)
	scriptCacheSize.Store(cldrCacheMax - 1)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for g := range 16 {
		wg.Go(func() {
			<-start
			tag := "en-x-r" + strconv.Itoa(round) + "g" + strconv.Itoa(g)
			resolveCLDR(tag)
			scriptFallback(tag, "en")
		})
	}
	close(start)
	wg.Wait()
	for name, m := range map[string]*sync.Map{"resolution": &cldrCache, "script": &scriptCache} {
		n := 0
		m.Range(func(any, any) bool { n++; return true })
		if n > cldrCacheMax {
			t.Fatalf("round %d: %s cache=%d cap=%d", round, name, n, cldrCacheMax)
		}
	}
}

func TestCLDRCacheBounded(t *testing.T) {
	for i := range cldrCacheMax + 50 {
		resolveCLDR("en-x-" + strconv.Itoa(i))
	}
	if n := cldrCacheSize.Load(); n > cldrCacheMax {
		t.Fatalf("cache holds %d tags, cap %d", n, cldrCacheMax)
	}
	t.Cleanup(clearCLDRCaches)
	for round := range 200 {
		checkCLDRCacheRound(t, round)
	}
}

func TestPhraseParamsFormatNumbers(t *testing.T) {
	type itemCount uint64
	type weight float32
	cat := NewMapCatalog()
	cat.Set("fr", "test.phrase.too_long", Message{Text: "{{max}} caractères au plus"})
	cat.Set("fr", "test.format.items", Message{Plural: map[string]string{"one": "{{count}} élément", "other": "{{count}} éléments"}})
	tr := NewTranslator(cat, "en")
	fr, de := WithTranslator(inLocale("fr"), tr), WithTranslator(inLocale("de"), tr)
	assertPairs(t, [][2]string{
		{testPhrase.Text(fr, map[string]any{"max": 12345}), "12 345 caractères au plus"},
		{testPhrase.Text(de, map[string]any{"max": 12345}), "must be at most 12,345 characters"},
		{testPhrase.Text(fr, map[string]any{"max": 2.5}), "2,5 caractères au plus"},
		{testPhrase.Text(fr, map[string]any{"max": "12345"}), "12345 caractères au plus"},
		{testPhrase.Text(fr, map[string]any{"max": time.Second}), "1s caractères au plus"},
		{tr.T(fr, "test.format.items", map[string]any{"count": 1500}), "1 500 éléments"},
		{tr.T(fr, "test.format.items", map[string]any{"count": 1}), "1 élément"},
		{tr.T(fr, "test.format.items", map[string]any{"count": itemCount(1)}), "1 élément"},
		{tr.T(fr, "test.format.items", map[string]any{"count": itemCount(1500)}), "1 500 éléments"},
		{tr.T(fr, "test.format.items", map[string]any{"count": weight(1.5)}), "1,5 élément"},
		{tr.T(fr, "test.format.items", map[string]any{"count": time.Nanosecond}), "1ns éléments"},
		{testPhrase.Format(map[string]any{"max": 12345}), "must be at most 12345 characters"},
		{FillContext(inLocale("fr"), "{{a}}/{{b}}", map[string]any{"a": 1234, "b": cents(5)}), "1 234/5"},
		{Fill("{{a}}", map[string]any{"a": 1234}), "1234"},
	})
}

func TestHourCycle(t *testing.T) {
	at := inHourCycle
	assertPairs(t, [][2]string{
		{Time(at("en", Hour24), sample, TimeShort), "14:05"},
		{Time(at("en", Hour24), sample, TimeLong), "14:05:09 CET"},
		{Time(at("en", Hour24), sample, TimeFull), "14:05:09 GMT+01:00"},
		{DateTime(at("en", Hour24), sample, DateMedium, TimeShort), "Mar 5, 2026, 14:05"},
		{Time(at("en", Hour12), sample, TimeShort), Time(inLocale("en"), sample, TimeShort)},
		{Time(at("en", HourLocale), sample, TimeShort), Time(inLocale("en"), sample, TimeShort)},
		{Time(at("en", HourCycle(9)), sample, TimeShort), Time(inLocale("en"), sample, TimeShort)},
		{Time(at("de", Hour12), sample, TimeShort), "2:05\u202fPM"},
		{Time(at("de", Hour24), sample, TimeMedium), "14:05:09"},
		{Time(at("ca", Hour24), sample, TimeFull), Time(inLocale("ca"), sample, TimeFull)},
		{Time(at("ko", Hour24), sample, TimeLong), "14시 5분 9초 GMT+1"},
		{Time(at("fr-CM", Hour12), sample, TimeShort), "2:05\u202fsoir"},
		{Time(at("fr-CM", Hour12), sample, TimeMedium), "2:05:09\u202fsoir"},
		{Time(at("bg", Hour12), sample, TimeMedium), "2:05:09 ч. pm"},
		{Time(at("bg", Hour12), sample, TimeLong), "2:05:09 ч. pm Гринуич+1"},
		{Time(at("bg", Hour12), sample, TimeFull), "2:05:09 ч. pm Гринуич+01:00"},
		{ZoneName(inLocale("en"), sample.UTC()), "UTC"},
	})
}

func checkLocaleHourCycles(t *testing.T, id string, m cldrMatch) {
	t.Helper()
	for _, h := range []HourCycle{Hour12, Hour24} {
		for _, s := range []TimeStyle{TimeShort, TimeMedium, TimeLong, TimeFull} {
			if p := m.timePattern(inHourCycle("en", h), s); !onClock(p, h) || twiceQuoted(p) {
				t.Errorf("%s: clock %d style %d is %q", id, h, s, p)
			}
		}
	}
}

func TestHourCycleInEveryLocale(t *testing.T) {
	tables := loadCLDRTables()
	for id, i := range tables.localeIndex {
		if _, ok := tables.clockIndex[id]; !ok {
			t.Errorf("%s has no clock patterns", id)
		}
		checkLocaleHourCycles(t, id, cldrMatch{loc: &tables.locales[i], id: id})
	}
}

func onClock(p string, h HourCycle) bool {
	fields := ""
	for i, part := range strings.Split(p, "'") {
		if i%2 == 0 {
			fields += part
		}
	}
	return strings.Contains(fields, "H") == (h == Hour24) && strings.ContainsAny(fields, "abB") == (h == Hour12) &&
		!strings.Contains(p, "Hh") && !strings.Contains(p, "HHH")
}

func twiceQuoted(p string) bool {
	parts := strings.Split(p, "'")
	for i := 1; i < len(parts); i += 2 {
		for j := i + 2; j < len(parts); j += 2 {
			if parts[i] == parts[j] {
				return true
			}
		}
	}
	return false
}

func TestTimeWithoutContext(t *testing.T) {
	//lint:ignore SA1012 a nil ctx has always meant the default locale
	if got := Time(nil, sample, TimeShort); got != Time(context.Background(), sample, TimeShort) {
		t.Errorf("Time without a ctx = %q", got)
	}
}
