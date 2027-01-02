package contentui_test

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/content"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/contentui"
	"github.com/DonaldMurillo/gofastr/internal/renderdiag"
)

var article = contentui.New(contentui.Config{
	Blocks: []contentui.Block{
		{
			Name: "product_card",
			Fields: []schema.Field{
				{Name: "sku", Type: schema.String, Required: true},
				{Name: "size", Type: schema.Enum, Values: []string{"small", "large"}, Default: "small"},
				{Name: "photo", Type: schema.Image},
			},
			Render: func(c contentui.Context) (render.HTML, error) {
				switch c.String("sku") {
				case "GONE":
					return "", errors.New("no such product")
				case "BOOM":
					panic("boom")
				}
				return render.Tag("section", map[string]string{"data-size": c.String("size")}, render.Text(c.String("sku"))), nil
			},
		},
		{Name: "aside", Text: true, Blocks: true, Render: func(c contentui.Context) (render.HTML, error) {
			return render.Tag("section", nil, render.Tag("h2", nil, c.Text), c.Blocks), nil
		}},
	},
	Marks: []contentui.Mark{{Name: "term", Fields: []schema.Field{{Name: "id", Type: schema.String, Required: true}}, Render: func(c contentui.Context) (render.HTML, error) {
		return render.Tag("dfn", map[string]string{"id": c.String("id")}, c.Text), nil
	}}},
	Without: []string{content.Underline, content.Columns},
})

func doc(t *testing.T, blocks string) content.Document {
	t.Helper()
	d, err := content.Parse([]byte(`{"blocks":[` + blocks + `]}`))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestCheckNamesWhatIsWrong(t *testing.T) {
	good := `{"type":"product_card","props":{"sku":"A"}},{"type":"paragraph","text":[{"text":"x","marks":[{"type":"term","props":{"id":"t"}}]}]},{"type":"callout","blocks":[{"type":"product_card","props":{"sku":"B","photo":"/a.png"}}]}`
	if err := article.Check(doc(t, good)); err != nil {
		t.Errorf("a good document: %v", err)
	}
	if err := article.Check(content.Document{Blocks: []content.Block{{Type: content.Callout, Props: map[string]any{"title": "  "}}}}); err != nil {
		t.Errorf("blank callout should pass Check and drop on Normalize: %v", err)
	}
	for name, c := range map[string]struct{ blocks, want string }{
		"string heading":           {`{"type":"heading","props":{"level":"4"},"text":[{"text":"x"}]}`, "level"},
		"string open":              {`{"type":"toggle","props":{"summary":"t","open":"true"}}`, "open"},
		"numeric open":             {`{"type":"toggle","props":{"summary":"t","open":1}}`, "open"},
		"an unknown block":         {`{"type":"video"}`, "block 1 (video) is not a block this content allows"},
		"a block it goes without":  {`{"type":"columns"}`, "block 1 (columns) is not a block this content allows"},
		"a mark it goes without":   {`{"type":"paragraph","text":[{"text":"x","marks":[{"type":"underline"}]}]}`, "has underline text, which this content does not allow"},
		"a missing property":       {`{"type":"divider"},{"type":"callout","blocks":[{"type":"product_card"}]}`, "block 2.1 (product_card) sku is required"},
		"a value outside the list": {`{"type":"product_card","props":{"sku":"A","size":"huge"}}`, "size must be one of"},
		"an unknown property":      {`{"type":"product_card","props":{"sku":"A","colour":"red"}}`, `has a property "colour" it does not know`},
		"a mark's property":        {`{"type":"paragraph","text":[{"text":"x","marks":[{"type":"term"}]}]}`, "term id is required"},
		"a script link":            {`{"type":"paragraph","text":[{"text":"x","marks":[{"type":"link","props":{"href":"javascript:alert(1)"}}]}]}`, "link is not an address"},
		"a script image":           {`{"type":"image","props":{"src":"javascript:alert(1)"}}`, "src is not an address"},
		"an app block's image":     {`{"type":"product_card","props":{"sku":"A","photo":"javascript:alert(1)"}}`, "photo is not an address"},
		"a heading level":          {`{"type":"heading","props":{"level":9},"text":[{"text":"x"}]}`, "level must be at most 6"},
		"text where none goes":     {`{"type":"divider","text":[{"text":"x"}]}`, "holds text, which it has no place for"},
		"blocks where none go":     {`{"type":"divider","blocks":[{"type":"divider"}]}`, "holds blocks, which it has no place for"},
		"a loose list item":        {`{"type":"list_item"}`, "can only be in a list"},
		"a paragraph in a list":    {`{"type":"list","props":{"style":"bullet"},"blocks":[{"type":"paragraph","text":[{"text":"x"}]}]}`, "holds only list_item"},
		"a card in a quote":        {`{"type":"quote","blocks":[{"type":"product_card","props":{"sku":"A"}}]}`, "cannot go in a quote"},
		"many":                     {strings.TrimSuffix(strings.Repeat(`{"type":"video"},`, 9), ","), "and 4 more"},
	} {
		if err := article.Check(doc(t, c.blocks)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", name, err, c.want)
		}
	}
}

func TestRenderPutsComponentsBetweenTheText(t *testing.T) {
	d := doc(t, `{"type":"heading","props":{"level":1},"text":[{"text":"Bread"}]},
		{"type":"paragraph","text":[{"text":"A "},{"text":"starter","marks":[{"type":"term","props":{"id":"s"}}]}]},
		{"type":"product_card","props":{"sku":"RYE"}},
		{"type":"toggle","props":{"summary":"Why?"},"blocks":[{"type":"paragraph","text":[{"text":"Flavour"}]}]},
		{"type":"aside","text":[{"text":"Note","marks":[{"type":"bold"}]}],"blocks":[{"type":"code","props":{"language":"go","meta":"title=\"a.go\""},"text":[{"text":"x := 1"}]}]},
		{"type":"paragraph","text":[{"text":"End"}]}`)
	out := string(article.Render(context.Background(), d, contentui.Options{TopLevel: 2, IDPrefix: "a-"}))
	at := 0
	for _, want := range []string{
		`data-cui-comp="ui-layout"`, `data-cui-comp="ui-markdown"`, `<h2 id="a-bread">Bread</h2>`, `<dfn id="s">starter</dfn>`, `</div>`,
		`<section data-size="small">RYE</section>`, `<details`, `Why?`, `Flavour`, `<section><h2><strong>Note</strong></h2>`, `data-cui-comp="ui-code-block"`, `a.go`, `<p>End</p>`,
	} {
		i := strings.Index(out[at:], want)
		if i < 0 {
			t.Fatalf("no %q after byte %d of\n%s", want, at, out)
		}
		at += i
	}
}

func FuzzCheckedRender(f *testing.F) {
	f.Add(`{"type":"callout"}`)
	f.Add(`{"type":"callout","blocks":[{"type":"product_card","props":{"sku":"BOOM"}}]}`)
	f.Add(`{"type":"toggle","props":{"summary":"More"}}`)
	f.Fuzz(func(t *testing.T, block string) {
		var d content.Document
		if d.UnmarshalJSON([]byte(`{"blocks":[`+block+`]}`)) == nil && article.Check(d) == nil {
			article.Render(t.Context(), d, contentui.Options{})
		}
	})
}

func TestLegacyCallouts(t *testing.T) {
	for _, tc := range []struct{ block, report string }{
		{`{"type":"callout"}`, ""},
		{`{"type":"callout","props":{"title":"x","variant":"old"}}`, "callout"},
		{`{"type":"callout","blocks":[{"type":"product_card","props":{"sku":"BOOM"}}]}`, "product_card"},
	} {
		t.Run(tc.report, func(t *testing.T) {
			var reports []string
			ctx := renderdiag.WithObserver(t.Context(), func(s string) { reports = append(reports, s) })
			d := doc(t, tc.block+`,{"type":"paragraph","text":[{"text":"after"}]}`)
			if out := article.Render(ctx, d, contentui.Options{}); !strings.Contains(string(out), "after") {
				t.Error(out)
			}
			if tc.report == "" && len(reports) != 0 || tc.report != "" && (len(reports) != 1 || !strings.Contains(reports[0], tc.report)) {
				t.Error(reports)
			}
		})
	}
}

func TestAFailingBlockCostsOnlyItself(t *testing.T) {
	for _, sku := range []string{"GONE", "BOOM"} {
		var reports []string
		ctx := renderdiag.WithObserver(context.Background(), func(s string) { reports = append(reports, s) })
		d := doc(t, `{"type":"paragraph","text":[{"text":"before"}]},{"type":"product_card","props":{"sku":"`+sku+`"}},{"type":"paragraph","text":[{"text":"after"}]}`)
		out := string(article.Render(ctx, d, contentui.Options{}))
		if !strings.Contains(out, "before") || !strings.Contains(out, "after") || strings.Contains(out, "boom") || strings.Contains(out, "no such product") {
			t.Errorf("%s: %s", sku, out)
		}
		if len(reports) != 1 || !strings.Contains(reports[0], "product_card") {
			t.Errorf("%s was reported as %q", sku, reports)
		}
	}
}

func TestABlockTheCodeNoLongerHasIsLeftOut(t *testing.T) {
	d := doc(t, `{"type":"video","props":{"src":"/v"}},{"type":"columns"},{"type":"list_item"},{"type":"paragraph","text":[{"text":"x","marks":[{"type":"glow"}]}]}`)
	if out := string(article.Render(context.Background(), d, contentui.Options{})); strings.Contains(out, "video") || !strings.Contains(out, "<p>x</p>") {
		t.Error(out)
	}
}

func TestDrawingAStandardBlockAnotherWay(t *testing.T) {
	set := contentui.New(contentui.Config{Blocks: []contentui.Block{{Name: content.Image, Render: func(c contentui.Context) (render.HTML, error) {
		return render.Tag("picture", nil, render.Text(c.String("src"))), nil
	}}}})
	out := string(set.Render(context.Background(), doc(t, `{"type":"quote","blocks":[{"type":"image","props":{"src":"/a.png"}}]}`), contentui.Options{}))
	if !strings.Contains(out, "<picture>/a.png</picture>") {
		t.Error(out)
	}
}

func TestABlockReadsADefaultAsItReadsAStoredValue(t *testing.T) {
	type size string
	var seen contentui.Context
	fields := []schema.Field{
		{Name: "count", Type: schema.Int, Default: 3},
		{Name: "id", Type: schema.Int, Default: int64(1<<60 + 1)},
		{Name: "size", Type: schema.Enum, Values: []string{"small", "large"}, Default: size("large")},
		{Name: "open", Type: schema.Bool, Default: true},
	}
	set := contentui.New(contentui.Config{Blocks: []contentui.Block{{Name: "x", Fields: fields, Render: func(c contentui.Context) (render.HTML, error) {
		seen = c
		return "", nil
	}}}})
	if fields[0].Default != 3 {
		t.Errorf("New changed the app's own field to %#v", fields[0].Default)
	}
	var props []map[string]any
	for name, d := range map[string]content.Document{
		"left out":    doc(t, `{"type":"x"}`),
		"stored":      doc(t, `{"type":"x","props":{"count":3,"id":1152921504606846977,"size":"large","open":true}}`),
		"built in Go": {Blocks: []content.Block{{Type: "x", Props: map[string]any{"count": int64(3), "id": int64(1<<60 + 1), "size": size("large")}}}},
	} {
		if err := set.Check(d.Normalize()); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		set.Render(context.Background(), d, contentui.Options{})
		if seen.Int("count") != 3 || strconv.IntSize == 64 && int64(seen.Int("id")) != 1<<60+1 || seen.String("size") != "large" || !seen.Bool("open") {
			t.Errorf("%s: %#v", name, seen.Props)
		}
		if props = append(props, seen.Props); !reflect.DeepEqual(props[0], seen.Props) {
			t.Errorf("%s: %#v is not %#v", name, seen.Props, props[0])
		}
	}
	if n := (contentui.Context{Props: map[string]any{"count": 3}}).Int("count"); n != 3 {
		t.Errorf("a Context made by hand reads %d", n)
	}
}

func TestCatalogDescribesTheBlocksAndMarks(t *testing.T) {
	blocks, marks := map[string]contentui.BlockInfo{}, map[string]contentui.MarkInfo{}
	catalog := article.Catalog()
	for _, b := range catalog.Blocks {
		blocks[b.Name] = b
	}
	for _, m := range catalog.Marks {
		marks[m.Name] = m
	}
	card := blocks["product_card"]
	if card.Label != "Product card" || !card.Own || blocks["paragraph"].Own || blocks["columns"].Name != "" {
		t.Errorf("%+v", blocks)
	}
	if term := marks["term"]; term.Label != "Term" || !term.Own || marks["bold"].Name == "" || marks["bold"].Own || marks["underline"].Name != "" {
		t.Errorf("%+v", marks)
	}
	if first, last := catalog.Marks[0].Name, catalog.Marks[len(catalog.Marks)-1].Name; first != content.Link || last != "term" {
		t.Errorf("the marks go from %s to %s", first, last)
	}
	for _, want := range []string{`"required":["sku"]`, `"enum":["small","large"]`, `"required":["id"]`, `"x-order":["src","alt","title","width","height","href"]`, `"x-order":[]`} {
		if js := article.CatalogJSON(); !strings.Contains(js, want) {
			t.Errorf("no %s in %s", want, js)
		}
	}
}

func TestNewRefusesWhatCouldNotWork(t *testing.T) {
	draw := func(contentui.Context) (render.HTML, error) { return "", nil }
	for name, cfg := range map[string]contentui.Config{
		"no Render":          {Blocks: []contentui.Block{{Name: "x"}}},
		"no name":            {Blocks: []contentui.Block{{Render: draw}}},
		"two of one name":    {Blocks: []contentui.Block{{Name: "x", Render: draw}, {Name: "x", Render: draw}}},
		"a typo in Without":  {Without: []string{"colums"}},
		"new standard rules": {Blocks: []contentui.Block{{Name: content.Image, Render: draw, Text: true}}},
		"drawn and without":  {Blocks: []contentui.Block{{Name: content.Image, Render: draw}}, Without: []string{content.Image}},
		"a hidden field":     {Blocks: []contentui.Block{{Name: "x", Render: draw, Fields: []schema.Field{{Name: "a", Hidden: true}}}}},
		"a field's API name": {Blocks: []contentui.Block{{Name: "x", Render: draw, Fields: []schema.Field{{Name: "a", WireName: "b"}}}}},
		"two of one field":   {Blocks: []contentui.Block{{Name: "x", Render: draw, Fields: []schema.Field{{Name: "a"}, {Name: "a"}}}}},
		"a field's name":     {Blocks: []contentui.Block{{Name: "x", Render: draw, Fields: []schema.Field{{Name: "a b"}}}}},
		"a string integer":   {Blocks: []contentui.Block{{Name: "x", Render: draw, Fields: []schema.Field{{Name: "n", Type: schema.Int, Default: "4"}}}}},
		"a wrong default":    {Blocks: []contentui.Block{{Name: "x", Render: draw, Fields: []schema.Field{{Name: "a", Type: schema.Int, Default: "many"}}}}},
		"a mark's default":   {Marks: []contentui.Mark{{Name: "x", Render: draw, Fields: []schema.Field{{Name: "a", Type: schema.Enum, Values: []string{"b"}, Default: "c"}}}}},
		"a standard mark":    {Marks: []contentui.Mark{{Name: content.Bold, Render: draw}}},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s was accepted", name)
				}
			}()
			contentui.New(cfg)
		}()
	}
}
