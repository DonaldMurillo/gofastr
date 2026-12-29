package content

import (
	"fmt"
)

const (
	blockAttr      = "data-content-block"
	alignPrefix    = "md-align-"
	langPrefix     = "language-"
	checkListClass = "fui-markdown__checks"
)

// Format converts one editor's data to a Document and back. An editor that
// has one works with every content field, whatever it is written in.
type Format interface {
	// Name is what a caller tags its data with, such as "lexical".
	Name() string
	// Decode reads the editor's data. It keeps a block or mark it does not
	// know under its own name, and returns an error wrapping ErrUnsupported
	// for content it cannot keep; it never leaves content out in silence.
	Decode(data []byte) (Document, error)
	// Encode writes the document as the editor's data, or returns an error
	// wrapping ErrUnsupported for a block the editor has no place for.
	Encode(d Document) ([]byte, error)
}

// Open encodes d for an editor and reads the result back. It returns an
// error wrapping ErrUnsupported when anything went missing on the way, so
// opening a document in an editor and saving it never loses content.
func Open(f Format, d Document) ([]byte, error) {
	switch f.(type) {
	case HTML, *HTML:
		return f.Encode(d)
	}
	data, err := f.Encode(d.Normalize())
	if err != nil {
		return nil, err
	}
	return verified(f, d, data)
}

func verified(f Format, d Document, data []byte) ([]byte, error) {
	back, err := f.Decode(data)
	if err != nil {
		return nil, fmt.Errorf("content: %s cannot read back what it wrote: %w", f.Name(), err)
	}
	if !back.Equal(d) {
		return nil, fmt.Errorf("content: %s would lose part of this document: %w", f.Name(), ErrUnsupported)
	}
	return data, nil
}

// JSON is the document's own format.
type JSON struct{}

// Name is "content".
func (JSON) Name() string { return "content" }

// Decode is Parse.
func (JSON) Decode(data []byte) (Document, error) { return Parse(data) }

// Encode is Marshal.
func (JSON) Encode(d Document) ([]byte, error) { return d.Marshal() }

// HTML is the format of an editor that saves HTML, and of pasted or
// imported pages. Decode keeps every word. It drops what is not content
// (scripts, styles, comments, class names) and refuses an element that
// shows something other than text, such as a video, with ErrUnsupported.
type HTML struct{}

// Name is "html".
func (HTML) Name() string { return "html" }

// Decode reads HTML.
func (HTML) Decode(data []byte) (Document, error) { return readHTML(string(data)) }

// Encode refuses anything lost in the HTML, including custom marks.
func (f HTML) Encode(d Document) ([]byte, error) {
	if err := d.Check(); err != nil {
		return nil, err
	}
	d = d.Normalize()
	r := NewRenderer(d, HTMLOptions{})
	r.editor = true
	return verified(f, d, []byte(r.Blocks(d.Blocks)))
}
