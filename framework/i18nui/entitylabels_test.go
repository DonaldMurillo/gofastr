package i18nui

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// frCatalog builds a translator whose fr catalog answers every listed key
// with "fr·<key>", so a helper that looks up any other key misses and falls
// back — which is exactly how a wrong key shape shows up.
func frCatalog(keys ...string) (context.Context, *i18n.Translator) {
	cat := i18n.NewMapCatalog()
	for _, key := range keys {
		cat.Set("fr", key, i18n.Message{Text: "fr·" + key})
	}
	tr := i18n.NewTranslator(cat, "en")
	ctx := i18n.WithContext(context.Background(), i18n.Locale{Tag: "fr"})
	return ctx, tr
}

// Every label helper reads the documented catalog key: the catalog answers
// that exact key and nothing else, so a helper that builds a different shape
// misses and returns a fallback, failing the assertion.
func TestEntityLabelHelpersReadTheirKeys(t *testing.T) {
	cases := []struct {
		name string
		key  string
	}{
		{"singular", "entity.invoices.singular"},
		{"plural", "entity.invoices.plural"},
		{"description", "entity.invoices.description"},
		{"field label", "entity.invoices.fields.due_on.label"},
		{"field help", "entity.invoices.fields.due_on.help"},
		{"field value", "entity.invoices.fields.status.values.past_due"},
		{"view", "entity.invoices.views.overdue"},
		{"transition", "entity.invoices.transitions.mark_paid"},
		{"section", "entity.invoices.sections.dates"},
		{"nav group", "nav.groups.billing"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, tr := frCatalog(tc.key)
			got := callLabel(ctx, tr, tc.name)
			if got != "fr·"+tc.key {
				t.Fatalf("helper did not read %q: got %q", tc.key, got)
			}
		})
	}
}

// callLabel re-invokes the right helper with the catalog attached, mirroring
// the calls above so the keys and the helpers stay in one table.
func callLabel(ctx context.Context, tr *i18n.Translator, which string) string {
	switch which {
	case "singular":
		return EntitySingular(ctx, tr, "invoices", "")
	case "plural":
		return EntityPlural(ctx, tr, "invoices", "")
	case "description":
		return EntityDescription(ctx, tr, "invoices", "")
	case "field label":
		return FieldLabel(ctx, tr, "invoices", "due_on", "")
	case "field help":
		return FieldHelp(ctx, tr, "invoices", "due_on", "")
	case "field value":
		return FieldValueLabel(ctx, tr, "invoices", "status", "past_due")
	case "view":
		return ViewLabel(ctx, tr, "invoices", "overdue", "")
	case "transition":
		return TransitionLabel(ctx, tr, "invoices", "mark_paid", "")
	case "section":
		return SectionLabel(ctx, tr, "invoices", "dates", "")
	case "nav group":
		return NavGroupLabel(ctx, tr, "billing", "")
	}
	return ""
}

// Resolution order: the catalog wins, then the Display value, then the
// fallback derived from the key. Prose with no derived fallback (a
// description, a help line) resolves to the empty string.
func TestEntityLabelFallbackOrder(t *testing.T) {
	ctx := context.Background()
	if got := EntitySingular(ctx, nil, "invoices", "Factura"); got != "Factura" {
		t.Fatalf("display value ignored: %q", got)
	}
	if got := EntitySingular(ctx, nil, "invoices", ""); got != "Invoice" {
		t.Fatalf("entity name not singularized and title-cased: %q", got)
	}
	// The catalog beats the Display value.
	catCtx, tr := frCatalog("entity.invoices.singular")
	if got := EntitySingular(catCtx, tr, "invoices", "Factura"); got != "fr·entity.invoices.singular" {
		t.Fatalf("catalog did not win: %q", got)
	}
	if got := EntityDescription(ctx, nil, "invoices", ""); got != "" {
		t.Fatalf("description has no derived fallback, got %q", got)
	}
	if got := FieldHelp(ctx, nil, "invoices", "memo", ""); got != "" {
		t.Fatalf("help has no derived fallback, got %q", got)
	}
	if got := FieldHelp(ctx, nil, "invoices", "memo", "Shown on invoices"); got != "Shown on invoices" {
		t.Fatalf("help display value ignored: %q", got)
	}
}

// EntitySingular's derived fallback must never be the plural entity
// name: entity names are usually plurals, and a singular surface (the
// "New <entity>" button, "This <entity> does not exist") reading "New
// Invoices" is exactly the bug the fallback exists to prevent. A word
// the singularizer leaves unchanged (a singular name, an irregular
// plural) still title-cases.
func TestEntitySingularFallbackNotPlural(t *testing.T) {
	ctx := context.Background()
	for name, want := range map[string]string{
		"invoices":  "Invoice",
		"statuses":  "Status",
		"batches":   "Batch",
		"customers": "Customer",
		"people":    "People", // irregular: left alone, still title-cased
	} {
		if got := EntitySingular(ctx, nil, name, ""); got != want {
			t.Errorf("EntitySingular(%q) = %q, want %q", name, got, want)
		}
	}
}

// The key, title-cased, is the English fallback: sentence case over the
// slug, not the Title Case humanize gives a column name.
func TestTitleCaseIsSentenceCaseOverTheSlug(t *testing.T) {
	for slug, want := range map[string]string{
		"past_due":  "Past due",
		"mark_paid": "Mark paid",
		"billing":   "Billing",
		"open":      "Open",
	} {
		if got := titleCase(slug); got != want {
			t.Errorf("titleCase(%q) = %q, want %q", slug, got, want)
		}
	}
	if got := ViewLabel(context.Background(), nil, "invoices", "overdue", ""); got != "Overdue" {
		t.Fatalf("view fallback = %q", got)
	}
	if got := TransitionLabel(context.Background(), nil, "invoices", "mark_paid", ""); got != "Mark paid" {
		t.Fatalf("transition fallback = %q", got)
	}
	if got := FieldValueLabel(context.Background(), nil, "invoices", "status", "past_due"); got != "Past due" {
		t.Fatalf("value fallback = %q", got)
	}
	if got := NavGroupLabel(context.Background(), nil, "billing", ""); got != "Billing" {
		t.Fatalf("nav group fallback = %q", got)
	}
}

// FieldLabel reads the catalog key first, the Display value second, and
// humanizes last. The pre-Display entity.<e>.field.<f> key is gone: a
// catalog holding only it no longer translates the field.
func TestFieldLabelPrecedence(t *testing.T) {
	key := "entity.user.fields.email.label"

	ctx, tr := frCatalog(key)
	if got := FieldLabel(ctx, tr, "user", "email", "Display label"); got != "fr·"+key {
		t.Fatalf("catalog key did not win: %q", got)
	}
	if got := FieldLabel(ctx, tr, "user", "phone", "Display label"); got != "Display label" {
		t.Fatalf("display value not used: %q", got)
	}
	ctx, tr = frCatalog("entity.user.field.email")
	if got := FieldLabel(ctx, tr, "user", "email", ""); got != "Email" {
		t.Fatalf("the removed key still translates: %q", got)
	}
	if got := FieldLabel(context.Background(), nil, "user", "first_name", ""); got != "First Name" {
		t.Fatalf("humanize fallback = %q", got)
	}
}

// A relation field labels as the record it points at: customer_id is
// "Customer". The catalog key and a Display label still win, keyed by
// the real field name.
func TestRelationLabelDropsID(t *testing.T) {
	bg := context.Background()
	for name, want := range map[string]string{
		"customer_id": "Customer", "ownerId": "Owner", "parentID": "Parent",
		"assignee": "Assignee", "id": "Id",
	} {
		if got := RelationLabel(bg, nil, "invoices", name, ""); got != want {
			t.Errorf("RelationLabel(%q) = %q, want %q", name, got, want)
		}
	}
	if got := RelationLabel(bg, nil, "invoices", "customer_id", "Billed to"); got != "Billed to" {
		t.Errorf("display label lost: %q", got)
	}
	key := "entity.invoices.fields.customer_id.label"
	ctx, tr := frCatalog(key)
	if got := RelationLabel(ctx, tr, "invoices", "customer_id", ""); got != "fr·"+key {
		t.Errorf("catalog key did not win: %q", got)
	}
}

// A translator on the ctx (the WithI18n bridge) resolves when the tr
// argument is nil, the same miss-fallback T has.
func TestEntityLabelsWithCtxTranslator(t *testing.T) {
	cat := i18n.NewMapCatalog()
	cat.Set("fr", "nav.groups.billing", i18n.Message{Text: "Facturation"})
	tr := i18n.NewTranslator(cat, "en")
	ctx := i18n.WithTranslator(i18n.WithContext(context.Background(), i18n.Locale{Tag: "fr"}), tr)
	if got := NavGroupLabel(ctx, nil, "billing", ""); got != "Facturation" {
		t.Fatalf("ctx translator not consulted: %q", got)
	}
	// Without any translator, the derived fallback.
	if got := NavGroupLabel(context.Background(), nil, "billing", ""); !strings.HasPrefix(got, "Billing") {
		t.Fatalf("no-translator fallback = %q", got)
	}
}

func TestFieldLabelUsesOneSpaceAtMixedCaseBoundary(t *testing.T) {
	if got := FieldLabel(context.Background(), nil, "orders", "customer_Name", ""); got != "Customer Name" {
		t.Fatalf("field label = %q, want Customer Name", got)
	}
}

func TestRelationLabelDropsEntireUppercaseIDSuffix(t *testing.T) {
	if got := RelationLabel(context.Background(), nil, "orders", "customer_ID", ""); got != "Customer" {
		t.Fatalf("relation label = %q, want Customer", got)
	}
}

// EntityNoun is the name inside a sentence ("11 customers"): the Display
// name or the slug lowercases each word capitalized only at its start,
// and a word with any other capital (an acronym) keeps its casing.
func TestEntityNounLowersPlainWords(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, display string
		plural        bool
		want          string
	}{
		{"customers", "", true, "customers"},
		{"customers", "", false, "customer"},
		{"line_items", "", true, "line items"},
		{"customers", "Customers", true, "customers"},
		{"line_items", "Line Items", true, "line items"},
		{"api_keys", "API Keys", true, "API keys"},
		{"oauth_apps", "OAuth Apps", true, "OAuth apps"},
		{"invoices", "Invoice", false, "invoice"},
	} {
		if got := EntityNoun(ctx, nil, tc.name, tc.display, tc.plural); got != tc.want {
			t.Errorf("EntityNoun(%q, %q, %v) = %q, want %q", tc.name, tc.display, tc.plural, got, tc.want)
		}
	}
}

// A catalog entry is the translator's casing: German capitalizes nouns,
// so the catalog's text is used as written.
func TestEntityNounKeepsCatalogCasing(t *testing.T) {
	ctx, tr := frCatalog("entity.invoices.plural", "entity.invoices.singular")
	if got := EntityNoun(ctx, tr, "invoices", "Invoices", true); got != "fr·entity.invoices.plural" {
		t.Fatalf("plural catalog entry rewritten: %q", got)
	}
	if got := EntityNoun(ctx, tr, "invoices", "Invoice", false); got != "fr·entity.invoices.singular" {
		t.Fatalf("singular catalog entry rewritten: %q", got)
	}
}

var fillParityLine = i18n.Define("test.i18nui.fill_parity", "x")

// HTML and i18n.Fill fill the same placeholders and leave the same ones as written; HTML only escapes the text.
func TestHTMLFillsLikeFill(t *testing.T) {
	for _, s := range []string{
		"plain", "{{a}} and {{ b }}", "{{nope}} {{a}}", "{{x {{a}}", "{{a", "a}}", "{{}}", "{{ }}{{a}}}}", "{{a}}{{b}}",
	} {
		cat := i18n.NewMapCatalog()
		cat.Set("fr", fillParityLine.Key(), i18n.Message{Text: s})
		ctx := i18n.WithTranslator(i18n.WithContext(context.Background(), i18n.Locale{Tag: "fr"}), i18n.NewTranslator(cat, "en"))
		got := HTML(ctx, fillParityLine, map[string]render.HTML{"a": "A", "b": "B"})
		want := render.Text(i18n.Fill(s, map[string]any{"a": "A", "b": "B"}))
		if got != want {
			t.Errorf("%q: HTML %q, Fill %q", s, got, want)
		}
	}
}

func TestHumanizeMultibyte(t *testing.T) {
	got := humanize("naïveCount")
	if !utf8.ValidString(got) {
		t.Fatalf("humanize produced invalid UTF-8: %q", got)
	}
	if !strings.Contains(got, "ï") {
		t.Fatalf("humanize dropped multibyte rune: %q", got)
	}
}

// Every ui.* phrase writes its placeholders as {{name}}: one spelling a
// translator learns once, which the catalog check and the runtime fill
// both read. A printf verb or a single-brace token is the old split.
func TestUIPhrasesUseNamedPlaceholders(t *testing.T) {
	verb := regexp.MustCompile(`%[-+# 0-9.]*[a-zA-Z]`)
	single := regexp.MustCompile(`(^|[^{])\{[A-Za-z_][A-Za-z0-9_]*\}($|[^}])`)
	n := 0
	for key, en := range i18n.Phrases() {
		if !strings.HasPrefix(key, "ui.") {
			continue
		}
		n++
		if verb.MatchString(en) {
			t.Errorf("%s = %q carries a printf verb; write {{name}}", key, en)
		}
		if single.MatchString(en) {
			t.Errorf("%s = %q carries a {name} token; write {{name}}", key, en)
		}
	}
	if n < 500 {
		t.Fatalf("only %d ui.* phrases defined; the package's vars did not register", n)
	}
}

func TestTCtxLocale(t *testing.T) {
	cat := i18n.NewMapCatalog()
	cat.Set("en", "ui.pagination.next", i18n.Message{Text: "Next"})
	cat.Set("fr", "ui.pagination.next", i18n.Message{Text: "Suivant"})
	tr := i18n.NewTranslator(cat, "en")

	ctxFr := i18n.WithTranslator(i18n.WithContext(context.Background(), i18n.Locale{Tag: "fr"}), tr)
	if got := PaginationNext.Text(ctxFr); got != "Suivant" {
		t.Fatalf("T fr = %q, want Suivant", got)
	}
	ctxEn := i18n.WithTranslator(i18n.WithContext(context.Background(), i18n.Locale{Tag: "en"}), tr)
	if got := PaginationNext.Text(ctxEn); got != "Next" {
		t.Fatalf("T en = %q, want Next", got)
	}
}

func TestFieldLabelCtxLocale(t *testing.T) {
	cat := i18n.NewMapCatalog()
	cat.Set("fr", "entity.user.fields.email.label", i18n.Message{Text: "Courriel"})
	tr := i18n.NewTranslator(cat, "en")
	ctxFr := i18n.WithContext(context.Background(), i18n.Locale{Tag: "fr"})
	if got := FieldLabel(ctxFr, tr, "user", "email", ""); got != "Courriel" {
		t.Fatalf("FieldLabel fr = %q, want Courriel", got)
	}
}

func TestTReturnsDefault(t *testing.T) {
	got := PaginationNext.Text(context.Background())
	if got != "Next" {
		t.Fatalf("T(PaginationNext) = %q, want %q", got, "Next")
	}
}

// Text falls back to the English default when the ctx translator is
// present but the catalog has no ui.* entry (the miss case, an app
// catalog won't contain ui.* keys unless the app overrides them).
func TestTextMissFallsBackToDefault(t *testing.T) {
	cat := i18n.NewMapCatalog() // no ui.* entries
	tr := i18n.NewTranslator(cat, "en")
	ctx := i18n.WithTranslator(context.Background(), tr)
	got := TableSortBy.Text(ctx, map[string]any{"column": "name"})
	if got != "Sort by name" {
		t.Fatalf("Text miss = %q, want %q", got, "Sort by name")
	}
}

// Text uses the translator's value (with interpolation) when the
// catalog DOES contain the key for the locale.
func TestTextTranslatorHitWins(t *testing.T) {
	cat := i18n.NewMapCatalog()
	cat.Set("fr", "ui.table.sortBy", i18n.Message{Text: "Trier par {{column}}"})
	tr := i18n.NewTranslator(cat, "en")
	ctx := i18n.WithContext(context.Background(), i18n.Locale{Tag: "fr"})
	ctx = i18n.WithTranslator(ctx, tr)
	got := TableSortBy.Text(ctx, map[string]any{"column": "nom"})
	if got != "Trier par nom" {
		t.Fatalf("Text hit = %q, want %q", got, "Trier par nom")
	}
}

// Text without a translator returns the English default interpolated.
func TestTextNilCtxEnglishDefault(t *testing.T) {
	got := CarouselGoTo.Text(nil, map[string]any{"slide": "3"})
	if got != "Go to slide 3" {
		t.Fatalf("Text nil ctx = %q, want %q", got, "Go to slide 3")
	}
}

func TestFieldLabelNoTranslator(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		field, want string
	}{
		{"email", "Email"},
		{"first_name", "First Name"},
		{"createdAt", "Created At"},
		{"user-id", "User Id"},
	}
	for _, tt := range tests {
		got := FieldLabel(ctx, nil, "user", tt.field, "")
		if got != tt.want {
			t.Errorf("FieldLabel(nil, %q, %q) = %q, want %q", "user", tt.field, got, tt.want)
		}
	}
}

func TestFieldLabelSnakeCase(t *testing.T) {
	got := FieldLabel(context.Background(), nil, "order", "shipping_address_line_1", "")
	if !strings.Contains(got, "Shipping") {
		t.Fatalf("expected humanized label for shipping_address_line_1, got %q", got)
	}
}

func TestHumanize(t *testing.T) {
	tests := []struct {
		input, want string
	}{
		{"email", "Email"},
		{"first_name", "First Name"},
		{"created_at", "Created At"},
		{"id", "Id"},
		{"a", "A"},
	}
	for _, tt := range tests {
		got := humanize(tt.input)
		if got != tt.want {
			t.Errorf("humanize(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

// HTML escapes the translated text, drops markup values into their
// placeholders in one pass (a value holding "{{verb}}" stays as written),
// and leaves an unknown placeholder, up to the first }}, as text, as Fill does.
func TestHTMLEscapesTextNotValues(t *testing.T) {
	cat := i18n.NewMapCatalog()
	cat.Set("fr", AdminActivityLine.Key(), i18n.Message{Text: "<i>{{actor}}</i> a {{verb}} {{record}} {{nope}} {{x {{verb}} <u>"})
	ctx := i18n.WithTranslator(i18n.WithContext(context.Background(), i18n.Locale{Tag: "fr"}), i18n.NewTranslator(cat, "en"))
	got := HTML(ctx, AdminActivityLine, map[string]render.HTML{
		"actor": "<b>{{verb}}</b>", "verb": render.Text("créé & co"), "record": `<a href="/r/1">INV-1</a>`,
	})
	want := `&lt;i&gt;<b>{{verb}}</b>&lt;/i&gt; a créé &amp; co <a href="/r/1">INV-1</a> {{nope}} {{x {{verb}} &lt;u&gt;`
	if string(got) != want {
		t.Fatalf("HTML = %q\nwant        %q", got, want)
	}
	if got := HTML(nil, AdminActivityLine, map[string]render.HTML{"actor": "a", "verb": "v", "record": "r"}); got != "a v r" {
		t.Fatalf("English default = %q", got)
	}
}

// Pseudo accents every letter, grows the text by at least a third and
// brackets it, and leaves {placeholders} and {{placeholders}} alone so
// interpolation still finds them.
func TestPseudo(t *testing.T) {
	got := Pseudo("Delete {count} {entity}?")
	if !strings.HasPrefix(got, "[") || !strings.HasSuffix(got, "]") {
		t.Fatalf("not bracketed: %q", got)
	}
	if !strings.Contains(got, "{count}") || !strings.Contains(got, "{entity}") {
		t.Fatalf("a placeholder changed: %q", got)
	}
	if strings.ContainsAny(strings.NewReplacer("{count}", "", "{entity}", "").Replace(got), "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ") {
		t.Fatalf("a letter kept its ASCII form: %q", got)
	}
	if g := Pseudo("Hi {{name}}"); !strings.Contains(g, "{{name}}") {
		t.Fatalf("a double-brace placeholder changed: %q", g)
	}
	for _, s := range []string{"Save", "Sort by name", "OK", "Rhythm", "CSV", "Rhythms by Lynch"} {
		got := Pseudo(s)
		if n, m := utf8.RuneCountInString(strings.TrimSuffix(got, "]")), utf8.RuneCountInString(s); n*3 < (m+1)*4 {
			t.Errorf("Pseudo(%q) = %q: %d runes before the closing bracket, want at least 4/3 of %d", s, got, n, m+1)
		}
	}
	if Pseudo("") != "" {
		t.Error("an empty string stays empty")
	}
}

// AddPseudo puts every default under the tag, so a page rendered in it
// shows no plain English from the kit.
func TestAddPseudoCoversDefaults(t *testing.T) {
	c := i18n.NewMapCatalog()
	AddPseudo(c, "en-XA")
	for k, v := range i18n.Phrases() {
		m, ok := c.Get("en-XA", k)
		if !ok || m.Text != Pseudo(v) {
			t.Fatalf("%s: got %q, %v", k, m.Text, ok)
		}
	}
	ctx := i18n.WithTranslator(i18n.WithContext(context.Background(), i18n.Locale{Tag: "en-xa"}), i18n.NewTranslator(c, "en"))
	if got := DialogSave.Text(ctx); got != Pseudo(DialogSave.English()) {
		t.Fatalf("T in the pseudo locale = %q", got)
	}
}

// An entity label with no catalog entry falls back to its English, and
// in the pseudo locale that English is pseudo-localized too: Meridian's
// column headers, status badges and view tabs stayed plain English under
// /en-xa/, so the overflow gate never measured them.
func TestPseudoAccentsLabelFallbacks(t *testing.T) {
	c := i18n.NewMapCatalog()
	AddPseudo(c, "en-XA")
	tr := i18n.NewTranslator(c, "en")
	at := func(tag string) context.Context {
		return i18n.WithTranslator(i18n.WithContext(context.Background(), i18n.Locale{Tag: tag}), tr)
	}
	labels := []struct {
		name string
		of   func(context.Context) string
	}{
		{"field", func(ctx context.Context) string { return FieldLabel(ctx, tr, "invoices", "due_on", "") }},
		{"field display", func(ctx context.Context) string { return FieldLabel(ctx, tr, "invoices", "amount", "Amount due") }},
		{"enum value", func(ctx context.Context) string { return FieldValueLabel(ctx, tr, "invoices", "status", "past_due") }},
		{"view", func(ctx context.Context) string { return ViewLabel(ctx, tr, "invoices", "open", "") }},
		{"plural", func(ctx context.Context) string { return EntityPlural(ctx, tr, "invoices", "") }},
		{"noun", func(ctx context.Context) string { return EntityNoun(ctx, tr, "invoices", "", true) }},
	}
	for _, l := range labels {
		english := l.of(at("en"))
		if got := l.of(at("en-xa")); got != Pseudo(english) {
			t.Errorf("%s: en-XA = %q, want %q", l.name, got, Pseudo(english))
		}
		if got := l.of(at("es")); got != english {
			t.Errorf("%s: es = %q, want the English %q", l.name, got, english)
		}
	}
	if got := EntityDescription(at("en-xa"), tr, "invoices", ""); got != "" {
		t.Errorf("an absent description = %q, want empty", got)
	}
}

func TestSweepHumanizeSplitsCamelCase(t *testing.T) {
	for in, want := range map[string]string{"dueOn": "Due On", "userID": "User Id", "due-on": "Due On", "HTTPServer": "Http Server"} {
		if got := humanize(in); got != want {
			t.Errorf("humanize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSweepCatalogEchoOfTheKeyIsAMiss(t *testing.T) {
	cat := i18n.NewMapCatalog()
	key := "entity.invoices.fields.due_on.label"
	cat.Set("en", key, i18n.Message{Text: key})
	tr := i18n.NewTranslator(cat, "en")
	ctx := i18n.WithContext(context.Background(), i18n.Locale{Tag: "en"})
	if got := FieldLabel(ctx, tr, "invoices", "due_on", ""); got != "Due On" {
		t.Fatalf("FieldLabel = %q, want the humanized fallback when the catalog echoes the key", got)
	}
}
