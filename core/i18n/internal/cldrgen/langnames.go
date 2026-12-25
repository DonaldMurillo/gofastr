package main

import (
	"sort"

	"golang.org/x/text/language"
	"golang.org/x/text/language/display"
)

const langNamesBinFile = "core/i18n/cldr_langnames.bin.gz"

type langNameKV struct{ k, v string }

func collectSelfNames() []langNameKV {
	var out []langNameKV
	for _, t := range display.Self.Supported.Tags() {
		if name := display.Self.Name(t); name != "" {
			out = append(out, langNameKV{t.String(), name})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].k < out[j].k })
	return out
}

func buildLangParentIndices(supTags []language.Tag) []int {
	tagToIdx := make(map[string]int, len(supTags))
	for i, t := range supTags {
		tagToIdx[t.String()] = i
	}
	parentIdx := make([]int, len(supTags))
	for i, t := range supTags {
		parentIdx[i] = findParentIdx(t, tagToIdx)
	}
	return parentIdx
}

func findParentIdx(t language.Tag, tagToIdx map[string]int) int {
	for cur := t.Parent(); cur != language.Und; cur = cur.Parent() {
		if idx, ok := tagToIdx[cur.String()]; ok {
			return idx
		}
	}
	return -1
}

func resolveRegionTable(supTags []language.Tag, regions []language.Region) [][]string {
	resolved := make([][]string, len(supTags))
	for i, t := range supTags {
		row := make([]string, len(regions))
		if namer := display.Regions(t); namer != nil {
			for j, r := range regions {
				row[j] = namer.Name(r)
			}
		}
		resolved[i] = row
	}
	return resolved
}

func writeRegionDeltas(w *cldrBinWriter, row, parentRow []string) {
	type regDelta struct {
		idx uint64
		val string
	}
	var deltas []regDelta
	for j, val := range row {
		var pval string
		if parentRow != nil {
			pval = parentRow[j]
		}
		if val != pval {
			deltas = append(deltas, regDelta{uint64(j), val})
		}
	}
	w.uvarint(uint64(len(deltas)))
	prev := uint64(0)
	for _, d := range deltas {
		w.uvarint(d.idx - prev)
		w.str(d.val)
		prev = d.idx
	}
}

// encodeLangNamesBin builds the gzipped binary table backing core/i18n.LanguageName.
func encodeLangNamesBin() ([]byte, error) {
	selfEntries := collectSelfNames()
	supTags := display.Supported.Tags()
	regions := display.Values.Regions()
	parentIdx := buildLangParentIndices(supTags)
	resolved := resolveRegionTable(supTags, regions)

	w := newCLDRBinWriter()
	w.uvarint(uint64(len(selfEntries)))
	for _, e := range selfEntries {
		w.str(e.k)
		w.str(e.v)
	}

	w.uvarint(uint64(len(regions)))
	for _, r := range regions {
		w.str(r.String())
	}

	w.uvarint(uint64(len(supTags)))
	for i, t := range supTags {
		w.str(t.String())
		w.uvarint(uint64(parentIdx[i] + 1))
		var parentRow []string
		if p := parentIdx[i]; p >= 0 {
			parentRow = resolved[p]
		}
		writeRegionDeltas(w, resolved[i], parentRow)
	}
	return w.finishGzip()
}
