package i18n

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/text/language"
)

type localeCalendarCase struct {
	tag, calendar, date, first, next string
	day                              int
	full                             []string
}

func TestLocaleCalendarMonthAndDate(t *testing.T) {
	cases := []localeCalendarCase{
		{"th-TH", "buddhist", "2026-03-21", "2026-03-01", "2026-04-01", 21, []string{"มีนาคม", "2569"}},
		{"fa-IR", "persian", "2026-03-21", "2026-03-21", "2026-04-21", 1, []string{"۱۴۰۵ فروردین ۱, شنبه"}},
		{"fa-IR", "persian", "2026-03-20", "2026-02-20", "2026-03-21", 29, []string{"اسفند", "۱۴۰۴"}},
		{"ja-JP-u-ca-japanese", "japanese", "2019-05-01", "2019-05-01", "2019-06-01", 1, []string{"令和元年", "5月"}},
		{"ar-SA-u-ca-islamic-umalqura", "islamic-umalqura", "2026-02-18", "2026-02-18", "2026-03-20", 1, []string{"رمضان", "١٤٤٧"}},
		{"th-TH-u-ca-gregory", "gregory", "2026-03-21", "2026-03-01", "2026-04-01", 21, []string{"มีนาคม", "2026"}},
	}
	for _, tc := range cases {
		t.Run(tc.tag+"/"+tc.date, func(t *testing.T) {
			tc.check(t)
		})
	}
}

func TestCalendarForTagLength(t *testing.T) {
	prefix := "th-TH-x-" + strings.Repeat("abcdefgh-", 6)
	atLimit := prefix + strings.Repeat("a", maxCLDRTag-len(prefix))
	for _, tc := range []struct {
		tag  string
		want Calendar
	}{{atLimit, buddhist}, {atLimit + "b", gregory}} {
		ctx := WithContext(t.Context(), Locale{Tag: tc.tag})
		if got := CalendarFor(ctx); got != tc.want {
			t.Errorf("%d-byte tag uses %s, want %s", len(tc.tag), got, tc.want)
		}
	}
}

func TestNegotiateRetainsCalendarOverride(t *testing.T) {
	catalog := NewMapCatalog()
	catalog.Set("th-TH", "hello", Message{Text: "สวัสดี"})
	catalog.Set("ar", "hello", Message{Text: "مرحبا"})
	tr := NewTranslator(catalog, "en")
	for _, tc := range []struct {
		name, tag, greeting string
		resolver, monday    bool
		calendar            Calendar
	}{
		{"header", "th-TH-u-ca-gregory", "สวัสดี", false, false, gregory},
		{"resolver", "th-TH-u-ca-gregory", "สวัสดี", true, false, gregory},
		{"default", "th-TH", "สวัสดี", false, false, buddhist},
		{"weekday", "th-TH-u-fw-mon-ca-gregory", "สวัสดี", false, true, gregory},
		{"umm-al-qura", "ar-SA-u-ca-islamic-umalqura", "مرحبا", false, false, ummAlQura},
		{"civil", "ar-SA-u-ca-islamic-civil", "مرحبا", true, false, hijriCivil},
		{"tabular", "ar-SA-u-ca-islamic-tbla", "مرحبا", false, false, hijriTabular},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			var opts []NegotiateOption
			if tc.resolver {
				opts = append(opts, WithLocaleResolver(LocaleResolver{Resolve: func(*http.Request) (string, bool) {
					return tc.tag, true
				}}))
			} else {
				r.Header.Set("Accept-Language", tc.tag)
			}
			ctx := WithContext(t.Context(), Negotiate(tr, r, opts...))
			if got := CalendarFor(ctx); got != tc.calendar {
				t.Errorf("calendar = %s, want %s", got, tc.calendar)
			}
			if tc.monday && FirstWeekday(ctx) != time.Monday {
				t.Error("the negotiated calendar override lost the Monday week start")
			}
			if got := tr.T(ctx, "hello"); got != tc.greeting {
				t.Errorf("translation = %q, want %q", got, tc.greeting)
			}
		})
	}
}

func TestRetainCalendarTagLength(t *testing.T) {
	atLimit := "th-th-x-" + strings.Repeat("abcdefgh-", 4) + "abcdefg"
	want := strings.Replace(atLimit, "-x-", "-u-ca-gregory-x-", 1)
	if len(want) != maxCLDRTag {
		t.Fatalf("fixture makes a %d-byte tag, want %d", len(want), maxCLDRTag)
	}
	for _, tc := range []struct{ matched, want string }{{atLimit, want}, {atLimit + "c", atLimit + "c"}} {
		if got := retainCalendar(tc.matched, language.Make("th-TH-u-ca-gregory"), nil); got != tc.want {
			t.Errorf("retainCalendar(%q) = %q, want %q", tc.matched, got, tc.want)
		}
	}
}

func TestNegotiateRetainsRegionalCalendar(t *testing.T) {
	catalog := NewMapCatalog()
	catalog.Set("en", "hello", Message{Text: "hello"})
	catalog.Set("th", "hello", Message{Text: "สวัสดี"})
	tr := NewTranslator(catalog, "en")
	for _, tc := range []struct {
		name, tag, greeting string
		resolver            bool
		calendar            Calendar
	}{
		{"english-in-thailand", "en-TH", "hello", false, buddhist},
		{"resolver-in-thailand", "en-TH", "hello", true, buddhist},
		{"thai-in-thailand", "th-TH", "สวัสดี", false, buddhist},
		{"thai-with-gregorian-override", "th-TH-u-ca-gregory", "สวัสดี", false, gregory},
		{"thai-in-us", "th-US", "สวัสดี", false, gregory},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			var opts []NegotiateOption
			if tc.resolver {
				opts = append(opts, WithLocaleResolver(LocaleResolver{Resolve: func(*http.Request) (string, bool) {
					return tc.tag, true
				}}))
			} else {
				r.Header.Set("Accept-Language", tc.tag)
			}
			ctx := WithContext(t.Context(), Negotiate(tr, r, opts...))
			if got := CalendarFor(ctx); got != tc.calendar {
				t.Errorf("calendar = %s, want %s", got, tc.calendar)
			}
			if got := tr.T(ctx, "hello"); got != tc.greeting {
				t.Errorf("translation = %q, want %q", got, tc.greeting)
			}
		})
	}
}

func TestNegotiatedRegionalCalendarKeepsCatalogMatch(t *testing.T) {
	catalog := NewMapCatalog()
	catalog.Set("en", "hello", Message{Text: "base"})
	catalog.Set("en-u-ca-buddhist", "hello", Message{Text: "calendar-specific"})
	catalog.Set("en-TH-u-fw-mon", "hello", Message{Text: "refused"})
	catalog.Set("iw", "hello", Message{Text: "legacy"})
	tr := NewTranslator(catalog, "en")
	for _, tc := range []struct{ header, greeting string }{
		{"en-TH", "base"},
		{"en-TH-u-fw-mon-nu-thai, en-TH-u-fw-mon;q=0", "base"},
		{"iw-IR", "legacy"},
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Accept-Language", tc.header)
		ctx := WithContext(t.Context(), Negotiate(tr, r))
		if got := tr.T(ctx, "hello"); got != tc.greeting {
			t.Errorf("header %q: translation = %q, want %q", tc.header, got, tc.greeting)
		}
	}
}

func TestNegotiateRetainsLocaleCalendarWithCatalogFallback(t *testing.T) {
	catalog := NewMapCatalog()
	catalog.Set("en", "hello", Message{Text: "hello"})
	catalog.Set("he", "hello", Message{Text: "שלום"})
	catalog.Set("en-TH-u-fw-mon", "hello", Message{Text: "refused"})
	tr := NewTranslator(catalog, "en")
	for _, tc := range []struct {
		name, header, catalog, lang string
		calendar                    Calendar
	}{
		{"lower-preference-catalog", "th-TH,th;q=0.9,en;q=0.8", "en", "en-u-ca-buddhist", buddhist},
		{"fallback-catalog", "th-TH", "en", "en-u-ca-buddhist", buddhist},
		{"legacy-language", "iw-IR", "he", "he-u-ca-persian", persian},
		{"private-use", "en-TH-x-foo", "en", "en-u-ca-buddhist", buddhist},
		{"region-override", "en-TH-u-rg-uszzzz", "en", "en", gregory},
		{"calendar-before-region", "en-TH-u-ca-buddhist-rg-uszzzz", "en", "en-u-ca-buddhist-rg-uszzzz", buddhist},
		{"explicit-catalog-preference", "th-TH, en-u-ca-gregory;q=0.8", "en", "en-u-ca-gregory", gregory},
		{"explicit-highest-preference", "th-TH-u-ca-gregory, en-u-ca-buddhist;q=0.8", "en", "en-u-ca-gregory", gregory},
		{"refused-catalog", "en-TH-u-fw-mon-nu-thai, en-TH-u-fw-mon;q=0", "en", "en-u-ca-buddhist-fw-mon-nu-thai", buddhist},
		{"refused-highest-preference", "th-TH, th-TH;q=0, en;q=0.8", "en", "en", gregory},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.Header.Set("Accept-Language", tc.header)
			ctx := WithTranslator(WithContext(t.Context(), Negotiate(tr, r)), tr)
			if got := CalendarFor(ctx); got != tc.calendar {
				t.Errorf("calendar = %s, want %s", got, tc.calendar)
			}
			if got := CatalogLocale(ctx); got != tc.catalog {
				t.Errorf("catalog = %q, want %q", got, tc.catalog)
			}
			if got := DocLang(ctx); got != tc.lang {
				t.Errorf("document language = %q, want %q", got, tc.lang)
			}
		})
	}
}

func TestDateTimeUsesCalendarJoin(t *testing.T) {
	stamp := time.Date(2026, time.February, 18, 14, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ tag, separator string }{
		{"ar-SA-u-ca-islamic-umalqura", ", "},
		{"ar-SA-u-ca-gregory", "، "},
	} {
		ctx := WithContext(t.Context(), Locale{Tag: tc.tag})
		want := Date(ctx, stamp, DateShort) + tc.separator + Time(ctx, stamp, TimeShort)
		if got := DateTime(ctx, stamp, DateShort, TimeShort); got != want {
			t.Errorf("%s: DateTime = %q, want %q", tc.tag, got, want)
		}
	}
}

func TestCalendarYearMonthLongUsesWideMonth(t *testing.T) {
	stamp := time.Date(2026, time.March, 21, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ tag, month string }{
		{"ru-u-ca-buddhist", "март"},
		{"eu-u-ca-persian", "Farvardin"},
	} {
		ctx := WithContext(t.Context(), Locale{Tag: tc.tag})
		if got := Date(ctx, stamp, DateYearMonthLong); !strings.Contains(got, tc.month) {
			t.Errorf("%s: DateYearMonthLong = %q, want %q", tc.tag, got, tc.month)
		}
	}
}

func (tc localeCalendarCase) check(t *testing.T) {
	t.Helper()
	ctx := WithContext(t.Context(), Locale{Tag: tc.tag})
	date, err := time.Parse(time.DateOnly, tc.date)
	if err != nil {
		t.Fatal(err)
	}
	c := CalendarFor(ctx)
	if string(c) != tc.calendar || c.Day(date) != tc.day {
		t.Fatalf("calendar and day = %s %d, want %s %d", c, c.Day(date), tc.calendar, tc.day)
	}
	if first, next := c.MonthStart(date).Format(time.DateOnly), c.AddMonths(date, 1).Format(time.DateOnly); first != tc.first || next != tc.next {
		t.Fatalf("month bounds %s to %s, want %s to %s", first, next, tc.first, tc.next)
	}
	for _, want := range tc.full {
		if got := Date(ctx, date, DateFull); !strings.Contains(got, want) {
			t.Errorf("date %q is missing %q", got, want)
		}
	}
}
