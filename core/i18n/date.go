package i18n

import (
	"context"
	"strconv"
	"strings"
	"time"
)

// DateStyle picks a date format; the zero value is DateMedium.
type DateStyle int

const (
	// DateMedium is "Mar 5, 2026" in English.
	DateMedium DateStyle = iota
	// DateShort is "3/5/26" in English.
	DateShort
	// DateLong is "March 5, 2026" in English.
	DateLong
	// DateFull is "Thursday, March 5, 2026" in English.
	DateFull
	// DateYearMonth is "Mar 2026" in English.
	DateYearMonth
	// DateMonthDay is "Mar 5" in English.
	DateMonthDay
	// DateWeekdayMonthDay is "Thu, Mar 5" in English.
	DateWeekdayMonthDay
	// DateYearMonthLong is "March 2026" in English.
	DateYearMonthLong
)

// TimeStyle picks a time format; the zero value is TimeShort.
type TimeStyle int

const (
	// TimeShort is "2:05 PM" in English.
	TimeShort TimeStyle = iota
	// TimeMedium adds seconds.
	TimeMedium
	// TimeLong adds the zone.
	TimeLong
	// TimeFull adds the zone as an offset.
	TimeFull
)

// HourCycle picks the 12-hour or the 24-hour clock; the zero value is the
// locale's own.
type HourCycle int

const (
	// HourLocale follows the locale: "2:05 PM" in English, "14:05" in German.
	HourLocale HourCycle = iota
	// Hour12 is "2:05 PM" in English.
	Hour12
	// Hour24 is "14:05" in English.
	Hour24
)

type hourCycleKey struct{}

// WithHourCycle makes Time and DateTime write h's clock under ctx.
func WithHourCycle(ctx context.Context, h HourCycle) context.Context {
	return context.WithValue(ctx, hourCycleKey{}, h)
}

// HourCycleFor is the clock ctx asks for.
func HourCycleFor(ctx context.Context) HourCycle {
	if ctx == nil {
		return HourLocale
	}
	if h, _ := ctx.Value(hourCycleKey{}).(HourCycle); h == Hour12 || h == Hour24 {
		return h
	}
	return HourLocale
}

func (s DateStyle) lengthIndex() int {
	switch s {
	case DateFull:
		return 0
	case DateLong:
		return 1
	case DateShort:
		return 3
	}
	return 2
}

func (s TimeStyle) lengthIndex() int {
	switch s {
	case TimeFull:
		return 0
	case TimeLong:
		return 1
	case TimeMedium:
		return 2
	}
	return 3
}

func (l *cldrLocale) datePattern(s DateStyle) string {
	return datePattern(s, &l.date, &l.skeletons)
}

func datePattern(s DateStyle, dates, skeletons *[4]string) string {
	switch s {
	case DateYearMonth:
		return skeletons[0]
	case DateMonthDay:
		return skeletons[1]
	case DateWeekdayMonthDay:
		return skeletons[2]
	case DateYearMonthLong:
		return skeletons[3]
	}
	return dates[s.lengthIndex()]
}

// Date writes t's date in ctx's locale and t's own zone.
func Date(ctx context.Context, t time.Time, style DateStyle) string {
	m := cldrFor(ctx)
	d, _ := m.calendarDate(CalendarFor(ctx), style, t)
	return d
}

// Time writes t's time of day in ctx's locale and t's zone.
func Time(ctx context.Context, t time.Time, style TimeStyle) string {
	m := cldrFor(ctx)
	return m.formatDate(m.timePattern(ctx, style), t)
}

// ZoneName is the short name of t's zone in ctx's locale, as TimeLong ends:
// "UTC" or "EST" in English, "GMT-5" where the locale has no name for it.
func ZoneName(ctx context.Context, t time.Time) string {
	return cldrFor(ctx).shortZone(t)
}

func (m cldrMatch) timePattern(ctx context.Context, style TimeStyle) string {
	p := m.loc.time[style.lengthIndex()]
	want := HourCycleFor(ctx)
	// Patterns quote a literal 'h' or 'kl', so only H tells a 24-hour one.
	if want == HourLocale || !strings.Contains(p, "H") == (want == Hour12) {
		return p
	}
	tables := loadCLDRTables()
	all := &tables.clocks[tables.clockIndex[m.id]]
	clocks := all[:2]
	if want == Hour24 {
		clocks = all[2:]
	}
	if style == TimeShort {
		return clocks[1]
	}
	// "H:mm:ss" is also inside "HH:mm:ss", where it is not the whole clock.
	own := m.loc.time[TimeMedium.lengthIndex()]
	if i := strings.Index(p, own); i == 0 || i > 0 && p[i-1] != own[0] {
		return p[:i] + clocks[0] + dropUnit(p[i+len(own):], clocks[0])
	}
	if style == TimeFull {
		return clocks[0] + " zzzz"
	}
	return clocks[0] + " z"
}

// dropUnit is rest without the quoted unit it starts with, when clock already
// writes that unit: Bulgarian's "H:mm:ss 'ч'. z" on "h:mm:ss 'ч'. a".
func dropUnit(rest, clock string) string {
	unit, _, _ := strings.Cut(rest, "z")
	if u := strings.TrimSpace(unit); u != "" && strings.Contains(clock, u) {
		return " " + rest[len(unit):]
	}
	return rest
}

// DateTime writes t's date and time joined the locale's way.
func DateTime(ctx context.Context, t time.Time, date DateStyle, tm TimeStyle) string {
	m := cldrFor(ctx)
	d, join := m.calendarDate(CalendarFor(ctx), date, t)
	c := m.formatDate(m.timePattern(ctx, tm), t)
	return joinPattern(join, c, d, true)
}

func joinPattern(p, a0, a1 string, quoted bool) string {
	var b strings.Builder
	for i := 0; i < len(p); i++ {
		switch {
		case strings.HasPrefix(p[i:], "{0}"):
			b.WriteString(a0)
			i += 2
		case strings.HasPrefix(p[i:], "{1}"):
			b.WriteString(a1)
			i += 2
		case quoted && p[i] == '\'':
			i = writeQuoted(&b, p, i)
		default:
			b.WriteByte(p[i])
		}
	}
	return b.String()
}

func writeQuoted(b *strings.Builder, p string, i int) int {
	if i+1 < len(p) && p[i+1] == '\'' {
		b.WriteByte('\'')
		return i + 1
	}
	j := i + 1
	for j < len(p) {
		if p[j] == '\'' {
			if j+1 < len(p) && p[j+1] == '\'' {
				b.WriteByte('\'')
				j += 2
				continue
			}
			return j
		}
		b.WriteByte(p[j])
		j++
	}
	return j
}

func (m cldrMatch) formatDate(p string, t time.Time) string {
	return formatDatePattern(p, func(c byte, n int) string { return m.dateField(c, n, t) })
}

func formatDatePattern(p string, field func(byte, int) string) string {
	var b strings.Builder
	for i := 0; i < len(p); i++ {
		c := p[i]
		switch {
		case c == '\'':
			i = writeQuoted(&b, p, i)
		case (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z'):
			j := i
			for j < len(p) && p[j] == c {
				j++
			}
			b.WriteString(field(c, j-i))
			i = j - 1
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func (m cldrMatch) dateField(c byte, n int, t time.Time) string {
	switch c {
	case 'G', 'y', 'Y', 'u':
		return m.gregorianYear(c, n, t)
	case 'M', 'L':
		return m.gregorianMonth(c, n, t.Month())
	case 'd', 'D', 'E', 'c', 'e':
		return m.gregorianDay(c, n, t)
	case 'Q', 'q':
		return m.dateNumber((int(t.Month())+2)/3, n)
	case 'w':
		_, w := t.ISOWeek()
		return m.dateNumber(w, n)
	default:
		return m.timeField(c, n, t)
	}
}

func (m cldrMatch) gregorianYear(c byte, n int, t time.Time) string {
	year := t.Year()
	switch c {
	case 'G':
		if year > 0 {
			return m.loc.eras[1]
		}
		return m.loc.eras[0]
	case 'u':
		return m.dateNumber(year, n)
	case 'Y':
		year, _ = t.ISOWeek()
	}
	if year <= 0 {
		year = 1 - year
	}
	if n == 2 {
		year %= 100
	}
	return m.dateNumber(year, n)
}

func (m cldrMatch) gregorianMonth(c byte, n int, month time.Month) string {
	mo := int(month) - 1
	switch {
	case n <= 2:
		return m.dateNumber(mo+1, n)
	case c == 'M' && n == 4:
		return m.loc.months[mo]
	case c == 'L' && n == 4:
		return m.loc.monthsStandalone[mo]
	case c == 'L':
		return m.loc.monthsStandaloneAbbr[mo]
	default:
		return m.loc.monthsAbbr[mo]
	}
}

func (m cldrMatch) gregorianDay(c byte, n int, t time.Time) string {
	switch c {
	case 'd':
		return m.dateNumber(t.Day(), n)
	case 'D':
		return m.dateNumber(t.YearDay(), n)
	}
	wd := int(t.Weekday())
	switch {
	case c != 'E' && n <= 2:
		return m.dateNumber(wd+1, n)
	case n == 4:
		return m.loc.days[wd]
	default:
		return m.loc.daysAbbr[wd]
	}
}

func (m cldrMatch) timeField(c byte, n int, t time.Time) string {
	switch c {
	case 'a', 'b', 'B':
		return m.periodField(c, t)
	case 'h':
		h := t.Hour() % 12
		if h == 0 {
			h = 12
		}
		return m.dateNumber(h, n)
	case 'H':
		return m.dateNumber(t.Hour(), n)
	case 'K':
		return m.dateNumber(t.Hour()%12, n)
	case 'k':
		h := t.Hour()
		if h == 0 {
			h = 24
		}
		return m.dateNumber(h, n)
	case 'm':
		return m.dateNumber(t.Minute(), n)
	case 's':
		return m.dateNumber(t.Second(), n)
	case 'S':
		frac := strconv.Itoa(t.Nanosecond() + 1_000_000_000)[1:]
		if n < len(frac) {
			frac = frac[:n]
		}
		return m.loc.localDigits(frac)
	case 'z', 'v', 'O', 'Z', 'X', 'x':
		return m.zoneField(c, n, t)
	}
	return strings.Repeat(string(c), n)
}

func (m cldrMatch) periodField(c byte, t time.Time) string {
	if c == 'B' {
		if name := m.loc.flexiblePeriod(t); name != "" {
			return name
		}
	}
	if t.Hour() < 12 {
		return m.loc.am
	}
	return m.loc.pm
}

func (m cldrMatch) zoneField(c byte, n int, t time.Time) string {
	switch c {
	case 'z', 'v':
		if n < 4 {
			return m.shortZone(t)
		}
		return m.gmtOffset(t, false)
	case 'O':
		return m.gmtOffset(t, n < 4)
	default:
		_, off := t.Zone()
		if c == 'X' && off == 0 {
			return "Z"
		}
		sign := "+"
		if off < 0 {
			sign, off = "-", -off
		}
		return sign + m.dateNumber(off/3600, 2) + ":" + m.dateNumber(off/60%60, 2)
	}
}

func (m cldrMatch) dateNumber(v, width int) string {
	s := strconv.Itoa(v)
	if len(s) < width {
		s = strings.Repeat("0", width-len(s)) + s
	}
	return m.loc.localDigits(s)
}

func (m cldrMatch) shortZone(t time.Time) string {
	name, _ := t.Zone()
	if m.lang() == "en" && len(name) >= 2 && strings.Trim(name, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") == "" {
		return name
	}
	return m.gmtOffset(t, true)
}

func (m cldrMatch) gmtOffset(t time.Time, short bool) string {
	l := m.loc
	_, off := t.Zone()
	if off == 0 {
		return l.gmtZero
	}
	pos, neg, _ := strings.Cut(l.hour, ";")
	p := pos
	if off < 0 {
		p, off = neg, -off
	}
	h, mi := off/3600, off/60%60
	pad := func(v int) string {
		if v < 10 {
			return "0" + strconv.Itoa(v)
		}
		return strconv.Itoa(v)
	}
	var b strings.Builder
	for i := 0; i < len(p); i++ {
		switch {
		case strings.HasPrefix(p[i:], "HH"):
			if short {
				b.WriteString(strconv.Itoa(h))
			} else {
				b.WriteString(pad(h))
			}
			i++
		case p[i] == 'H':
			b.WriteString(strconv.Itoa(h))
		case strings.HasPrefix(p[i:], "mm"):
			b.WriteString(pad(mi))
			i++
		default:
			b.WriteByte(p[i])
		}
	}
	s := b.String()
	if short && mi == 0 {
		s = dropMinutes(p, s, h)
	}
	return joinPattern(l.gmt, l.localDigits(s), "", false)
}

func dropMinutes(p, s string, h int) string {
	mm := strings.Index(p, "mm")
	hEnd := strings.LastIndexByte(p[:max(mm, 0)], 'H')
	if mm < 0 || hEnd < 0 {
		return s
	}
	sep := p[hEnd+1 : mm]
	hs := strconv.Itoa(h)
	if i := strings.Index(s, hs+sep+"00"); i >= 0 {
		return s[:i+len(hs)] + s[i+len(hs)+len(sep)+2:]
	}
	return s
}

func (l *cldrLocale) flexiblePeriod(t time.Time) string {
	m := t.Hour()*60 + t.Minute()
	for _, p := range l.periods {
		if p.from == p.before && m == p.from && t.Second() == 0 {
			return p.name
		}
	}
	for _, p := range l.periods {
		if p.from == p.before {
			continue
		}
		if p.from <= p.before && m >= p.from && m < p.before ||
			p.from > p.before && (m >= p.from || m < p.before) {
			return p.name
		}
	}
	return ""
}
