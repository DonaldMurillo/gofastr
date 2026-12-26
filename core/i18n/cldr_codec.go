package i18n

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"io"
	"sync"
	"time"
)

type cldrTablesData struct {
	localeIndex    map[string]uint16
	locales        []cldrLocale
	pluralOnly     map[string][5]string
	currencyDigits map[string]int
	firstDay       map[string]time.Weekday
	clockIndex     map[string]uint8
	clocks         [][4]string
}

type japaneseEraStart struct {
	date, id int
}

type cldrCalendarsData struct {
	text                   map[Calendar]map[string]int
	records                []calendarText
	japaneseEraStarts      []japaneseEraStart
	persianLeapCorrections []int
	ummAlQuraYears         [][12]int
}

var (
	cldrTablesOnce    sync.Once
	cldrTablesVal     cldrTablesData
	cldrCalendarsOnce sync.Once
	cldrCalendarsVal  cldrCalendarsData
)

func loadCLDRTables() *cldrTablesData {
	cldrTablesOnce.Do(func() {
		cldrTablesVal = decodeCLDRTables(cldrTablesBinGZ)
	})
	return &cldrTablesVal
}

func loadCLDRCalendars() *cldrCalendarsData {
	cldrCalendarsOnce.Do(func() {
		cldrCalendarsVal = decodeCLDRCalendars(cldrCalendarsBinGZ)
	})
	return &cldrCalendarsVal
}

type cldrBinReader struct {
	b    []byte
	pos  int
	pool []string
}

func newCLDRBinReader(gz []byte) *cldrBinReader {
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		panic("i18n: decode cldr gzip header: " + err.Error())
	}
	raw, err := io.ReadAll(zr)
	if err != nil {
		_ = zr.Close()
		panic("i18n: decode cldr gzip body: " + err.Error())
	}
	if err := zr.Close(); err != nil {
		panic("i18n: close cldr gzip: " + err.Error())
	}
	r := &cldrBinReader{b: raw}
	r.readPool()
	return r
}

func (r *cldrBinReader) uvarint() uint64 {
	v, n := binary.Uvarint(r.b[r.pos:])
	if n <= 0 {
		panic("i18n: corrupt cldr table varint")
	}
	r.pos += n
	return v
}

func (r *cldrBinReader) readPool() {
	n := int(r.uvarint())
	totalBytes := int(r.uvarint())
	blob := string(r.b[r.pos : r.pos+totalBytes])
	r.pos += totalBytes
	pool := make([]string, n)
	off := 0
	for i := 1; i < n; i++ {
		l := int(r.uvarint())
		pool[i] = blob[off : off+l]
		off += l
	}
	r.pool = pool
}

func (r *cldrBinReader) str() string {
	return r.pool[r.uvarint()]
}

func (r *cldrBinReader) strs(dst []string) {
	for i := range dst {
		dst[i] = r.str()
	}
}

func decodeCLDRTables(gz []byte) cldrTablesData {
	r := newCLDRBinReader(gz)
	var out cldrTablesData

	nIdx := int(r.uvarint())
	out.localeIndex = make(map[string]uint16, nIdx)
	for range nIdx {
		k := r.str()
		out.localeIndex[k] = uint16(r.uvarint())
	}

	nLoc := int(r.uvarint())
	out.locales = make([]cldrLocale, nLoc)
	for i := range nLoc {
		out.locales[i] = r.readLocale()
	}

	nPO := int(r.uvarint())
	out.pluralOnly = make(map[string][5]string, nPO)
	for range nPO {
		k := r.str()
		var p [5]string
		r.strs(p[:])
		out.pluralOnly[k] = p
	}

	nCur := int(r.uvarint())
	out.currencyDigits = make(map[string]int, nCur)
	for range nCur {
		k := r.str()
		out.currencyDigits[k] = int(r.uvarint())
	}

	nFD := int(r.uvarint())
	out.firstDay = make(map[string]time.Weekday, nFD)
	for range nFD {
		k := r.str()
		out.firstDay[k] = time.Weekday(r.uvarint())
	}

	nCI := int(r.uvarint())
	out.clockIndex = make(map[string]uint8, nCI)
	for range nCI {
		k := r.str()
		out.clockIndex[k] = uint8(r.uvarint())
	}

	nClk := int(r.uvarint())
	out.clocks = make([][4]string, nClk)
	for i := range nClk {
		r.strs(out.clocks[i][:])
	}
	return out
}

func (r *cldrBinReader) readLocale() cldrLocale {
	var l cldrLocale
	r.strs(l.date[:])
	r.strs(l.time[:])
	r.strs(l.dateTime[:])
	r.strs(l.skeletons[:])
	r.strs(l.months[:])
	r.strs(l.monthsAbbr[:])
	r.strs(l.monthsStandalone[:])
	r.strs(l.monthsStandaloneAbbr[:])
	r.strs(l.days[:])
	r.strs(l.daysAbbr[:])
	l.am = r.str()
	l.pm = r.str()
	r.strs(l.eras[:])
	r.strs(l.and[:])
	r.strs(l.or[:])
	l.gmt = r.str()
	l.gmtZero = r.str()
	l.hour = r.str()
	l.numbering = r.str()
	l.decimal = r.str()
	l.group = r.str()
	l.minus = r.str()
	l.percentSign = r.str()
	l.nan = r.str()
	l.minGrouping = int(r.uvarint())
	l.decimalPattern = r.str()
	l.percentPattern = r.str()
	l.currencyPattern = r.str()
	r.strs(l.plural[:])
	if np := int(r.uvarint()); np > 0 {
		l.periods = make([]dayPeriod, np)
		for i := range np {
			l.periods[i] = dayPeriod{
				from:   int(r.uvarint()),
				before: int(r.uvarint()),
				name:   r.str(),
			}
		}
	}
	return l
}

func decodeCLDRCalendars(gz []byte) cldrCalendarsData {
	r := newCLDRBinReader(gz)
	var out cldrCalendarsData

	nCal := int(r.uvarint())
	out.text = make(map[Calendar]map[string]int, nCal)
	for range nCal {
		cal := Calendar(r.str())
		nLoc := int(r.uvarint())
		m := make(map[string]int, nLoc)
		for range nLoc {
			loc := r.str()
			m[loc] = int(r.uvarint())
		}
		out.text[cal] = m
	}

	nRec := int(r.uvarint())
	out.records = make([]calendarText, nRec)
	for i := range nRec {
		out.records[i] = r.readCalendarText()
	}

	nEra := int(r.uvarint())
	out.japaneseEraStarts = make([]japaneseEraStart, nEra)
	for i := range nEra {
		out.japaneseEraStarts[i] = japaneseEraStart{
			date: int(r.uvarint()),
			id:   int(r.uvarint()),
		}
	}

	nPer := int(r.uvarint())
	out.persianLeapCorrections = make([]int, nPer)
	for i := range nPer {
		out.persianLeapCorrections[i] = int(r.uvarint())
	}

	nU := int(r.uvarint())
	out.ummAlQuraYears = make([][12]int, nU)
	prev := 0
	for i := range nU {
		jd := prev + int(r.uvarint())
		out.ummAlQuraYears[i][0] = jd
		for m := 1; m < 12; m++ {
			jd += int(r.uvarint())
			out.ummAlQuraYears[i][m] = jd
		}
		prev = jd
	}
	return out
}

func (r *cldrBinReader) readCalendarText() calendarText {
	var c calendarText
	r.strs(c.date[:])
	r.strs(c.dateTime[:])
	r.strs(c.skeletons[:])
	r.strs(c.months[:])
	r.strs(c.monthsAbbr[:])
	r.strs(c.standalone[:])
	r.strs(c.standaloneAbbr[:])
	if ne := int(r.uvarint()); ne > 0 {
		c.eras = make(map[int][3]string, ne)
		for range ne {
			id := int(r.uvarint())
			var forms [3]string
			r.strs(forms[:])
			c.eras[id] = forms
		}
	}
	return c
}
