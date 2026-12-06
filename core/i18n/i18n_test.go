package i18n

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

// ----- map catalog + translation basics ------------------------------------

func TestTranslator_LooksUpInLocaleThenFallback(t *testing.T) {
	c := NewMapCatalog()
	c.Set("en", "welcome", Message{Text: "Hello, {{name}}!"})
	c.Set("fr", "welcome", Message{Text: "Bonjour, {{name}} !"})
	tr := NewTranslator(c, "en")

	en := WithContext(context.Background(), Locale{Tag: "en"})
	fr := WithContext(context.Background(), Locale{Tag: "fr"})

	if got := tr.T(en, "welcome", map[string]any{"name": "Alice"}); got != "Hello, Alice!" {
		t.Fatalf("en: got %q", got)
	}
	if got := tr.T(fr, "welcome", map[string]any{"name": "Alice"}); got != "Bonjour, Alice !" {
		t.Fatalf("fr: got %q", got)
	}

	// Missing locale falls back to en.
	de := WithContext(context.Background(), Locale{Tag: "de"})
	if got := tr.T(de, "welcome", map[string]any{"name": "Alice"}); got != "Hello, Alice!" {
		t.Fatalf("de fallback: got %q", got)
	}
}

func TestTranslator_LanguageBaseFallback(t *testing.T) {
	// fr-CA missing → fr should still match.
	c := NewMapCatalog()
	c.Set("fr", "hi", Message{Text: "Salut"})
	tr := NewTranslator(c, "en")

	ctx := WithContext(context.Background(), Locale{Tag: "fr-CA"})
	if got := tr.T(ctx, "hi"); got != "Salut" {
		t.Fatalf("fr-CA→fr fallback: got %q", got)
	}
}

func TestTranslator_MissingKeyReturnsKey(t *testing.T) {
	tr := NewTranslator(NewMapCatalog(), "en")
	if got := tr.T(context.Background(), "no.such.key"); got != "no.such.key" {
		t.Fatalf("missing key: got %q", got)
	}
}

// ----- placeholder interpolation -------------------------------------------

func TestInterpolate_LeavesUnknownPlaceholdersIntact(t *testing.T) {
	got := Fill("Hello, {{name}}! You are {{role}}.", map[string]any{"name": "Bob"})
	if !strings.Contains(got, "Bob") {
		t.Fatalf("known placeholder unfilled: %q", got)
	}
	if !strings.Contains(got, "{{role}}") {
		t.Fatalf("unknown placeholder removed silently: %q", got)
	}
}

func TestInterpolate_PreservesUnbalancedBraces(t *testing.T) {
	got := Fill("Look at this {{unclosed", map[string]any{"x": 1})
	if got != "Look at this {{unclosed" {
		t.Fatalf("unbalanced braces mangled: %q", got)
	}
}

// ----- plural handling -----------------------------------------------------

func TestTranslator_PluralEnglish(t *testing.T) {
	c := NewMapCatalog()
	c.Set("en", "cart.items", Message{Plural: map[string]string{
		"one":   "1 item in cart",
		"other": "{{count}} items in cart",
	}})
	tr := NewTranslator(c, "en")
	ctx := WithContext(context.Background(), Locale{Tag: "en"})

	for _, tc := range []struct {
		n    int
		want string
	}{
		{0, "0 items in cart"},
		{1, "1 item in cart"},
		{2, "2 items in cart"},
		{99, "99 items in cart"},
	} {
		got := tr.T(ctx, "cart.items", map[string]any{"count": tc.n})
		if got != tc.want {
			t.Errorf("n=%d: got %q want %q", tc.n, got, tc.want)
		}
	}
}

func TestTranslator_PluralRussianCLDR(t *testing.T) {
	c := NewMapCatalog()
	c.Set("ru", "items", Message{Plural: map[string]string{
		"one":   "{{count}} штука",
		"few":   "{{count}} штуки",
		"many":  "{{count}} штук",
		"other": "{{count}} штуки (дробь)",
	}})
	tr := NewTranslator(c, "ru")
	ctx := WithContext(context.Background(), Locale{Tag: "ru"})

	for _, tc := range []struct {
		n    any
		want string
	}{
		{1, "1 штука"},
		{2, "2 штуки"},
		{5, "5 штук"},
		{11, "11 штук"},
		{21, "21 штука"},
		{22, "22 штуки"},
		{25, "25 штук"},
		{1.5, "1,5 штуки (дробь)"},
	} {
		got := tr.T(ctx, "items", map[string]any{"count": tc.n})
		if got != tc.want {
			t.Errorf("n=%v: got %q want %q", tc.n, got, tc.want)
		}
	}
}

// Every language's rule is CLDR 47's, with no registration: Arabic has
// six forms, French counts 1.5 as one and a million as many, English
// counts "1.0" as other, and a count too long for an int keeps its
// last digits without reading as a small number.
func TestPluralCategoryCLDR(t *testing.T) {
	for _, tc := range []struct {
		tag   string
		count any
		want  string
	}{
		{"ar", 0, "zero"},
		{"ar", 1, "one"},
		{"ar", 2, "two"},
		{"ar", 3, "few"},
		{"ar", 11, "many"},
		{"ar", 100, "other"},
		{"fr", 1.5, "one"},
		{"fr", 2, "other"},
		{"fr", 1_000_000, "many"},
		{"fr", 2_000_000, "many"},
		{"fr", 1_000_001, "other"},
		{"pt", 0, "one"},
		{"pt-PT", 0, "other"},
		{"pt-AO", 0, "other"},
		{"zh-Hant-TW", 1, "other"},
		{"en", "100000000000000000000000001", "other"},
		{"en", "000000000000000000000000001", "one"},
		{"en", 1, "one"},
		{"en", "1.0", "other"},
		{"en", -1, "one"},
		{"en", uint64(1), "one"},
		{"ja", 1, "other"},
		{"pl", 22, "few"},
		{"pl", 25, "many"},
		{"zz-not-a-tag", 1, "one"},
		{"ru", "100000000000000000000000021", "one"},
		{"ru", "100000000000000000000000000", "many"},
		{"fr", "100000000000000000000000000", "many"},
	} {
		ops, ok := countOperands(map[string]any{"count": tc.count})
		if !ok {
			t.Fatalf("%s %v: no operands", tc.tag, tc.count)
		}
		if got := pluralCategory(tc.tag, ops); got != tc.want {
			t.Errorf("%s %v: got %q want %q", tc.tag, tc.count, got, tc.want)
		}
	}
}

// A count that is not a number picks no form: NaN, an infinity, or a
// string that is not a plain decimal.
func TestCountOperandsRefusesNonNumbers(t *testing.T) {
	for _, v := range []any{math.NaN(), math.Inf(1), "1e3", "one", "", "1.2.3", true} {
		if _, ok := countOperands(map[string]any{"count": v}); ok {
			t.Errorf("%v: read as a count", v)
		}
	}
}

func TestTranslator_PluralNoCountUsesOther(t *testing.T) {
	c := NewMapCatalog()
	c.Set("en", "x", Message{Plural: map[string]string{
		"one":   "one",
		"other": "other",
	}})
	tr := NewTranslator(c, "en")
	ctx := WithContext(context.Background(), Locale{Tag: "en"})
	if got := tr.T(ctx, "x"); got != "other" {
		t.Fatalf("no count: got %q", got)
	}
}

// ----- accept-language negotiation -----------------------------------------

func TestNegotiate_PicksHighestQMatchingLocale(t *testing.T) {
	c := NewMapCatalog()
	c.Set("en", "k", Message{Text: "en"})
	c.Set("fr", "k", Message{Text: "fr"})
	c.Set("de", "k", Message{Text: "de"})
	tr := NewTranslator(c, "en")

	cases := []struct {
		header string
		want   string
	}{
		{"fr;q=0.9, de;q=1.0, en;q=0.5", "de"},
		{"fr-CA, en;q=0.5", "fr"},
		{"es", "en"}, // none match → fallback
		{"", "en"},
	}
	for _, tc := range cases {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		if tc.header != "" {
			r.Header.Set("Accept-Language", tc.header)
		}
		got := Negotiate(tr, r)
		if got.Tag != tc.want {
			t.Errorf("header=%q: got %q want %q", tc.header, got.Tag, tc.want)
		}
	}
}

func TestNegotiate_AcceptLanguageFieldLines(t *testing.T) {
	c := NewMapCatalog()
	c.Set("en", "k", Message{Text: "en"})
	c.Set("fr", "k", Message{Text: "fr"})
	for _, mode := range []struct {
		name string
		tr   *Translator
	}{
		{"catalog", NewTranslator(c, "en")},
		{"no-translator", nil},
	} {
		t.Run(mode.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.Header.Add("Accept-Language", "en;q=0.1")
			r.Header.Add("Accept-Language", "fr;q=1")
			if got := Negotiate(mode.tr, r); got.Tag != "fr" {
				t.Fatalf("Negotiate() = %q, want fr", got.Tag)
			}
		})
	}
}

func TestNegotiate_AcceptLanguageFieldLineBudgets(t *testing.T) {
	const header = "Accept-Language"
	const low = "en;q=0.1"
	const high = "fr;q=1"
	for _, tc := range []struct {
		name  string
		first string
		last  string
		want  string
	}{
		{"blank fields", "", high, "fr"},
		{"segment cap", low + strings.Repeat(",", maxAcceptLanguageSegments/2-1), strings.Repeat(",", maxAcceptLanguageSegments/2) + high, "en"},
		{"entry cap", strings.Repeat(low+",", maxAcceptLanguageEntries/2-1) + low, strings.Repeat(low+",", maxAcceptLanguageEntries/2) + high, "en"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.Header.Add(header, tc.first)
			for range maxAcceptLanguageSegments {
				r.Header.Add(header, " \t")
			}
			r.Header.Add(header, tc.last)
			if got := Negotiate(nil, r).Tag; got != tc.want {
				t.Fatalf("Negotiate() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestNegotiate_XLocaleHeaderWins(t *testing.T) {
	tr := NewTranslator(NewMapCatalog(), "en")
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Accept-Language", "fr;q=1.0")
	r.Header.Set("X-Locale", "ja")
	if got := Negotiate(tr, r); got.Tag != "ja" {
		t.Fatalf("X-Locale should win: got %q", got.Tag)
	}
}

// ----- middleware -----------------------------------------------------------

func TestMiddleware_AttachesLocaleToContext(t *testing.T) {
	c := NewMapCatalog()
	c.Set("en", "k", Message{Text: "en"})
	c.Set("fr", "k", Message{Text: "fr"})
	tr := NewTranslator(c, "en")

	var seen string
	h := Middleware(tr)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = tr.T(r.Context(), "k")
		w.WriteHeader(http.StatusOK)
	}))

	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Accept-Language", "fr;q=1.0,en;q=0.5")
	h.ServeHTTP(httptest.NewRecorder(), r)
	if seen != "fr" {
		t.Fatalf("middleware didn't attach fr; T returned %q", seen)
	}
}

// ----- locale resolver -----------------------------------------------------

func TestNegotiate_ResolverCookieWinsOverHeaders(t *testing.T) {
	c := NewMapCatalog()
	c.Set("en", "k", Message{Text: "en"})
	c.Set("fr", "k", Message{Text: "fr"})
	c.Set("de", "k", Message{Text: "de"})
	tr := NewTranslator(c, "en")

	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Accept-Language", "de")
	r.Header.Set("X-Locale", "en")
	r.AddCookie(&http.Cookie{Name: "locale", Value: "fr"})

	got := Negotiate(tr, r, WithLocaleResolver(CookieLocale("locale")))
	if got.Tag != "fr" {
		t.Fatalf("cookie resolver should win: got %q want fr", got.Tag)
	}
}

func TestNegotiate_ResolverUnknownValueFallsThrough(t *testing.T) {
	c := NewMapCatalog()
	c.Set("en", "k", Message{Text: "en"})
	c.Set("de", "k", Message{Text: "de"})
	tr := NewTranslator(c, "en")

	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Accept-Language", "de")
	r.AddCookie(&http.Cookie{Name: "locale", Value: "klingon"}) // not in catalog

	got := Negotiate(tr, r, WithLocaleResolver(CookieLocale("locale")))
	if got.Tag != "de" {
		t.Fatalf("unknown cookie should fall through to Accept-Language: got %q want de", got.Tag)
	}
}

// negotiateWithLocaleCookie negotiates against the en/fr catalog pair the
// resolver-cookie tests share, with a locale cookie value, and returns
// the tag Negotiate picked.
func negotiateWithLocaleCookie(cookieValue string) string {
	c := NewMapCatalog()
	c.Set("en", "k", Message{Text: "en"})
	c.Set("fr", "k", Message{Text: "fr"})
	tr := NewTranslator(c, "en")

	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.AddCookie(&http.Cookie{Name: "locale", Value: cookieValue})
	return Negotiate(tr, r, WithLocaleResolver(CookieLocale("locale"))).Tag
}

func TestNegotiate_ResolverOversizedValueRejected(t *testing.T) {
	if tag := negotiateWithLocaleCookie(strings.Repeat("a", 40)); tag != "en" {
		t.Fatalf("oversized cookie should be rejected → fallback: got %q want en", tag)
	}
}

func TestNegotiate_ResolverGarbageCharsRejected(t *testing.T) {
	if tag := negotiateWithLocaleCookie("<script>"); tag != "en" {
		t.Fatalf("garbage cookie should be rejected → fallback: got %q want en", tag)
	}
}

func TestNegotiate_ResolverFalseFallsThrough(t *testing.T) {
	c := NewMapCatalog()
	c.Set("en", "k", Message{Text: "en"})
	c.Set("de", "k", Message{Text: "de"})
	tr := NewTranslator(c, "en")

	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Accept-Language", "de")
	// missing cookie → CookieLocale returns ok=false
	got := Negotiate(tr, r, WithLocaleResolver(CookieLocale("locale")))
	if got.Tag != "de" {
		t.Fatalf("resolver false should fall through: got %q want de", got.Tag)
	}
}

func TestNegotiate_ResolverRegionFallbackMatches(t *testing.T) {
	// "fr-CA" matches the bare "fr" catalog via tag fallback.
	if tag := negotiateWithLocaleCookie("fr-CA"); tag != "fr" {
		t.Fatalf("fr-CA cookie should match fr: got %q want fr", tag)
	}
}

func TestMiddleware_PassesResolverOption(t *testing.T) {
	c := NewMapCatalog()
	c.Set("en", "k", Message{Text: "en"})
	c.Set("fr", "k", Message{Text: "fr"})
	tr := NewTranslator(c, "en")

	var seen string
	h := Middleware(tr, WithLocaleResolver(CookieLocale("locale")))(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seen = tr.T(r.Context(), "k")
		}))

	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Accept-Language", "en")
	r.AddCookie(&http.Cookie{Name: "locale", Value: "fr"})
	h.ServeHTTP(httptest.NewRecorder(), r)
	if seen != "fr" {
		t.Fatalf("middleware resolver: got %q want fr", seen)
	}
}

// ----- JSON catalog loader --------------------------------------------------

func TestLoadJSONCatalog_FlattensNestedKeysAndDetectsPluralBuckets(t *testing.T) {
	fsys := fstest.MapFS{
		"en.json": &fstest.MapFile{
			Data: []byte(`{
				"welcome": "Hello, {{name}}!",
				"cart": {
					"items": { "one": "1 item", "other": "{{count}} items" },
					"empty": "Your cart is empty"
				}
			}`),
		},
		"fr.json": &fstest.MapFile{
			Data: []byte(`{"welcome": "Bonjour, {{name}} !"}`),
		},
	}
	cat, err := LoadJSONCatalog(fsys, ".")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if m, ok := cat.Get("en", "welcome"); !ok || m.Text != "Hello, {{name}}!" {
		t.Fatalf("welcome: got %+v ok=%v", m, ok)
	}
	if m, ok := cat.Get("en", "cart.empty"); !ok || m.Text != "Your cart is empty" {
		t.Fatalf("cart.empty: got %+v ok=%v", m, ok)
	}
	if m, ok := cat.Get("en", "cart.items"); !ok || m.Plural["one"] != "1 item" {
		t.Fatalf("cart.items plural: got %+v ok=%v", m, ok)
	}
	if m, ok := cat.Get("fr", "welcome"); !ok || m.Text != "Bonjour, {{name}} !" {
		t.Fatalf("fr welcome: got %+v ok=%v", m, ok)
	}
}

// ----- package-level default -----------------------------------------------

func TestPackageT_UsesDefault(t *testing.T) {
	c := NewMapCatalog()
	c.Set("en", "hello", Message{Text: "hi"})
	prev := Default()
	SetDefault(NewTranslator(c, "en"))
	defer SetDefault(prev)

	ctx := WithContext(context.Background(), Locale{Tag: "en"})
	if got := T(ctx, "hello"); got != "hi" {
		t.Fatalf("package T: got %q", got)
	}
}

func TestPackageT_NoDefaultReturnsKey(t *testing.T) {
	prev := Default()
	SetDefault(nil)
	defer SetDefault(prev)
	if got := T(context.Background(), "no.default"); got != "no.default" {
		t.Fatalf("got %q", got)
	}
}
