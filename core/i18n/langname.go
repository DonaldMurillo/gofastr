package i18n

import (
	_ "embed"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/DonaldMurillo/gofastr/internal/casing"
	"github.com/DonaldMurillo/gofastr/internal/memtrim"
	"golang.org/x/text/language"
)

//go:embed cldr_langnames.bin.gz
var cldrLangNamesBinGZ []byte

type cldrSelfNamesData struct {
	selfNames  map[string]string
	scriptZzzz language.Script
	regionZZ   language.Region
}

type cldrLangNamesData struct {
	cldrSelfNamesData
	regionIdx  map[string]int
	parents    []int
	regionRows []map[int]string
	matcher    language.Matcher
}

var (
	cldrSelfNamesCache memtrim.IdleCache[cldrSelfNamesData]
	cldrLangNamesCache memtrim.IdleCache[cldrLangNamesData]
	langNameCache      sync.Map // tag → string
	langNameSize       atomic.Int32
)

func loadCLDRSelfNames() *cldrSelfNamesData {
	if full := cldrLangNamesCache.Peek(); full != nil {
		return &full.cldrSelfNamesData
	}
	return cldrSelfNamesCache.Get(func() *cldrSelfNamesData {
		decoded := decodeCLDRSelfNames(cldrLangNamesBinGZ)
		return &decoded
	})
}

func loadCLDRLangNames() *cldrLangNamesData {
	return cldrLangNamesCache.Get(func() *cldrLangNamesData {
		decoded := decodeCLDRLangNames(cldrLangNamesBinGZ)
		return &decoded
	})
}

func decodeCLDRSelfNames(gz []byte) cldrSelfNamesData {
	r := newCLDRBinReader(gz)
	var out cldrSelfNamesData
	out.scriptZzzz = language.MustParseScript("Zzzz")
	out.regionZZ = language.MustParseRegion("ZZ")

	nSelf := int(r.uvarint())
	out.selfNames = make(map[string]string, nSelf)
	for range nSelf {
		k := strings.Clone(r.str())
		out.selfNames[k] = strings.Clone(r.str())
	}
	return out
}

func decodeCLDRLangNames(gz []byte) cldrLangNamesData {
	r := newCLDRBinReader(gz)
	var out cldrLangNamesData
	out.scriptZzzz = language.MustParseScript("Zzzz")
	out.regionZZ = language.MustParseRegion("ZZ")

	nSelf := int(r.uvarint())
	out.selfNames = make(map[string]string, nSelf)
	for range nSelf {
		k := r.str()
		out.selfNames[k] = r.str()
	}

	nReg := int(r.uvarint())
	out.regionIdx = make(map[string]int, nReg)
	for i := range nReg {
		out.regionIdx[r.str()] = i
	}

	nLoc := int(r.uvarint())
	tags := make([]language.Tag, nLoc)
	out.parents = make([]int, nLoc)
	out.regionRows = make([]map[int]string, nLoc)
	for i := range nLoc {
		tags[i] = language.Raw.MustParse(r.str())
		out.parents[i] = int(r.uvarint()) - 1
		nDeltas := int(r.uvarint())
		if nDeltas > 0 {
			row := make(map[int]string, nDeltas)
			prev := 0
			for range nDeltas {
				idx := prev + int(r.uvarint())
				row[idx] = r.str()
				prev = idx
			}
			out.regionRows[i] = row
		}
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

func (d *cldrLangNamesData) regionName(t language.Tag, region language.Region) string {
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
	for cur := idx; cur >= 0; cur = d.parents[cur] {
		if row := d.regionRows[cur]; row != nil {
			if name, found := row[rIdx]; found {
				return name
			}
		}
	}
	return ""
}

// LanguageName returns tag's name in its own language, capitalized, with the
// region added where CLDR names a regional variant no differently.
func LanguageName(tag string) string {
	if len(tag) <= maxCLDRTag {
		if v, ok := langNameCache.Load(tag); ok {
			return v.(string)
		}
	}
	t, err := language.Parse(tag)
	if err != nil {
		return tag
	}
	self := loadCLDRSelfNames()
	name := self.selfName(t)
	if name == "" {
		return tag
	}
	base, _ := t.Base()
	region, conf := t.Region()
	if conf == language.Exact {
		if bt, err := language.Compose(base); err == nil && self.selfName(bt) == name {
			rname := loadCLDRLangNames().regionName(t, region)
			if rname == "" {
				rname = region.String()
			}
			name += " (" + rname + ")"
		}
	}
	out := strings.Clone(casing.UpperFirst(name))
	if len(tag) <= maxCLDRTag {
		cacheBounded(&langNameCache, &langNameSize, tag, out)
	}
	return out
}
