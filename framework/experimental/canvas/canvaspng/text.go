package canvaspng

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
	"unicode"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas"
	"golang.org/x/image/font"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
	"golang.org/x/text/unicode/norm"
)

// Font is a font file text can be drawn with.
type Font struct {
	// Family is the canvas.Family this file stands for, such as
	// canvas.BodyFont. "" stands for every family with no file of its own.
	Family canvas.Family
	// Weight is the file's weight, from 1 to 1000. 0 is 400.
	Weight int
	Italic bool
	// Data is a TrueType or OpenType font. Required.
	Data []byte
}

type face struct {
	*sfnt.Font
	ascent, descent float64 // of the line's box, in ems
	top, bottom     float64 // of the em box, in ems
}

type faces struct {
	fonts []Font
	read  map[int]*face
	buf   sfnt.Buffer
}

func (f *faces) find(want canvas.Font) (*face, error) {
	if want.Weight == 0 {
		want.Weight = 400
	}
	if want.Family == "" {
		want.Family = canvas.BodyFont
	}
	best, gap := -1, math.MaxInt
	for _, family := range []canvas.Family{want.Family, ""} {
		for i, file := range f.fonts {
			if file.Weight == 0 {
				file.Weight = 400
			}
			off := max(file.Weight-want.Weight, want.Weight-file.Weight)
			if file.Family == family && file.Italic == want.Italic && off < gap {
				best, gap = i, off
			}
		}
		if best >= 0 {
			return f.load(best)
		}
	}
	slant := ""
	if want.Italic {
		slant = "italic "
	}
	return nil, fmt.Errorf("canvaspng: the drawing has text in the %sfont %q: add a file for it to Options.Fonts", slant, want.Family)
}

func (f *faces) load(i int) (*face, error) {
	if got := f.read[i]; got != nil {
		return got, nil
	}
	data := f.fonts[i].Data
	parsed, err := sfnt.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("canvaspng: Options.Fonts[%d]: %w", i, err)
	}
	m, err := parsed.Metrics(&f.buf, perEm, font.HintingNone)
	if err != nil {
		return nil, fmt.Errorf("canvaspng: Options.Fonts[%d]: %w", i, err)
	}
	out := &face{Font: parsed, ascent: ems(m.Ascent), descent: ems(m.Descent)}
	up, down := out.ascent, out.descent
	if typoUp, typoDown, ok := typographic(data); ok {
		up, down = typoUp, typoDown
	}
	// The em box splits the font size as the font's ascent and descent do.
	out.top = up / (up + down)
	out.bottom = 1 - out.top
	if f.read == nil {
		f.read = map[int]*face{}
	}
	f.read[i] = out
	return out, nil
}

// perEm is the size to read glyphs at: an Int26_6 then holds 30 ems, to 1/65536.
const perEm = fixed.Int26_6(1024 << 6)

func ems(v fixed.Int26_6) float64 { return float64(v) / float64(perEm) }

func typographic(data []byte) (up, down float64, ok bool) {
	if len(data) < 12 {
		return 0, 0, false
	}
	for i := range int(binary.BigEndian.Uint16(data[4:])) {
		entry := 12 + 16*i
		if entry+16 > len(data) {
			break
		}
		at := uint64(binary.BigEndian.Uint32(data[entry+8:]))
		if string(data[entry:entry+4]) != "OS/2" || at+72 > uint64(len(data)) {
			continue
		}
		up = float64(int16(binary.BigEndian.Uint16(data[at+68:])))
		down = -float64(int16(binary.BigEndian.Uint16(data[at+70:])))
		return up, down, up > 0 && down >= 0
	}
	return 0, 0, false
}

// scripts run left to right, with no joined, stacked or reordered letters.
var scripts = []*unicode.RangeTable{
	unicode.Latin, unicode.Greek, unicode.Cyrillic, unicode.Armenian, unicode.Georgian,
	unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul, unicode.Bopomofo, unicode.Common,
}

type glyph struct {
	at    float64
	index sfnt.GlyphIndex
}

const maxText = 10_000

func (f *faces) layout(face *face, text string) (line []glyph, width float64, err error) {
	if n := utf8.RuneCountInString(text); n > maxText {
		return nil, 0, fmt.Errorf("canvaspng: a text of %d characters: the limit is %d", n, maxText)
	}
	var last sfnt.GlyphIndex
	for _, r := range norm.NFC.String(text) {
		if unseen(r) {
			continue
		}
		index, err := f.index(face, r, text)
		if err != nil {
			return nil, 0, err
		}
		if len(line) > 0 {
			kern, err := face.Kern(&f.buf, last, index, perEm, font.HintingNone)
			if err != nil && !errors.Is(err, sfnt.ErrNotFound) {
				return nil, 0, fmt.Errorf("canvaspng: %w", err)
			}
			width += ems(kern)
		}
		line = append(line, glyph{width, index})
		advance, err := face.GlyphAdvance(&f.buf, index, perEm, font.HintingNone)
		if err != nil {
			return nil, 0, fmt.Errorf("canvaspng: %w", err)
		}
		width += ems(advance)
		last = index
	}
	return line, width, nil
}

func unseen(r rune) bool {
	switch r {
	case '\u00ad', '\u034f', '\u200b', '\u200c', '\u200d', '\u200e', '\u2060', '\ufeff':
		return true
	}
	return false
}

func (f *faces) index(face *face, r rune, text string) (sfnt.GlyphIndex, error) {
	switch r {
	case '\t', '\n', '\f', '\r', '\v':
		r = ' '
	}
	if !unicode.In(r, scripts...) {
		return 0, fmt.Errorf("canvaspng: cannot draw %q in %q: its script needs letters joined, stacked or set right to left", r, text)
	}
	index, err := face.GlyphIndex(&f.buf, r)
	if err != nil {
		return 0, fmt.Errorf("canvaspng: %w", err)
	}
	if index == 0 {
		return 0, fmt.Errorf("canvaspng: the font has no %q, which %q uses", r, text)
	}
	return index, nil
}

func (f *faces) outline(p *path, face *face, m matrix, g glyph, views []box) error {
	shape, err := face.LoadGlyph(&f.buf, g.index, perEm, nil)
	if err != nil {
		return fmt.Errorf("canvaspng: %w", err)
	}
	at := func(v fixed.Point26_6) point { return m.at(g.at+ems(v.X), ems(v.Y)) }
	b := shape.Bounds()
	if !slices.ContainsFunc(views, boxOf(polygon{at(b.Min), at(b.Max), at(fixed.Point26_6{X: b.Min.X, Y: b.Max.Y}), at(fixed.Point26_6{X: b.Max.X, Y: b.Min.Y})}).meets) {
		return nil
	}
	for _, part := range shape {
		switch part.Op {
		case sfnt.SegmentOpMoveTo:
			p.close()
			p.moveTo(at(part.Args[0]))
		case sfnt.SegmentOpLineTo:
			p.lineTo(at(part.Args[0]))
		case sfnt.SegmentOpQuadTo:
			p.quadTo(at(part.Args[0]), at(part.Args[1]))
		case sfnt.SegmentOpCubeTo:
			p.curveTo(at(part.Args[0]), at(part.Args[1]), at(part.Args[2]))
		}
	}
	p.close()
	return nil
}

func (f *face) baseline(b canvas.Baseline) float64 {
	switch b {
	case canvas.TopBaseline:
		return -f.top
	case canvas.HangingBaseline:
		return -0.8 * f.ascent
	case canvas.MiddleBaseline:
		return (f.bottom - f.top) / 2
	case canvas.IdeographicBaseline:
		return f.descent
	case canvas.BottomBaseline:
		return f.bottom
	}
	return 0
}
