package contentui

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/content"
	"github.com/DonaldMurillo/gofastr/core/schema"
)

// maxProblems is how many problems one error lists.
const maxProblems = 5

// Check reports what in d this set does not allow: a block or mark it does
// not have, a property that is unknown or breaks its field's rules, an
// address a page may not carry, or a block where it cannot go.
func (s *Set) Check(d content.Document) error {
	if err := d.Check(); err != nil {
		return err
	}
	c := checker{set: s}
	c.blocks(d.Blocks, "", "")
	if len(c.problems) == 0 {
		return nil
	}
	more := ""
	if n := len(c.problems) - maxProblems; n > 0 {
		c.problems, more = c.problems[:maxProblems], fmt.Sprintf("; and %d more", n)
	}
	return errors.New(strings.Join(c.problems, "; ") + more)
}

type checker struct {
	set      *Set
	problems []string
}

func (c *checker) add(where, format string, args ...any) {
	c.problems = append(c.problems, where+" "+fmt.Sprintf(format, args...))
}

// The one parent each part may have, and the one kind of part each parent holds.
var parts = map[string]string{
	content.ListItem: content.List, content.TableRow: content.Table, content.TableCell: content.TableRow, content.Column: content.Columns,
}

func holdsOnly(parent string) string {
	for part, of := range parts {
		if of == parent {
			return part
		}
	}
	return ""
}

// inProse reports whether a block is drawn inside the running text. Lists,
// quotes and table cells hold only these.
func inProse(name string) bool {
	_, standard := content.StandardBlock(name)
	return standard && name != content.Callout && name != content.Toggle && name != content.Columns && name != content.Column
}

func (c *checker) blocks(blocks []content.Block, parent, path string) {
	for i := range blocks {
		b := &blocks[i]
		where := fmt.Sprintf("block %s%d (%s)", path, i+1, b.Type)
		c.place(b, parent, where)
		if def := c.set.blocks[b.Type]; def != nil {
			c.props(where, def.Fields, b.Props)
			c.holds(def, b, where)
			c.addresses(where, def.Fields, b)
		} else {
			c.add(where, "is not a block this content allows")
		}
		c.marks(b.Text, where)
		c.blocks(b.Blocks, b.Type, fmt.Sprintf("%s%d.", path, i+1))
	}
}

func (c *checker) place(b *content.Block, parent, where string) {
	want, only := parts[b.Type], holdsOnly(parent)
	switch {
	case want != "" && want != parent:
		c.add(where, "can only be in a %s", want)
	case only != "" && only != b.Type:
		c.add(where, "is in a %s, which holds only %s blocks", parent, only)
	case (parent == content.ListItem || parent == content.Quote || parent == content.TableCell) && !inProse(b.Type):
		c.add(where, "cannot go in a %s", parent)
	}
}

func (c *checker) holds(def *Block, b *content.Block, where string) {
	if b.Type == content.Callout {
		title, _ := b.Props["title"].(string)
		if strings.TrimSpace(title) == "" && (content.Document{Blocks: b.Blocks}).Empty() {
			c.add(where, "needs a title or child blocks")
		}
	}
	if b.Type == content.TableCell && b.Props["headerAxis"] != nil && b.Props["header"] != true {
		c.add(where, "only a header has a headerAxis")
	}
	if len(b.Text) > 0 && !def.Text {
		c.add(where, "holds text, which it has no place for")
	}
	if len(b.Blocks) > 0 && !def.Blocks {
		c.add(where, "holds blocks, which it has no place for")
	}
}

func (c *checker) marks(spans []content.Span, where string) {
	for _, span := range spans {
		for _, m := range span.Marks {
			def := c.set.marks[m.Type]
			if def == nil {
				c.add(where, "has %s text, which this content does not allow", m.Type)
				continue
			}
			c.props(where+" "+m.Type, def.Fields, m.Props)
			if m.Type == content.Link {
				c.address(where+" link", m.Props["href"], urlsafe.Anchor)
			}
		}
	}
}

func (c *checker) props(where string, fields []schema.Field, props map[string]any) {
	for _, name := range slices.Sorted(maps.Keys(props)) {
		if !slices.ContainsFunc(fields, func(f schema.Field) bool { return f.Name == name }) {
			c.add(where, "has a property %q it does not know", name)
		}
	}
	for _, f := range fields {
		if !propertyType(f, props[f.Name]) {
			c.add(where, "%s must be a JSON %s", f.Name, schema.FieldTypeLabel(f.Type, true))
		}
	}
	res := schema.ValidateAll(schema.Schema{Fields: fields}, props)
	for _, name := range slices.Sorted(maps.Keys(res.Errors)) {
		for _, v := range res.Errors[name] {
			c.add(where, "%s %s", name, v.Error())
		}
	}
}

// Schema accepts form spellings too. A property must keep its type in JSON.
func propertyType(f schema.Field, v any) bool {
	if v == nil {
		return true
	}
	switch f.Type {
	case schema.Int, schema.Float:
		_, text := v.(string)
		return !text
	case schema.Bool:
		_, ok := v.(bool)
		return ok
	default:
		return true
	}
}

func (c *checker) addresses(where string, fields []schema.Field, b *content.Block) {
	if b.Type == content.Image {
		c.address(where+" src", b.Props["src"], urlsafe.ImageSource)
		c.address(where+" href", b.Props["href"], urlsafe.Anchor)
	}
	for _, f := range fields {
		if ref, _ := b.Props[f.Name].(string); ref != "" && (f.Type == schema.Image || f.Type == schema.File) && !urlsafe.Media(ref) {
			c.add(where, "%s is not an address a page may carry", f.Name)
		}
	}
}

func (c *checker) address(where string, v any, p urlsafe.Policy) {
	if s, ok := v.(string); ok && s != "" && !urlsafe.OK(s, p) {
		c.add(where, "is not an address a page may carry")
	}
}
