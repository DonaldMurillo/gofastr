package i18n

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/memtrim"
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
	cldrTablesCache    memtrim.IdleCache[cldrTablesData]
	cldrCalendarsCache memtrim.IdleCache[cldrCalendarsData]
	cldrLocaleCache    sync.Map // uint16 → *cldrLocale (standalone cloned copy)
)

func loadCLDRTables() *cldrTablesData {
	return cldrTablesCache.Get(func() *cldrTablesData {
		decoded := decodeCLDRTables(cldrTablesBinGZ)
		return &decoded
	})
}

func loadCLDRCalendars() *cldrCalendarsData {
	return cldrCalendarsCache.Get(func() *cldrCalendarsData {
		decoded := decodeCLDRCalendars(cldrCalendarsBinGZ)
		return &decoded
	})
}

func cachedCLDRLocale(tbl *cldrTablesData, idx uint16) *cldrLocale {
	if v, ok := cldrLocaleCache.Load(idx); ok {
		return v.(*cldrLocale)
	}
	cloned := cloneCLDRLocale(&tbl.locales[idx])
	actual, _ := cldrLocaleCache.LoadOrStore(idx, cloned)
	return actual.(*cldrLocale)
}

func cloneCLDRLocale(src *cldrLocale) *cldrLocale {
	var b strings.Builder
	spans := make([][2]int, 0, 96)
	pack := func(s string) int {
		start := b.Len()
		b.WriteString(s)
		spans = append(spans, [2]int{start, b.Len()})
		return len(spans) - 1
	}
	packSlice := func(xs []string) int {
		base := len(spans)
		for _, s := range xs {
			pack(s)
		}
		return base
	}
	pDate := packSlice(src.date[:])
	pTime := packSlice(src.time[:])
	pDT := packSlice(src.dateTime[:])
	pSkel := packSlice(src.skeletons[:])
	pMon := packSlice(src.months[:])
	pMonA := packSlice(src.monthsAbbr[:])
	pMonS := packSlice(src.monthsStandalone[:])
	pMonSA := packSlice(src.monthsStandaloneAbbr[:])
	pDays := packSlice(src.days[:])
	pDaysA := packSlice(src.daysAbbr[:])
	pAM := pack(src.am)
	pPM := pack(src.pm)
	pEras := packSlice(src.eras[:])
	pAnd := packSlice(src.and[:])
	pOr := packSlice(src.or[:])
	pGMT := pack(src.gmt)
	pGMTZ := pack(src.gmtZero)
	pHour := pack(src.hour)
	pNum := pack(src.numbering)
	pDec := pack(src.decimal)
	pGrp := pack(src.group)
	pMin := pack(src.minus)
	pPct := pack(src.percentSign)
	pNaN := pack(src.nan)
	pDecP := pack(src.decimalPattern)
	pPctP := pack(src.percentPattern)
	pCurP := pack(src.currencyPattern)
	pPl := packSlice(src.plural[:])
	pPer := len(spans)
	for _, dp := range src.periods {
		pack(dp.name)
	}

	blob := b.String()
	at := func(i int) string {
		sp := spans[i]
		return blob[sp[0]:sp[1]]
	}
	fill := func(dst []string, base int) {
		for i := range dst {
			dst[i] = at(base + i)
		}
	}

	out := &cldrLocale{
		am:              at(pAM),
		pm:              at(pPM),
		gmt:             at(pGMT),
		gmtZero:         at(pGMTZ),
		hour:            at(pHour),
		numbering:       at(pNum),
		decimal:         at(pDec),
		group:           at(pGrp),
		minus:           at(pMin),
		percentSign:     at(pPct),
		nan:             at(pNaN),
		minGrouping:     src.minGrouping,
		decimalPattern:  at(pDecP),
		percentPattern:  at(pPctP),
		currencyPattern: at(pCurP),
	}
	fill(out.date[:], pDate)
	fill(out.time[:], pTime)
	fill(out.dateTime[:], pDT)
	fill(out.skeletons[:], pSkel)
	fill(out.months[:], pMon)
	fill(out.monthsAbbr[:], pMonA)
	fill(out.monthsStandalone[:], pMonS)
	fill(out.monthsStandaloneAbbr[:], pMonSA)
	fill(out.days[:], pDays)
	fill(out.daysAbbr[:], pDaysA)
	fill(out.eras[:], pEras)
	fill(out.and[:], pAnd)
	fill(out.or[:], pOr)
	fill(out.plural[:], pPl)
	if len(src.periods) > 0 {
		out.periods = make([]dayPeriod, len(src.periods))
		for i, dp := range src.periods {
			out.periods[i] = dayPeriod{from: dp.from, before: dp.before, name: at(pPer + i)}
		}
	}
	return out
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
	var buf bytes.Buffer
	if len(gz) >= 18 {
		if isize := int64(binary.LittleEndian.Uint32(gz[len(gz)-4:])); isize > 0 && isize <= 16<<20 && isize <= int64(len(gz))*64 {
			buf.Grow(int(isize))
		}
	}
	if _, err := buf.ReadFrom(zr); err != nil {
		_ = zr.Close()
		panic("i18n: decode cldr gzip body: " + err.Error())
	}
	if err := zr.Close(); err != nil {
		panic("i18n: close cldr gzip: " + err.Error())
	}
	r := &cldrBinReader{b: buf.Bytes()}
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

const cldrLocaleFixedFields = 4*4 + 4*12 + 2*7 + 2 + 2 + 4 + 4 + 13 + 5

func (r *cldrBinReader) skipUvarints(n int) {
	for range n {
		r.uvarint()
	}
}

func (r *cldrBinReader) skipLocale() {
	r.skipUvarints(cldrLocaleFixedFields)
	np := int(r.uvarint())
	r.skipUvarints(np * 3)
}

func lookupSingleCLDRLocale(cands []string) (cldrMatch, bool) {
	if tbl := cldrTablesCache.Peek(); tbl != nil {
		return matchCLDRFromTable(tbl, cands)
	}
	r := newCLDRBinReader(cldrTablesBinGZ)
	bestPos, bestIdx := r.scanBestLocaleIndex(cands)
	if bestPos == len(cands) {
		return cldrMatch{}, false
	}
	id := strings.Clone(cands[bestPos])
	if v, ok := cldrLocaleCache.Load(bestIdx); ok {
		return cldrMatch{loc: v.(*cldrLocale), id: id}, true
	}
	nLoc := int(r.uvarint())
	target := int(bestIdx)
	if target >= nLoc {
		return cldrMatch{}, false
	}
	for range target {
		r.skipLocale()
	}
	raw := r.readLocale()
	cloned := cloneCLDRLocale(&raw)
	actual, _ := cldrLocaleCache.LoadOrStore(bestIdx, cloned)
	return cldrMatch{loc: actual.(*cldrLocale), id: id}, true
}

func matchCLDRFromTable(tbl *cldrTablesData, cands []string) (cldrMatch, bool) {
	for _, c := range cands {
		if i, ok := tbl.localeIndex[c]; ok {
			return cldrMatch{loc: cachedCLDRLocale(tbl, i), id: strings.Clone(c)}, true
		}
	}
	return cldrMatch{}, false
}

func (r *cldrBinReader) scanBestLocaleIndex(cands []string) (bestPos int, bestIdx uint16) {
	nIdx := int(r.uvarint())
	bestPos = len(cands)
	for range nIdx {
		k := r.str()
		idx := uint16(r.uvarint())
		for ci := range bestPos {
			if cands[ci] == k {
				bestPos = ci
				bestIdx = idx
				break
			}
		}
	}
	return bestPos, bestIdx
}

func hasCLDRLocaleKey(key string) bool {
	if tbl := cldrTablesCache.Peek(); tbl != nil {
		_, ok := tbl.localeIndex[key]
		return ok
	}
	r := newCLDRBinReader(cldrTablesBinGZ)
	nIdx := int(r.uvarint())
	for range nIdx {
		k := r.str()
		r.uvarint()
		if k == key {
			return true
		}
	}
	return false
}

func lookupCLDRCurrencyAndFirstDay(curCode, regionCode string) (curDigits int, hasCur bool, fd time.Weekday, hasFD bool) {
	if tbl := cldrTablesCache.Peek(); tbl != nil {
		if curCode != "" {
			curDigits, hasCur = tbl.currencyDigits[curCode]
		}
		if regionCode != "" {
			fd, hasFD = tbl.firstDay[regionCode]
		}
		return
	}
	r := newCLDRBinReader(cldrTablesBinGZ)
	nIdx := int(r.uvarint())
	r.skipUvarints(nIdx * 2)
	nLoc := int(r.uvarint())
	for range nLoc {
		r.skipLocale()
	}
	nPO := int(r.uvarint())
	r.skipUvarints(nPO * 6)
	nCur := int(r.uvarint())
	for range nCur {
		k := r.str()
		d := int(r.uvarint())
		if curCode != "" && k == curCode {
			curDigits, hasCur = d, true
		}
	}
	if regionCode == "" {
		return
	}
	nFD := int(r.uvarint())
	for range nFD {
		k := r.str()
		w := time.Weekday(r.uvarint())
		if k == regionCode {
			fd, hasFD = w, true
			return
		}
	}
	return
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
