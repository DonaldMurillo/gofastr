package main

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"maps"
	"slices"
	"strings"
)

type cldrBinWriter struct {
	pool    []string
	poolIdx map[string]uint64
	body    []byte
}

func newCLDRBinWriter() *cldrBinWriter {
	return &cldrBinWriter{
		pool:    []string{""},
		poolIdx: map[string]uint64{"": 0},
	}
}

func (w *cldrBinWriter) uvarint(v uint64) {
	w.body = binary.AppendUvarint(w.body, v)
}

func (w *cldrBinWriter) str(s string) {
	idx, ok := w.poolIdx[s]
	if !ok {
		idx = uint64(len(w.pool))
		w.pool = append(w.pool, s)
		w.poolIdx[s] = idx
	}
	w.uvarint(idx)
}

func (w *cldrBinWriter) strs(ss []string) {
	for _, s := range ss {
		w.str(s)
	}
}

func (w *cldrBinWriter) finishGzip() ([]byte, error) {
	var raw []byte
	raw = binary.AppendUvarint(raw, uint64(len(w.pool)))
	totalBytes := 0
	for i := 1; i < len(w.pool); i++ {
		totalBytes += len(w.pool[i])
	}
	raw = binary.AppendUvarint(raw, uint64(totalBytes))
	for i := 1; i < len(w.pool); i++ {
		raw = append(raw, w.pool[i]...)
	}
	for i := 1; i < len(w.pool); i++ {
		raw = binary.AppendUvarint(raw, uint64(len(w.pool[i])))
	}
	raw = append(raw, w.body...)

	var gz bytes.Buffer
	zw, err := gzip.NewWriterLevel(&gz, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	if _, err := zw.Write(raw); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return gz.Bytes(), nil
}

func encodeTablesBin(locales []string, records []record, sup *supplemental, modern map[string]bool) ([]byte, error) {
	var uniq []record
	index := map[string]uint64{}
	locIndex := make(map[string]uint64, len(locales))
	for i, loc := range locales {
		key := recordKey(&records[i])
		n, ok := index[key]
		if !ok {
			n = uint64(len(uniq))
			index[key] = n
			uniq = append(uniq, records[i])
		}
		locIndex[strings.ToLower(loc)] = n
	}

	w := newCLDRBinWriter()
	locKeys := slices.Sorted(maps.Keys(locIndex))
	w.uvarint(uint64(len(locKeys)))
	for _, k := range locKeys {
		w.str(k)
		w.uvarint(locIndex[k])
	}

	w.uvarint(uint64(len(uniq)))
	for i := range uniq {
		w.writeRecord(&uniq[i])
	}

	var pluralKeys []string
	for _, id := range sup.ids {
		low := strings.ToLower(id)
		if !modern[low] && low != "und" {
			pluralKeys = append(pluralKeys, low)
		}
	}
	slices.Sort(pluralKeys)
	w.uvarint(uint64(len(pluralKeys)))
	for _, k := range pluralKeys {
		pr := sup.rules[k]
		w.str(k)
		w.strs(pr.conds[:])
	}

	curKeys := slices.Sorted(maps.Keys(sup.currencyDigits))
	w.uvarint(uint64(len(curKeys)))
	for _, code := range curKeys {
		w.str(code)
		w.uvarint(uint64(sup.currencyDigits[code]))
	}

	fdKeys := slices.Sorted(maps.Keys(sup.firstDay))
	w.uvarint(uint64(len(fdKeys)))
	for _, region := range fdKeys {
		w.str(region)
		w.uvarint(uint64(sup.firstDay[region]))
	}

	w.writeClocks(locales, records)
	return w.finishGzip()
}

func (w *cldrBinWriter) writeClocks(locales []string, records []record) {
	var uniqClocks [][4]string
	clockIndex := make(map[string]uint64, len(locales))
	for i, loc := range locales {
		n := slices.Index(uniqClocks, records[i].clocks)
		if n < 0 {
			n = len(uniqClocks)
			uniqClocks = append(uniqClocks, records[i].clocks)
		}
		clockIndex[strings.ToLower(loc)] = uint64(n)
	}
	clockKeys := slices.Sorted(maps.Keys(clockIndex))
	w.uvarint(uint64(len(clockKeys)))
	for _, k := range clockKeys {
		w.str(k)
		w.uvarint(clockIndex[k])
	}
	w.uvarint(uint64(len(uniqClocks)))
	for i := range uniqClocks {
		w.strs(uniqClocks[i][:])
	}
}

func (w *cldrBinWriter) writeRecord(r *record) {
	w.strs(r.date[:])
	w.strs(r.time[:])
	w.strs(r.dateTime[:])
	w.strs(r.skeletons[:])
	w.strs(r.months[:])
	w.strs(r.monthsAbbr[:])
	w.strs(r.monthsStandalone[:])
	w.strs(r.monthsStandaloneAbbr[:])
	w.strs(r.days[:])
	w.strs(r.daysAbbr[:])
	w.str(r.am)
	w.str(r.pm)
	w.strs(r.eras[:])
	w.strs(r.and[:])
	w.strs(r.or[:])
	w.str(r.gmt)
	w.str(r.gmtZero)
	w.str(r.hour)
	w.str(r.numbering)
	w.str(r.decimal)
	w.str(r.group)
	w.str(r.minus)
	w.str(r.percentSign)
	w.str(r.nan)
	w.uvarint(uint64(r.minGrouping))
	w.str(r.decimalPattern)
	w.str(r.percentPattern)
	w.str(r.currencyPattern)
	w.strs(r.plural[:])
	w.uvarint(uint64(len(r.periods)))
	for _, p := range r.periods {
		w.uvarint(uint64(p.from))
		w.uvarint(uint64(p.before))
		w.str(p.name)
	}
}

type calendarRecord struct {
	date           [4]string
	dateTime       [4]string
	skeletons      [4]string
	months         [12]string
	monthsAbbr     [12]string
	standalone     [12]string
	standaloneAbbr [12]string
	eras           map[int][3]string
}

type japaneseEraEntry struct {
	date, id int
}

type calendarPayload struct {
	text        map[string]map[string]int
	records     []calendarRecord
	eras        []japaneseEraEntry
	persian     []int
	ummAlQura   [][12]int
	preferences map[string]string
}

func encodeCalendarsBin(p *calendarPayload) ([]byte, error) {
	w := newCLDRBinWriter()

	cals := slices.Sorted(maps.Keys(p.text))
	w.uvarint(uint64(len(cals)))
	for _, cal := range cals {
		w.str(cal)
		locs := slices.Sorted(maps.Keys(p.text[cal]))
		w.uvarint(uint64(len(locs)))
		for _, loc := range locs {
			w.str(loc)
			w.uvarint(uint64(p.text[cal][loc]))
		}
	}

	w.uvarint(uint64(len(p.records)))
	for i := range p.records {
		w.writeCalendarRecord(&p.records[i])
	}

	w.uvarint(uint64(len(p.eras)))
	for _, e := range p.eras {
		w.uvarint(uint64(e.date))
		w.uvarint(uint64(e.id))
	}

	w.uvarint(uint64(len(p.persian)))
	for _, y := range p.persian {
		w.uvarint(uint64(y))
	}

	w.uvarint(uint64(len(p.ummAlQura)))
	prev := 0
	for _, yr := range p.ummAlQura {
		w.uvarint(uint64(yr[0] - prev))
		for m := 1; m < 12; m++ {
			w.uvarint(uint64(yr[m] - yr[m-1]))
		}
		prev = yr[11]
	}
	return w.finishGzip()
}

func (w *cldrBinWriter) writeCalendarRecord(c *calendarRecord) {
	w.strs(c.date[:])
	w.strs(c.dateTime[:])
	w.strs(c.skeletons[:])
	w.strs(c.months[:])
	w.strs(c.monthsAbbr[:])
	w.strs(c.standalone[:])
	w.strs(c.standaloneAbbr[:])
	ids := slices.Sorted(maps.Keys(c.eras))
	w.uvarint(uint64(len(ids)))
	for _, id := range ids {
		w.uvarint(uint64(id))
		forms := c.eras[id]
		w.strs(forms[:])
	}
}
