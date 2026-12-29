package content

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
	"github.com/DonaldMurillo/gofastr/internal/jsonstorable"
)

// Version is the version Marshal writes. Parse refuses a higher one.
const Version = 1

// MaxDepth is how deep blocks nest; Check refuses a deeper document.
const MaxDepth = 48

// The standard block types. Each converter in this package tree and
// contentui's default set know them.
const (
	Paragraph = "paragraph"  // Text; align
	Heading   = "heading"    // Text; level 1 to 6, align
	List      = "list"       // list_item blocks; style bullet, number or check, start
	ListItem  = "list_item"  // blocks; checked
	Quote     = "quote"      // blocks
	Code      = "code"       // Text without marks; language, meta
	Divider   = "divider"    // nothing
	Image     = "image"      // Text is the caption; src, alt, title, width, height, href
	Table     = "table"      // table_row blocks
	TableRow  = "table_row"  // table_cell blocks
	TableCell = "table_cell" // blocks; header, headerAxis, colspan, rowspan, align
	Callout   = "callout"    // blocks; variant, title
	Toggle    = "toggle"     // blocks; summary, open
	Columns   = "columns"    // column blocks
	Column    = "column"     // blocks
)

// The standard marks. Link carries href and title.
const (
	Link        = "link"
	Bold        = "bold"
	Italic      = "italic"
	Underline   = "underline"
	Strike      = "strike"
	Highlight   = "highlight"
	Subscript   = "subscript"
	Superscript = "superscript"
	InlineCode  = "code"
)

var standardProps = map[string][]string{
	Paragraph: {"align"}, Heading: {"level", "align"}, List: {"style", "start"}, ListItem: {"checked"}, Quote: nil,
	Code: {"language", "meta"}, Divider: nil, Image: {"src", "alt", "title", "width", "height", "href"},
	Table: nil, TableRow: nil, TableCell: {"header", "headerAxis", "colspan", "rowspan", "align"},
	Callout: {"variant", "title"}, Toggle: {"summary", "open"}, Columns: nil, Column: nil,
}

// StandardBlock reports whether name is one of the standard block types, and
// the names of the properties it has.
func StandardBlock(name string) (props []string, ok bool) {
	props, ok = standardProps[name]
	return slices.Clone(props), ok
}

// StandardMark reports whether name is one of the standard marks.
func StandardMark(name string) bool { return slices.Contains(markOrder, name) }

// Document is a whole piece of content.
type Document struct {
	Blocks []Block
}

// Block is one block: a paragraph, an image, or one an app wrote.
type Block struct {
	Type   string         `json:"type"`
	Props  map[string]any `json:"props,omitempty"`
	Text   []Span         `json:"text,omitempty"`
	Blocks []Block        `json:"blocks,omitempty"`
}

// Span is a run of text under the same marks. A newline is a line break.
type Span struct {
	Text  string `json:"text"`
	Marks []Mark `json:"marks,omitempty"`
}

// Mark is what applies to a Span: bold, a link, or one an app wrote.
type Mark struct {
	Type  string         `json:"type"`
	Props map[string]any `json:"props,omitempty"`
}

type wireDocument struct {
	Version int     `json:"version"`
	Blocks  []Block `json:"blocks"`
}

// MarshalJSON writes {"version":1,"blocks":[...]}.
func (d Document) MarshalJSON() ([]byte, error) {
	w := wireDocument{Version: Version, Blocks: d.Blocks}
	if w.Blocks == nil {
		w.Blocks = []Block{}
	}
	return marshal(w)
}

// UnmarshalJSON is Parse without its clean-up and Check.
func (d *Document) UnmarshalJSON(data []byte) error {
	if err := jsonstorable.Check(data); err != nil {
		return fmt.Errorf("content: %w", err)
	}
	var w wireDocument
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	dec.DisallowUnknownFields()
	if err := dec.Decode(&w); err != nil {
		return fmt.Errorf("content: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("content: something follows the document's JSON")
	}
	if w.Version > Version {
		return fmt.Errorf("content: saved as version %d, and this program reads up to %d", w.Version, Version)
	}
	if err := jsonexact.Settle(&w); err != nil {
		return fmt.Errorf("content: %w", err)
	}
	d.Blocks = w.Blocks
	return nil
}

// Parse reads a document's JSON, cleans it with Normalize and checks it
// with Check. Empty input and null are an empty document.
func Parse(data []byte) (Document, error) {
	if s := bytes.TrimSpace(data); len(s) == 0 || string(s) == "null" {
		return Document{}, nil
	}
	var d Document
	if err := d.UnmarshalJSON(data); err != nil {
		return Document{}, err
	}
	if err := d.Check(); err != nil {
		return Document{}, err
	}
	return d.Normalize(), nil
}

// Marshal is the document's JSON after Normalize: the same content is the
// same bytes, whichever editor it came from.
func (d Document) Marshal() ([]byte, error) { return d.Normalize().MarshalJSON() }

// Empty reports whether the document shows nothing.
func (d Document) Empty() bool { return len(d.Normalize().Blocks) == 0 }

// Equal reports whether two documents hold the same content.
func (d Document) Equal(o Document) bool {
	a, errA := d.Marshal()
	b, errB := o.Marshal()
	return errA == nil && errB == nil && bytes.Equal(a, b)
}

// Check refuses a document deeper than MaxDepth, a type or property name
// that is not a plain word, and text that is not UTF-8 or holds a NUL byte.
// It also rejects duplicate marks on a span and marks on code blocks.
// Which types a page can show is contentui's question.
func (d Document) Check() error { return checkBlocks(d.Blocks, 1) }

func checkBlocks(blocks []Block, depth int) error {
	if len(blocks) > 0 && depth > MaxDepth {
		return fmt.Errorf("content: blocks nest more than %d deep", MaxDepth)
	}
	for i := range blocks {
		b := &blocks[i]
		if err := checkName("block", b.Type); err != nil {
			return err
		}
		if err := checkProps(b.Type, b.Props); err != nil {
			return err
		}
		if err := checkText(b); err != nil {
			return err
		}
		if err := checkBlocks(b.Blocks, depth+1); err != nil {
			return err
		}
	}
	return nil
}

func checkText(b *Block) error {
	for _, s := range b.Text {
		if !textsafe.Storable(s.Text) {
			return fmt.Errorf("content: %s holds text that is not UTF-8 or has a NUL byte", b.Type)
		}
		if b.Type == Code && len(s.Marks) > 0 {
			return fmt.Errorf("content: code cannot contain marks: %w", ErrUnsupported)
		}
		if err := checkMarks(s.Marks); err != nil {
			return err
		}
	}
	return nil
}

func checkMarks(marks []Mark) error {
	seen := map[string]bool{}
	for _, m := range marks {
		if seen[m.Type] {
			return fmt.Errorf("content: duplicate mark %q: %w", m.Type, ErrUnsupported)
		}
		seen[m.Type] = true
		if err := checkName("mark", m.Type); err != nil {
			return err
		}
		if err := checkProps(m.Type, m.Props); err != nil {
			return err
		}
	}
	return nil
}

func checkProps(owner string, props map[string]any) error {
	for _, name := range slices.Sorted(maps.Keys(props)) {
		if err := checkName(owner+" property", name); err != nil {
			return err
		}
		if s, ok := props[name].(string); ok && !textsafe.Storable(s) {
			return fmt.Errorf("content: %s property %s is not UTF-8 or has a NUL byte", owner, name)
		}
	}
	return nil
}

func checkName(what, name string) error {
	if name == "" || len(name) > 64 {
		return fmt.Errorf("content: a %s name is 1 to 64 letters, digits, _ or -", what)
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return fmt.Errorf("content: %s name %q holds more than letters, digits, _ and -", what, name)
		}
	}
	return nil
}

// ErrUnsupported is what a Format's error wraps when the format has no
// place for something the document or the editor's data holds.
var ErrUnsupported = errors.New("not supported by this format")

func marshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}
