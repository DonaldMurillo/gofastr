package i18n

import (
	"context"
	"slices"
	"sort"
	"strings"
	"time"

	"golang.org/x/text/language"
)

// Calendar identifies the calendar used to number and display civil dates.
// Its zero value uses the Gregorian calendar.
type Calendar string

const (
	gregory      Calendar = "gregory"
	buddhist     Calendar = "buddhist"
	japanese     Calendar = "japanese"
	persian      Calendar = "persian"
	ummAlQura    Calendar = "islamic-umalqura"
	hijriCivil   Calendar = "islamic-civil"
	hijriTabular Calendar = "islamic-tbla"
)

// CalendarFor resolves ctx's supported Unicode calendar override or the calendar
// preferred in its region. Unsupported calendars fall back to Gregorian.
func CalendarFor(ctx context.Context) Calendar {
	tag := FromContext(ctx).Tag
	if tag == "" || len(tag) > maxCLDRTag {
		return gregory
	}
	t, err := language.Parse(tag)
	if err != nil {
		return gregory
	}
	return calendarForTag(t)
}

func calendarForTag(t language.Tag) Calendar {
	if id := calendarOverride(t); id != "" {
		switch c := Calendar(id); c {
		case buddhist, japanese, persian, ummAlQura, hijriCivil, hijriTabular:
			return c
		default:
			return gregory
		}
	}
	region, _ := t.Region()
	if override, ok := strings.CutSuffix(t.TypeForKey("rg"), "zzzz"); ok {
		if specified, err := language.ParseRegion(override); err == nil {
			region = specified
		}
	}
	if c, ok := cldrCalendarDefaults[region.String()]; ok {
		return c
	}
	return gregory
}

func calendarOverride(tag language.Tag) string {
	u, ok := tag.Extension('u')
	if !ok {
		return ""
	}
	parts := strings.Split(u.String(), "-")
	i := slices.Index(parts, "ca")
	if i < 0 {
		return ""
	}
	end := i + 1
	for end < len(parts) && len(parts[end]) > 2 {
		end++
	}
	return strings.Join(parts[i+1:end], "-")
}

func retainCalendar(matched string, preference language.Tag, available map[string]struct{}) string {
	if matched == "" || preference == language.Und || matched == normalize(preference.String()) {
		return matched
	}
	base, err := language.Parse(matched)
	if err != nil {
		return matched
	}
	calendar := calendarForTag(preference)
	if calendarOverride(preference) == "" && calendar == calendarForTag(base) {
		return matched
	}
	ca, err := language.ParseExtension("u-ca-" + string(calendar))
	if err != nil {
		return matched
	}
	parts := []any{base}
	if extension, ok := preference.Extension('u'); ok {
		parts = append(parts, extension)
	}
	tag, err := language.Compose(append(parts, ca)...)
	if err != nil || len(tag.String()) > maxCLDRTag {
		return matched
	}
	resolved := normalize(tag.String())
	if matchCatalog(resolved, available) != matchCatalog(matched, available) {
		return matched
	}
	return resolved
}

// MonthStart returns the first civil day of t's calendar month at midnight in
// t's location. The returned time.Time is still a Gregorian timestamp.
func (c Calendar) MonthStart(t time.Time) time.Time { return c.AddMonths(t, 0) }

// AddMonths returns the first civil day of the calendar month n months from
// t's month, at midnight in t's location.
func (c Calendar) AddMonths(t time.Time, n int) time.Time {
	y, m, _ := t.Date()
	if c.OffsetMonths() {
		parts := c.parts(t)
		index := parts.month - 1 + n
		years := floorDiv(index, 12)
		jd := c.monthJD(parts.year+years, index-12*years)
		d := time.Unix(int64(jd-unixEpochJD)*86400, 0).UTC()
		y, m, day := d.Date()
		return time.Date(y, m, day, 0, 0, 0, 0, t.Location())
	}
	return time.Date(y, m+time.Month(n), 1, 0, 0, 0, 0, t.Location())
}

// Day returns the day number in t's calendar month.
func (c Calendar) Day(t time.Time) int { return c.parts(t).day }

// OffsetMonths reports whether this calendar uses month boundaries other
// than Gregorian ones.
func (c Calendar) OffsetMonths() bool {
	return c == persian || c == ummAlQura || c == hijriCivil || c == hijriTabular
}

type calendarParts struct {
	year, month, day, yearDay, era int
}

const (
	unixEpochJD  = 2440588
	persianEpoch = 1948320
	hijriEpoch   = 1948440
)

func (c Calendar) parts(t time.Time) calendarParts {
	y, m, d := t.Date()
	switch c {
	case persian, ummAlQura, hijriCivil, hijriTabular:
		jd := civilJD(y, m, d)
		return c.offsetParts(jd)
	case buddhist:
		return calendarParts{year: y + 543, month: int(m), day: d, yearDay: t.YearDay()}
	case japanese:
		eras := loadCLDRCalendars().japaneseEraStarts
		era := max(0, sort.Search(len(eras), func(i int) bool {
			return eras[i].date > y*10000+int(m)*100+d
		})-1)
		startYear := eras[era].date / 10000
		return calendarParts{year: y - startYear + 1, month: int(m), day: d, yearDay: t.YearDay(), era: eras[era].id}
	}
	return calendarParts{year: y, month: int(m), day: d, yearDay: t.YearDay()}
}

func civilJD(y int, m time.Month, d int) int {
	return unixEpochJD + int(time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Unix()/86400)
}

func (c Calendar) offsetParts(jd int) calendarParts {
	y := 1 + floorDiv(30*(jd-hijriEpoch), 10631)
	if c == persian {
		y = 1 + floorDiv(33*(jd-persianEpoch), 12053)
	}
	for jd < c.monthJD(y, 0) {
		y--
	}
	for jd >= c.monthJD(y+1, 0) {
		y++
	}
	m := sort.Search(11, func(i int) bool { return jd < c.monthJD(y, i+1) })
	return calendarParts{year: y, month: m + 1, day: jd - c.monthJD(y, m) + 1, yearDay: jd - c.monthJD(y, 0) + 1}
}

func (c Calendar) monthJD(year, month int) int {
	if c == persian {
		n := 365*(year-1) + floorDiv(8*year+21, 33)
		if _, corrected := slices.BinarySearch(loadCLDRCalendars().persianLeapCorrections, year-1); corrected {
			n--
		}
		return persianEpoch + n + 31*month - max(0, month-6)
	}
	if c == ummAlQura {
		years := loadCLDRCalendars().ummAlQuraYears
		if year >= ummAlQuraFirstYear && year < ummAlQuraFirstYear+len(years) {
			return years[year-ummAlQuraFirstYear][month]
		}
	}
	epoch := hijriEpoch
	if c == hijriTabular {
		epoch--
	}
	return epoch + 354*(year-1) + floorDiv(3+11*year, 30) + (59*month+1)/2
}

func floorDiv(n, d int) int {
	q := n / d
	if n%d < 0 {
		q--
	}
	return q
}

type calendarText struct {
	date, dateTime, skeletons  [4]string
	months, monthsAbbr         [12]string
	standalone, standaloneAbbr [12]string
	eras                       map[int][3]string
}

func (m cldrMatch) calendarDate(c Calendar, style DateStyle, t time.Time) (date, join string) {
	join = m.loc.dateTime[style.lengthIndex()]
	calData := loadCLDRCalendars()
	names := calData.text[c]
	if c == ummAlQura || c == hijriCivil || c == hijriTabular {
		names = calData.text["islamic"]
	}
	if names == nil {
		return m.formatDate(m.loc.datePattern(style), t), join
	}
	index, ok := names[m.id]
	if !ok {
		index, ok = names[m.lang()]
	}
	if !ok {
		index = names["en"]
	}
	words := &calData.records[index]
	fallback := &calData.records[names["en"]]
	if pattern := words.dateTime[style.lengthIndex()]; pattern != "" {
		join = pattern
	}
	p := datePattern(style, &words.date, &words.skeletons)
	if p == "" {
		p = m.loc.datePattern(style)
	}
	d := c.parts(t)
	japaneseYearOne := c == japanese && m.lang() == "ja" && d.year == 1 && strings.Contains(p, "y年")
	date = formatDatePattern(p, func(field byte, n int) string {
		return m.calendarField(field, n, t, d, words, fallback, japaneseYearOne)
	})
	return date, join
}

func (m cldrMatch) calendarField(field byte, n int, t time.Time, d calendarParts, words, fallback *calendarText, japaneseYearOne bool) string {
	switch field {
	case 'G':
		form := 0
		if n >= 4 {
			form = min(n-3, 2)
		}
		if era := words.eras[d.era][form]; era != "" {
			return era
		}
		return fallback.eras[d.era][form]
	case 'y', 'Y', 'u':
		if japaneseYearOne && field == 'y' {
			return "元"
		}
		if n == 2 && field != 'u' {
			return m.dateNumber(d.year%100, n)
		}
		return m.dateNumber(d.year, n)
	case 'd':
		return m.dateNumber(d.day, n)
	case 'D':
		return m.dateNumber(d.yearDay, n)
	case 'M', 'L':
		if n <= 2 {
			return m.dateNumber(d.month, n)
		}
		return words.monthName(field, n, d.month-1)
	}
	return m.dateField(field, n, t)
}

func (c *calendarText) monthName(field byte, n, index int) string {
	if n == 4 {
		if field == 'L' && c.standalone[index] != "" {
			return c.standalone[index]
		}
		return c.months[index]
	}
	if field == 'L' && c.standaloneAbbr[index] != "" {
		return c.standaloneAbbr[index]
	}
	return c.monthsAbbr[index]
}
