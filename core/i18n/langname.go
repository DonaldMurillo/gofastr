package i18n

import (
	_ "embed"
	"sort"
	"sync"

	"github.com/DonaldMurillo/gofastr/internal/casing"
	"golang.org/x/text/language"
)

//go:embed cldr_langnames.bin.gz
var cldrLangNamesBinGZ []byte

type cldrSelfNamesData struct {
	selfNames  map[string]string
	scriptZzzz language.Script
	regionZZ   language.Region
}

type regionNameEntry struct {
	idx  uint16
	name string
}

type cldrRegionNamesData struct {
	regionIdx map[string]uint16
	parents   []int32
	rowOff    []int32
	entries   []regionNameEntry
	matcher   language.Matcher
}

var (
	cldrSelfNamesOnce   sync.Once
	cldrSelfNamesVal    cldrSelfNamesData
	cldrRegionNamesOnce sync.Once
	cldrRegionNamesVal  cldrRegionNamesData
)

func loadCLDRSelfNames() *cldrSelfNamesData {
	cldrSelfNamesOnce.Do(func() {
		cldrSelfNamesVal = decodeCLDRSelfNames(cldrLangNamesBinGZ)
	})
	return &cldrSelfNamesVal
}

func loadCLDRRegionNames() *cldrRegionNamesData {
	cldrRegionNamesOnce.Do(func() {
		cldrRegionNamesVal = decodeCLDRRegionNames(cldrLangNamesBinGZ)
	})
	return &cldrRegionNamesVal
}

func decodeCLDRSelfNames(gz []byte) cldrSelfNamesData {
	r := newCLDRBinReader(gz)
	var out cldrSelfNamesData
	out.scriptZzzz = language.MustParseScript("Zzzz")
	out.regionZZ = language.MustParseRegion("ZZ")

	nSelf := int(r.uvarint())
	out.selfNames = make(map[string]string, nSelf)
	for range nSelf {
		k := r.str()
		out.selfNames[k] = r.str()
	}
	return out
}

func decodeCLDRRegionNames(gz []byte) cldrRegionNamesData {
	r := newCLDRBinReader(gz)
	nSelf := int(r.uvarint())
	for range nSelf {
		_ = r.str()
		_ = r.str()
	}

	var out cldrRegionNamesData
	nReg := int(r.uvarint())
	out.regionIdx = make(map[string]uint16, nReg)
	for i := range nReg {
		out.regionIdx[r.str()] = uint16(i)
	}

	nLoc := int(r.uvarint())
	tags := make([]language.Tag, nLoc)
	out.parents = make([]int32, nLoc)
	out.rowOff = make([]int32, nLoc+1)
	for i := range nLoc {
		tags[i] = language.Raw.MustParse(r.str())
		out.parents[i] = int32(int(r.uvarint()) - 1)
		nDeltas := int(r.uvarint())
		prev := 0
		for range nDeltas {
			idx := prev + int(r.uvarint())
			out.entries = append(out.entries, regionNameEntry{idx: uint16(idx), name: r.str()})
			prev = idx
		}
		out.rowOff[i+1] = int32(len(out.entries))
	}
	out.matcher = language.NewMatcher(tags)
	return out
}

func maximizedScript(b language.Base) language.Script {
	tag, err := language.Raw.Compose(b)
	if err != nil {
		return language.Script{}
	}
	scr, _ := tag.Script()
	return scr
}

func (d *cldrSelfNamesData) selfName(x any) string {
	t, err := language.All.Compose(x)
	if err != nil {
		return ""
	}
	base, scr, reg := t.Raw()
	var baseScript language.Script
	if scr == (language.Script{}) && reg != (language.Region{}) {
		s1, _ := t.Script()
		if baseScript = maximizedScript(base); baseScript != s1 {
			scr = s1
		}
	}
	if scr == d.scriptZzzz {
		scr = language.Script{}
	}
	if reg == d.regionZZ {
		reg = language.Region{}
	}
	name, remScr, ok := d.lookupSelfName(base.String(), scr, reg)
	if !ok {
		return ""
	}
	if remScr != (language.Script{}) && effectiveBaseScript(base, baseScript) != remScr {
		return ""
	}
	return name
}

func (d *cldrSelfNamesData) lookupSelfName(lang string, scr language.Script, reg language.Region) (string, language.Script, bool) {
	if scr != (language.Script{}) {
		if name, ok := d.selfNames[lang+"-"+scr.String()]; ok {
			return name, language.Script{}, true
		}
	}
	if reg != (language.Region{}) {
		if name, ok := d.selfNames[lang+"-"+reg.String()]; ok {
			return name, scr, true
		}
	}
	name, ok := d.selfNames[lang]
	return name, scr, ok
}

func effectiveBaseScript(base language.Base, cached language.Script) language.Script {
	if cached != (language.Script{}) {
		return cached
	}
	return maximizedScript(base)
}

func (d *cldrRegionNamesData) regionName(t language.Tag, region language.Region) string {
	_, idx, conf := d.matcher.Match(t)
	if conf == language.No {
		return ""
	}
	canon, err := language.DeprecatedRegion.Compose(region)
	if err != nil {
		return ""
	}
	_, _, r := canon.Raw()
	rIdx, ok := d.regionIdx[r.String()]
	if !ok {
		return ""
	}
	for cur := int32(idx); cur >= 0; cur = d.parents[cur] {
		row := d.entries[d.rowOff[cur]:d.rowOff[cur+1]]
		if len(row) == 0 {
			continue
		}
		j := sort.Search(len(row), func(i int) bool { return row[i].idx >= rIdx })
		if j < len(row) && row[j].idx == rIdx {
			return row[j].name
		}
	}
	return ""
}

// LanguageName returns tag's name in its own language, capitalized, with the
// region added where CLDR names a regional variant no differently.
func LanguageName(tag string) string {
	t, err := language.Parse(tag)
	if err != nil {
		return tag
	}
	d := loadCLDRSelfNames()
	name := d.selfName(t)
	if name == "" {
		return tag
	}
	base, _ := t.Base()
	region, conf := t.Region()
	if conf == language.Exact {
		if bt, err := language.Compose(base); err == nil && d.selfName(bt) == name {
			rname := loadCLDRRegionNames().regionName(t, region)
			if rname == "" {
				rname = region.String()
			}
			name += " (" + rname + ")"
		}
	}
	return casing.UpperFirst(name)
}
