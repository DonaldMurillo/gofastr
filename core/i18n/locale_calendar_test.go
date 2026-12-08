package i18n

import (
	"strings"
	"testing"
	"time"
)

type localeCalendarCase struct {
	tag, calendar, date, first, next string
	day                              int
	full                             []string
}

func TestLocaleCalendarMonthAndDate(t *testing.T) {
	cases := []localeCalendarCase{
		{"th-TH", "buddhist", "2026-03-21", "2026-03-01", "2026-04-01", 21, []string{"มีนาคม", "2569"}},
		{"fa-IR", "persian", "2026-03-21", "2026-03-21", "2026-04-21", 1, []string{"فروردین", "۱۴۰۵", "۱"}},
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
