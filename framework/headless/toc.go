package headless

import (
	"strconv"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
)

const (
	PartTOCList Part = "toc-list"
	PartTOCItem Part = "toc-item"
	PartTOCLink Part = "toc-link"
)

// TOCItem is one entry.
type TOCItem struct {
	// ID is the heading's fragment id, without the #. Required.
	ID string
	// Label is the entry's visible text. Required.
	Label string
	// Level is the heading level, 1 to 6, naming the item's variant; 0 takes 2.
	Level int
}

// TableOfContentsProps configures the contents navigation.
type TableOfContentsProps struct {
	// Label names the landmark; empty takes Strings.TableOfContentsLabel.
	Label string
	// Items are the entries in document order. Required.
	Items []TOCItem
	// TargetSelector is the region whose headings mark the active entry; empty renders a static list.
	TargetSelector string

	ID         string
	ExtraAttrs html.Attrs

	Parts   Parts
	Strings *Strings
}

// TableOfContents renders the contents navigation.
func TableOfContents(p TableOfContentsProps, s Classes) render.HTML {
	ensureTOCBehavior()
	if len(p.Items) == 0 {
		panic("headless: TableOfContents requires Items — the server cannot promise a no-script contents list by inspecting a browser DOM it never sees; pass the headings you rendered")
	}
	if p.TargetSelector != "" {
		checkSelector("TableOfContents", "TargetSelector", p.TargetSelector)
	}
	w := p.Strings.readOnly()
	ids := make([]string, 0, len(p.Items))
	for _, it := range p.Items {
		checkFragmentID("TableOfContents item", "ID", it.ID)
		checkLabel("TableOfContents item with ID "+it.ID, "Label", it.Label)
		if it.Level < 0 || it.Level > 6 {
			panic("headless: TableOfContents item " + it.ID + " Level " + strconv.Itoa(it.Level) + " is not a heading level (1 to 6)")
		}
		ids = append(ids, it.ID)
	}
	checkNoDuplicateIDs("TableOfContents", ids)

	b := p.Parts.Box(s)
	own := Mark(putKV(rootAttrs(p.ExtraAttrs, p.ID, "aria-label"),
		"aria-label", orDefault(p.Label, w.TableOfContentsLabel), "data-hui-toc-target", p.TargetSelector,
	), "data-hui-toc")

	items := make([]render.HTML, 0, len(p.Items))
	for _, it := range p.Items {
		level := it.Level
		if level == 0 {
			level = 2
		}
		items = append(items, b.El("li", PartTOCItem, kv("class", s.Variant(PartTOCItem, "h"+strconv.Itoa(level))),
			b.El("a", PartTOCLink, kv("href", fragmentHref(it.ID)), render.Text(scrubControlBytes(it.Label)))))
	}
	return b.El("nav", PartRoot, own, b.El("ol", PartTOCList, Internal(nil), items...))
}

func registerSpec_toc_1() {
	registerBuiltin(Spec{
		Name:    "TableOfContents",
		Anatomy: []Part{PartRoot, PartTOCList, PartTOCItem, PartTOCLink},
		Hooks:   []string{"data-hui-toc", "data-hui-toc-target"},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return TableOfContents(TableOfContentsProps{Items: []TOCItem{{ID: "overview", Label: "Overview"}, {ID: "details", Label: "Details", Level: 3}}, TargetSelector: "main", Parts: parts}, s)
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("an observed contents list", "the entries are real links the server rendered, so the no-script reader gets the whole list, and the module only marks which entry is active",
					TableOfContents(TableOfContentsProps{Items: []TOCItem{{ID: "modeling", Label: "Modeling"}, {ID: "serving", Label: "Serving"}, {ID: "tuning", Label: "Tuning", Level: 3}}, TargetSelector: "main"}, s)),
				specCase("a static contents list", "with no target the links still work and nothing is marked — the active state is enhancement over a complete list, never the list's only source",
					TableOfContents(TableOfContentsProps{Items: []TOCItem{{ID: "one", Label: "One"}}}, s)),
				specCase("the unlabelled landmark names itself", "a contents navigation with no label of its own still names its landmark — the default word is the one Strings carries, so a translated page says it in the reader's language",
					TableOfContents(TableOfContentsProps{Items: []TOCItem{{ID: "one", Label: "One"}}}, s)),
			}
		},
	})
}
