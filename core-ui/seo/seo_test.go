package seo

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestEmptyReturnsNothing(t *testing.T) {
	got := string(Render())
	if got != "" {
		t.Errorf("expected empty render with no items, got: %s", got)
	}
}

func TestRenderSkipsNilThings(t *testing.T) {
	for _, tt := range []struct {
		name string
		item Thing
	}{
		{name: "nil interface"},
		{name: "typed nil pointer", item: (*Article)(nil)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := Render(tt.item); got != "" {
				t.Errorf("Render(%#v) = %q, want empty output", tt.item, got)
			}
			page, article := NewWebPage(), NewArticle()
			if got, want := Render(page, tt.item, &article), Render(page, &article); got != want {
				t.Errorf("Render with a nil item = %q, want %q", got, want)
			}
		})
	}
}

func TestEmitsLDJSONScript(t *testing.T) {
	got := string(Render(NewWebPage()))
	if !strings.Contains(got, `<script type="application/ld+json">`) {
		t.Errorf("expected <script type=\"application/ld+json\">, got: %s", got)
	}
	if !strings.Contains(got, `</script>`) {
		t.Errorf("expected closing </script>, got: %s", got)
	}
}

func TestOneScriptPerItem(t *testing.T) {
	got := string(Render(NewWebPage(), NewOrganization()))
	if c := strings.Count(got, `<script type="application/ld+json">`); c != 2 {
		t.Errorf("expected 2 script tags for 2 items, got %d: %s", c, got)
	}
}

func TestIncludesEnvelope(t *testing.T) {
	got := string(Render(NewArticle()))
	if !strings.Contains(got, `"@context":"https://schema.org"`) {
		t.Errorf("expected @context envelope, got: %s", got)
	}
	if !strings.Contains(got, `"@type":"Article"`) {
		t.Errorf("expected @type:\"Article\" envelope, got: %s", got)
	}
}

func TestEscapesClosingTag(t *testing.T) {
	// Adversarial payload: a value that contains "</script>" must not
	// terminate the script early. Encoded body should NOT contain the
	// raw close sequence.
	a := NewArticle()
	a.Headline = "Watch out for </script> injections"
	got := string(Render(a))
	// The raw </ inside the JSON body should be escaped to <\/ so the
	// real </script> close at the end is the only one.
	if c := strings.Count(got, "</script>"); c != 1 {
		t.Errorf("expected exactly 1 </script> (real close), got %d: %s", c, got)
	}
}

func TestBodyHoldsNoCloseTagOpener(t *testing.T) {
	a := NewArticle()
	a.Headline = "</script >, </SCRIPT/ and </style>"
	got := string(Render(a))
	if c := strings.Count(got, "</"); c != 1 {
		t.Errorf("want only the closing tag's </, got %d: %s", c, got)
	}
}

func TestArticleMarshalsFields(t *testing.T) {
	a := NewArticle()
	a.Headline = "Hello"
	a.Description = "World"
	a.URL = "/posts/hello"
	body, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	s := string(body)
	for _, want := range []string{`"@type":"Article"`, `"headline":"Hello"`, `"description":"World"`, `"url":"/posts/hello"`} {
		if !strings.Contains(s, want) {
			t.Errorf("expected %q in marshaled Article, got: %s", want, s)
		}
	}
}

func TestBreadcrumbPositions(t *testing.T) {
	bc := NewBreadcrumbList(
		BreadcrumbItem{Name: "Home", URL: "/"},
		BreadcrumbItem{Name: "Docs", URL: "/docs/"},
		BreadcrumbItem{Name: "Page", URL: "/docs/page"},
	)
	if len(bc.ItemListElement) != 3 {
		t.Fatalf("expected 3 items, got %d", len(bc.ItemListElement))
	}
	for i, it := range bc.ItemListElement {
		if it.Position != i+1 {
			t.Errorf("item %d: expected Position %d, got %d", i, i+1, it.Position)
		}
		if it.Type != "ListItem" {
			t.Errorf("item %d: expected @type ListItem, got %q", i, it.Type)
		}
	}
}

func TestFAQPageShape(t *testing.T) {
	faq := NewFAQPage(
		QA{Question: "Q1", Answer: "A1"},
		QA{Question: "Q2", Answer: "A2"},
	)
	body, _ := json.Marshal(faq)
	s := string(body)
	if !strings.Contains(s, `"@type":"FAQPage"`) {
		t.Errorf("expected FAQPage type, got: %s", s)
	}
	if !strings.Contains(s, `"@type":"Question"`) {
		t.Errorf("expected Question type, got: %s", s)
	}
	if !strings.Contains(s, `"@type":"Answer"`) {
		t.Errorf("expected Answer type, got: %s", s)
	}
	if !strings.Contains(s, `"Q1"`) || !strings.Contains(s, `"A2"`) {
		t.Errorf("expected Q1 and A2 in body, got: %s", s)
	}
}

func TestProductNestedOffer(t *testing.T) {
	p := NewProduct()
	p.Name = "Widget"
	o := NewOffer()
	o.Price = "9.99"
	o.PriceCurrency = "USD"
	p.Offers = &o
	body, _ := json.Marshal(p)
	s := string(body)
	if !strings.Contains(s, `"@type":"Product"`) {
		t.Errorf("expected Product @type, got: %s", s)
	}
	if !strings.Contains(s, `"@type":"Offer"`) {
		t.Errorf("expected nested Offer @type, got: %s", s)
	}
	if !strings.Contains(s, `"price":"9.99"`) {
		t.Errorf("expected offer price, got: %s", s)
	}
}

func TestWebsiteSearchAction(t *testing.T) {
	site := NewWebSite()
	site.Name = "Demo"
	act := NewSearchAction("/search?q={search_term_string}")
	site.PotentialAction = &act
	body, _ := json.Marshal(site)
	s := string(body)
	if !strings.Contains(s, `"@type":"SearchAction"`) {
		t.Errorf("expected SearchAction type, got: %s", s)
	}
	if !strings.Contains(s, `"query-input":"required name=search_term_string"`) {
		t.Errorf("expected canonical query-input shape, got: %s", s)
	}
}

func TestPayloadIsValidJSON(t *testing.T) {
	// The JSON payload between the open and close tags must parse.
	out := string(Render(NewArticle()))
	open := `<script type="application/ld+json">`
	close := `</script>`
	i := strings.Index(out, open) + len(open)
	j := strings.Index(out, close)
	if i < len(open) || j < 0 || j <= i {
		t.Fatalf("could not locate JSON-LD payload: %s", out)
	}
	payload := out[i:j]
	// Un-escape the </ that the renderer escaped to be safe inside <script>.
	payload = strings.ReplaceAll(payload, `<\/`, "</")
	var v map[string]any
	if err := json.Unmarshal([]byte(payload), &v); err != nil {
		t.Fatalf("payload is not valid JSON: %v\npayload=%s", err, payload)
	}
}

func TestWebApplicationShape(t *testing.T) {
	app := NewWebApplication()
	app.Name = "Barcode Generator"
	app.URL = "https://example.com/tool"
	app.ApplicationCategory = "UtilitiesApplication"
	app.Offers = &Offer{base: newBase("Offer"), Price: "0", PriceCurrency: "USD"}
	out := string(Render(app))
	for _, want := range []string{
		`"@type":"WebApplication"`,
		`"operatingSystem":"Web"`, // NewWebApplication default
		`"applicationCategory":"UtilitiesApplication"`,
		`"offers":{`,
		`"price":"0"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("WebApplication JSON-LD missing %s:\n%s", want, out)
		}
	}
}

func TestRenderSkipsAbsentItems(t *testing.T) {
	var absent *Product
	page := NewWebPage()
	if got, want := Render(nil, page, absent), Render(page); got != want {
		t.Errorf("Render = %q, want %q", got, want)
	}
}

func TestNewSchemaTypesShape(t *testing.T) {
	author := NewPerson()
	author.Name = "Ada Lovelace"
	author.URL = "https://example.com/ada"
	author.JobTitle = "Principal Engineer"
	author.Email = "ada@example.com"
	author.Description = "Author and systems engineer"
	author.Image = "https://example.com/ada.jpg"
	author.SameAs = []string{"https://github.com/ada", "https://linkedin.com/in/ada"}

	bp := NewBlogPosting()
	bp.Headline = "Zero-Bundler Go Web Apps"
	bp.URL = "https://example.com/blog/zero-bundler"
	bp.MainEntityOfPage = "https://example.com/blog/zero-bundler"
	bp.DatePublished = "2026-12-23"
	bp.Author = &author
	bp.Keywords = []string{"go", "ssr"}

	svc := NewService()
	svc.Name = "Architecture Review"
	svc.ServiceType = "Consulting"
	svc.AreaServed = "Worldwide"
	org := NewOrganization()
	org.Name = "Acme"
	svc.Provider = &org

	ps := NewProfessionalService()
	ps.Name = "Acme Advisory"
	ps.Email = "hello@acme.example"
	ps.Telephone = "+1-555-0100"
	ps.PriceRange = "$$$"
	ps.SameAs = []string{"https://github.com/acme"}

	sw := NewSoftwareApplication()
	sw.Name = "GoFastr"
	sw.ApplicationCategory = "DeveloperApplication"
	sw.OperatingSystem = "Linux, macOS, Windows"
	sw.SoftwareVersion = "1.0.0"
	sw.CodeRepository = "https://github.com/example/gofastr"
	sw.ProgrammingLanguage = "Go"
	sw.License = "https://opensource.org/licenses/MIT"
	sw.Author = &author

	cp := NewCollectionPage()
	cp.Name = "Portfolio"
	cp.URL = "https://example.com/portfolio"

	ap := NewAboutPage()
	ap.Name = "About"
	ap.URL = "https://example.com/about"

	ctp := NewContactPage()
	ctp.Name = "Contact"
	ctp.URL = "https://example.com/contact"

	out := string(Render(bp, svc, ps, sw, cp, ap, ctp))
	for _, want := range []string{
		`"@type":"BlogPosting"`,
		`"jobTitle":"Principal Engineer"`,
		`"email":"ada@example.com"`,
		`"sameAs":["https://github.com/ada","https://linkedin.com/in/ada"]`,
		`"mainEntityOfPage":"https://example.com/blog/zero-bundler"`,
		`"keywords":["go","ssr"]`,
		`"@type":"Service"`,
		`"serviceType":"Consulting"`,
		`"@type":"ProfessionalService"`,
		`"priceRange":"$$$"`,
		`"@type":"SoftwareApplication"`,
		`"codeRepository":"https://github.com/example/gofastr"`,
		`"programmingLanguage":"Go"`,
		`"@type":"CollectionPage"`,
		`"@type":"AboutPage"`,
		`"@type":"ContactPage"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("Render missing %s:\n%s", want, out)
		}
	}
}

func TestScrubsUnsafeURLsInNewTypesAndSameAs(t *testing.T) {
	origSameAs := []string{
		"https://github.com/safe",
		"javascript:alert(1)",
		"data:text/html,<script>x</script>",
		"//evil.example/hijack",
		"https://example.com/profile",
	}
	p := NewPerson()
	p.Name = "Test </script> User"
	p.URL = "javascript:alert(1)"
	p.Image = "data:text/html,boom"
	p.SameAs = origSameAs

	bp := NewBlogPosting()
	bp.Headline = "Post"
	bp.MainEntityOfPage = "javascript:alert(2)"
	bp.Author = &p

	sw := NewSoftwareApplication()
	sw.Name = "App"
	sw.CodeRepository = "file:///etc/passwd"
	sw.License = "javascript:alert(3)"

	ps := NewProfessionalService()
	ps.Name = "AllUnsafe"
	ps.SameAs = []string{"javascript:alert(4)", "blob:https://evil.example/x"}

	out := string(Render(bp, sw, ps))
	for _, bad := range []string{
		"javascript:",
		"data:text/html",
		"//evil.example",
		"file:///etc/passwd",
		"blob:https://evil.example",
	} {
		if strings.Contains(out, bad) {
			t.Errorf("SECURITY: Render emitted unsafe URL %q:\n%s", bad, out)
		}
	}
	if !strings.Contains(out, `"sameAs":["https://github.com/safe","https://example.com/profile"]`) {
		t.Errorf("safe SameAs entries lost:\n%s", out)
	}
	if strings.Contains(out, `"AllUnsafe","sameAs"`) {
		t.Errorf("all-unsafe SameAs slice should be omitted:\n%s", out)
	}
	// Closing script tags in text must be neutralized.
	if got := strings.Count(out, "</script>"); got != 3 {
		t.Errorf("expected exactly 3 real </script> closers, got %d:\n%s", got, out)
	}
	// Caller's slice must not be mutated.
	if len(origSameAs) != 5 || origSameAs[1] != "javascript:alert(1)" {
		t.Errorf("Render mutated caller's SameAs slice: %v", origSameAs)
	}
}

func TestScrubsTypedURLSlicesAndNestedURLObjects(t *testing.T) {
	type customURL string
	type EmbeddedURL string
	type customImageObject struct {
		Type string `json:"@type"`
		URL  string `json:"url"`
	}
	type customProfile struct {
		Person
		EmbeddedURL `json:"url,omitempty"`
		SameAs      []customURL        `json:"sameAs,omitempty"`
		Image       *customImageObject `json:"image,omitempty"`
	}

	orig := []customURL{"https://github.com/safe", "javascript:alert(1)"}
	schema := customProfile{
		Person:      NewPerson(),
		EmbeddedURL: "javascript:alert(3)",
		SameAs:      orig,
		Image: &customImageObject{
			Type: "ImageObject",
			URL:  "javascript:alert(2)",
		},
	}
	schema.Name = "Ada"

	out := string(Render(schema))
	if strings.Contains(out, "javascript:") {
		t.Errorf("SECURITY: Render leaked unsafe URL from typed slice, embedded tagged URL, or nested image object:\n%s", out)
	}
	if !strings.Contains(out, `"sameAs":["https://github.com/safe"]`) {
		t.Errorf("safe typed SameAs entry lost:\n%s", out)
	}
	if len(orig) != 2 || orig[1] != "javascript:alert(1)" {
		t.Errorf("Render mutated caller's typed SameAs slice: %v", orig)
	}

	safe := customProfile{
		Person:      NewPerson(),
		EmbeddedURL: "https://example.com/ada",
	}
	safe.Name = "Ada"
	if safeOut := string(Render(safe)); !strings.Contains(safeOut, `"url":"https://example.com/ada"`) {
		t.Errorf("safe exported EmbeddedURL was not serialized:\n%s", safeOut)
	}
}

// The JSON-LD arm of the SEO bundle runs the same head-URL allow-list
// the og/twitter arms run: every URL-typed field (url, image, logo,
// item, target) that carries a live scheme is dropped, at every depth
// the Schema types nest, and the caller's value is never mutated.

func TestRenderDropsUnsafeURLsAtEveryDepth(t *testing.T) {
	art := NewArticle()
	art.Headline = "Hello"
	art.URL = "javascript:alert(1)"
	art.Image = "data:text/html,<b>x</b>"
	author := NewPerson()
	author.Name = "Ada"
	author.URL = "vbscript:msgbox(1)"
	art.Author = &author
	pub := NewOrganization()
	pub.Name = "Org"
	pub.URL = "https://org.example"
	pub.Logo = "//evil.example/logo.png"
	art.Publisher = &pub

	got := string(Render(art))
	for _, bad := range []string{"javascript:", "data:text", "vbscript:", "//evil.example"} {
		if strings.Contains(got, bad) {
			t.Fatalf("unsafe URL %q reached the ld+json body: %s", bad, got)
		}
	}
	for _, keep := range []string{`"headline":"Hello"`, `"name":"Ada"`, `"url":"https://org.example"`} {
		if !strings.Contains(got, keep) {
			t.Fatalf("safe field %q was dropped: %s", keep, got)
		}
	}
	// Copy-on-write: the caller's nested pointers keep their fields.
	if author.URL != "vbscript:msgbox(1)" || pub.Logo != "//evil.example/logo.png" || art.URL != "javascript:alert(1)" {
		t.Fatalf("Render mutated the caller's value: author=%q logo=%q url=%q", author.URL, pub.Logo, art.URL)
	}
}

func TestRenderDropsUnsafeSliceElementsOnly(t *testing.T) {
	bl := NewBreadcrumbList(
		BreadcrumbItem{Name: "Home", URL: "/"},
		BreadcrumbItem{Name: "Evil", URL: "javascript:void(0)"},
		BreadcrumbItem{Name: "Docs", URL: "https://app.example/docs"},
	)
	got := string(Render(bl))
	if strings.Contains(got, "javascript:") {
		t.Fatalf("unsafe breadcrumb item survived: %s", got)
	}
	for _, keep := range []string{`"item":"/"`, `"item":"https://app.example/docs"`, `"name":"Evil"`} {
		if !strings.Contains(got, keep) {
			t.Fatalf("clean breadcrumb data was dropped (%q): %s", keep, got)
		}
	}
	if bl.ItemListElement[1].Item != "javascript:void(0)" {
		t.Fatal("Render mutated the caller's breadcrumb slice")
	}
}

func TestRenderDropsUnsafeSearchTarget(t *testing.T) {
	site := NewWebSite()
	site.URL = "https://app.example"
	action := NewSearchAction("javascript:alert(document.cookie)")
	site.PotentialAction = &action
	got := string(Render(site))
	if strings.Contains(got, "javascript:") {
		t.Fatalf("unsafe search target survived: %s", got)
	}
	if !strings.Contains(got, `"url":"https://app.example"`) {
		t.Fatalf("site url dropped: %s", got)
	}
}

func TestRenderLeavesCleanValuesUntouched(t *testing.T) {
	art := NewArticle()
	art.Headline = "Clean"
	art.URL = "https://app.example/post"
	art.Image = "/static/hero.png"
	author := NewPerson()
	author.URL = "https://ada.example"
	art.Author = &author
	direct := string(Render(art))
	viaPointer := string(Render(&art))
	if direct != viaPointer {
		t.Fatalf("pointer and value renders differ:\n%s\n%s", direct, viaPointer)
	}
	for _, keep := range []string{`"url":"https://app.example/post"`, `"image":"/static/hero.png"`, `"url":"https://ada.example"`} {
		if !strings.Contains(direct, keep) {
			t.Fatalf("clean URL %q was dropped: %s", keep, direct)
		}
	}
	empty := NewBreadcrumbList()
	if got := string(Render(empty)); !strings.Contains(got, `"itemListElement"`) {
		t.Fatalf("empty breadcrumb list did not render: %s", got)
	}
}
