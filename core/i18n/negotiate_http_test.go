package i18n

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
)

func negotiateHeader(tr *Translator, header string) string {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	if header != "" {
		r.Header.Set("Accept-Language", header)
	}
	return Negotiate(tr, r).Tag
}

func qTestTranslator(fallback string, locales ...string) *Translator {
	c := NewMapCatalog()
	for _, l := range locales {
		c.Set(l, "k", Message{Text: l})
	}
	return NewTranslator(c, fallback)
}

func negotiateWithLocaleCookie(cookieValue string) string {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.AddCookie(&http.Cookie{Name: "locale", Value: cookieValue})
	return Negotiate(qTestTranslator("en", "en", "fr"), r, WithLocaleResolver(CookieLocale("locale"))).Tag
}

func varyOf(tr *Translator, opts ...NegotiateOption) []string {
	rec := httptest.NewRecorder()
	Middleware(tr, opts...)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	return rec.Header().Values("Vary")
}

func TestNegotiate_PicksHighestQMatchingLocale(t *testing.T) {
	tr := qTestTranslator("en", "en", "fr", "de")
	for _, tc := range []struct{ header, want string }{
		{"fr;q=0.9, de;q=1.0, en;q=0.5", "de"}, {"fr-CA, en;q=0.5", "fr"}, {"es", "en"}, {"", "en"},
	} {
		if got := negotiateHeader(tr, tc.header); got != tc.want {
			t.Errorf("header=%q: got %q want %q", tc.header, got, tc.want)
		}
	}
}

func TestNegotiate_AcceptLanguageFieldLines(t *testing.T) {
	for _, mode := range []struct {
		name string
		tr   *Translator
	}{{"catalog", qTestTranslator("en", "en", "fr")}, {"no-translator", nil}} {
		t.Run(mode.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.Header.Add("Accept-Language", "en;q=0.1")
			r.Header.Add("Accept-Language", "fr;q=1")
			if got := Negotiate(mode.tr, r).Tag; got != "fr" {
				t.Fatalf("Negotiate() = %q, want fr", got)
			}
		})
	}
}

func TestNegotiate_AcceptLanguageFieldLineBudgets(t *testing.T) {
	const header, low, high = "Accept-Language", "en;q=0.1", "fr;q=1"
	for _, tc := range []struct{ name, first, last, want string }{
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
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Accept-Language", "fr;q=1.0")
	r.Header.Set("X-Locale", "ja")
	if got := Negotiate(NewTranslator(NewMapCatalog(), "en"), r).Tag; got != "ja" {
		t.Fatalf("X-Locale should win: got %q", got)
	}
}

func TestMiddleware_AttachesLocaleToContext(t *testing.T) {
	tr := qTestTranslator("en", "en", "fr")
	var seen string
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Accept-Language", "fr;q=1.0,en;q=0.5")
	Middleware(tr)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = tr.T(r.Context(), "k")
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(httptest.NewRecorder(), r)
	if seen != "fr" {
		t.Fatalf("middleware T=%q", seen)
	}
}

func TestNegotiate_ResolverCookieWinsOverHeaders(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Accept-Language", "de")
	r.Header.Set("X-Locale", "en")
	r.AddCookie(&http.Cookie{Name: "locale", Value: "fr"})
	if got := Negotiate(qTestTranslator("en", "en", "fr", "de"), r, WithLocaleResolver(CookieLocale("locale"))).Tag; got != "fr" {
		t.Fatalf("got %q want fr", got)
	}
}

func TestNegotiate_ResolverUnknownValueFallsThrough(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Accept-Language", "de")
	r.AddCookie(&http.Cookie{Name: "locale", Value: "klingon"})
	if got := Negotiate(qTestTranslator("en", "en", "de"), r, WithLocaleResolver(CookieLocale("locale"))).Tag; got != "de" {
		t.Fatalf("got %q want de", got)
	}
}

func TestNegotiate_ResolverOversizedValueRejected(t *testing.T) {
	if tag := negotiateWithLocaleCookie(strings.Repeat("a", 40)); tag != "en" {
		t.Fatalf("got %q want en", tag)
	}
}

func TestNegotiate_ResolverGarbageCharsRejected(t *testing.T) {
	if tag := negotiateWithLocaleCookie("<script>"); tag != "en" {
		t.Fatalf("got %q want en", tag)
	}
}

func TestNegotiate_ResolverFalseFallsThrough(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Accept-Language", "de")
	if got := Negotiate(qTestTranslator("en", "en", "de"), r, WithLocaleResolver(CookieLocale("locale"))).Tag; got != "de" {
		t.Fatalf("got %q want de", got)
	}
}

func TestNegotiate_ResolverRegionFallbackMatches(t *testing.T) {
	if tag := negotiateWithLocaleCookie("fr-CA"); tag != "fr" {
		t.Fatalf("got %q want fr", tag)
	}
}

func TestMiddleware_PassesResolverOption(t *testing.T) {
	tr := qTestTranslator("en", "en", "fr")
	var seen string
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Accept-Language", "en")
	r.AddCookie(&http.Cookie{Name: "locale", Value: "fr"})
	Middleware(tr, WithLocaleResolver(CookieLocale("locale")))(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen = tr.T(r.Context(), "k")
	})).ServeHTTP(httptest.NewRecorder(), r)
	if seen != "fr" {
		t.Fatalf("got %q want fr", seen)
	}
}

func TestAcceptLanguageWeightIsCaseInsensitive(t *testing.T) {
	tr := qTestTranslator("en", "en", "fr")
	for _, header := range []string{"en;Q=0.2, fr;q=0.8", "en;Q=0, *"} {
		if got := negotiateHeader(tr, header); got != "fr" {
			t.Errorf("%q -> %q, want fr", header, got)
		}
	}
}

func TestWildcardSkipsRefusedLocale(t *testing.T) {
	tr := qTestTranslator("en", "en", "fr")
	if got := negotiateHeader(tr, "en;q=0, *;q=1"); got != "fr" {
		t.Errorf("got %q want fr", got)
	}
	if got := negotiateHeader(tr, "de, *;q=0.5"); got != "en" {
		t.Errorf("got %q want en", got)
	}
}

func TestTruncationSkipsRefusedLocale(t *testing.T) {
	tr := qTestTranslator("en", "en", "fr")
	if got := negotiateHeader(tr, "en;q=0, en-GB;q=0.9, fr;q=0.8"); got != "fr" {
		t.Errorf("got %q want fr", got)
	}
	if got := negotiateHeader(tr, "en-GB;q=0, en-GB-oxendict, fr;q=0.8"); got != "en" {
		t.Errorf("got %q want en", got)
	}
}

func TestMalformedQDropsEntry(t *testing.T) {
	tr := qTestTranslator("de", "en", "fr", "de")
	for _, h := range []string{"fr;q=garbage, en;q=0.8", "fr;q=NaN, en;q=0.8", "fr;q=2, en;q=0.8"} {
		if got := negotiateHeader(tr, h); got != "en" {
			t.Errorf("%q -> %q, want en", h, got)
		}
	}
}

func TestRefusedAliasStaysRefused(t *testing.T) {
	tr := qTestTranslator("en", "en", "he", "id", "fr")
	for _, h := range []string{"iw-IL, iw;q=0, fr;q=0.8", "in, in;q=0, fr;q=0.8", "iw, he;q=0, fr;q=0.8"} {
		if got := negotiateHeader(tr, h); got != "fr" {
			t.Errorf("%q -> %q, want fr", h, got)
		}
	}
	if got := negotiateHeader(tr, "iw-IL;q=0, iw, fr;q=0.8"); got != "he" {
		t.Errorf("got %q want he", got)
	}
}

func TestNegotiateBareTagNeverWidens(t *testing.T) {
	c, tr := testTranslator("en", [3]string{"en", "k", "en"}, [3]string{"fr-CA", "k", "fr-ca"})
	if got := negotiateHeader(tr, "fr"); got != "en" {
		t.Fatalf("fr -> %q want en", got)
	}
	if got := negotiateHeader(tr, "fr-CA"); got != "fr-ca" {
		t.Fatalf("fr-CA -> %q want fr-ca", got)
	}
	c.Entries["fr"] = c.Entries["fr-ca"]
	if got := negotiateHeader(tr, "fr"); got != "fr" {
		t.Fatalf("fr alias -> %q want fr", got)
	}
	if got := tr.T(WithContext(t.Context(), Locale{Tag: "fr"}), "k"); got != "fr-ca" {
		t.Fatalf("alias text = %q", got)
	}
}

func TestTagBoundRunsAfterNormalising(t *testing.T) {
	tr := qTestTranslator("en", "fr", "en-us")
	for _, tc := range []struct{ header, value, want string }{
		{"X-Locale", "FR", "fr"}, {"X-Locale", " EN-US ", "en-us"},
		{"Accept-Language", "FR;q=0.9", "fr"}, {"Accept-Language", "EN-US", "en-us"}, {"X-Locale", "en_US", "en"},
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set(tc.header, tc.value)
		if got := Negotiate(tr, r).Tag; got != tc.want {
			t.Errorf("%s %q -> %q want %q", tc.header, tc.value, got, tc.want)
		}
	}
	res := LocaleResolver{Resolve: func(*http.Request) (string, bool) { return "Fr", true }}
	if got := Negotiate(tr, httptest.NewRequest(http.MethodGet, "/", nil), WithLocaleResolver(res)).Tag; got != "fr" {
		t.Errorf("resolver Fr -> %q", got)
	}
}

func TestLocaleTagsRejectEmptySegments(t *testing.T) {
	for _, tag := range []string{"-en", "en-", "en--us"} {
		if got := sanitizeTag(tag); got != "" {
			t.Errorf("malformed tag %q accepted as %q", tag, got)
		}
	}
}

func TestUnspecifiedTagsKeepPlainChain(t *testing.T) {
	previous := debug.SetMaxStack(64 << 10)
	defer debug.SetMaxStack(previous)
	for _, tc := range []struct {
		tag  string
		want []string
	}{
		{"und", []string{"und"}}, {"und-US", []string{"und-us", "und"}}, {"und-UK", []string{"und-uk", "und"}},
		{"und-Hebr", []string{"und-hebr", "und"}}, {"x-private", []string{"x-private", "x"}},
	} {
		if got := tagFallbacks(tc.tag); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %v want %v", tc.tag, got, tc.want)
		}
	}
}

func TestRegionTagFindsScriptCatalog(t *testing.T) {
	_, tr := testTranslator("en", [3]string{"en", "hi", "hello"}, [3]string{"zh-hant", "hi", "你好"})
	if got := negotiateHeader(tr, "zh-Hant-HK"); got != "zh-hant" {
		t.Errorf("negotiated %q want zh-hant", got)
	}
	if got := tr.T(inLocale("zh-hant-hk"), "hi"); got != "你好" {
		t.Errorf("T = %q", got)
	}
	if got := tagFallbacks("zh-Hant-HK"); !slices.Equal(got, []string{"zh-hant-hk", "zh-hant"}) {
		t.Errorf("tagFallbacks = %q", got)
	}
}

func TestChineseRegionsPickScript(t *testing.T) {
	for _, c := range []struct {
		catalogs     []string
		accept, want string
	}{
		{[]string{"en", "zh", "zh-hant"}, "zh-TW,zh;q=0.9,en;q=0.7", "zh-hant"},
		{[]string{"en", "zh-hans", "zh-hant"}, "zh-TW,en;q=0.7", "zh-hant"},
		{[]string{"en", "zh-hans", "zh-hant"}, "zh-HK", "zh-hant"},
		{[]string{"en", "zh-hans", "zh-hant"}, "zh-MO", "zh-hant"},
		{[]string{"en", "zh-hans", "zh-hant"}, "zh-CN", "zh-hans"},
		{[]string{"en", "zh-hans", "zh-hant"}, "zh-SG", "zh-hans"},
		{[]string{"en", "zh-hans", "zh-hant"}, "zh", "zh-hans"},
		{[]string{"en", "sr", "sr-latn"}, "sr-ME", "sr-latn"},
		{[]string{"en", "sr-cyrl", "sr-latn"}, "sr-RS", "sr-cyrl"},
		{[]string{"en", "zh"}, "zh-TW", "en"},
		{[]string{"en", "zh-hans"}, "zh-Hant-HK", "en"},
		{[]string{"en", "sr"}, "sr-Latn", "en"},
	} {
		if got := negotiateHeader(qTestTranslator("en", c.catalogs...), c.accept); got != c.want {
			t.Errorf("%v %q -> %q want %q", c.catalogs, c.accept, got, c.want)
		}
	}
}

func TestTraditionalTextSkipsSimplified(t *testing.T) {
	cat, tr := testTranslator("en", [3]string{"en", "hi", "hello"}, [3]string{"zh", "hi", "简体"})
	if got := tr.T(inLocale("zh-tw"), "hi"); got != "hello" {
		t.Errorf("got %q want hello", got)
	}
	cat.Set("zh-hant", "hi", Message{Text: "繁體"})
	if got := tr.T(inLocale("zh-tw"), "hi"); got != "繁體" {
		t.Errorf("got %q want 繁體", got)
	}
}

func checkDeprecatedTag(t *testing.T, oldTag, modern, suffix string) {
	t.Helper()
	tag := oldTag + suffix
	cat, tr := testTranslator("en", [3]string{"en", "hi", "English"}, [3]string{modern, "hi", "modern"})
	if got := negotiateHeader(tr, tag); got != modern {
		t.Errorf("%s -> %s want %s", tag, got, modern)
	}
	ctx := inLocale(tag)
	if got := tr.T(ctx, "hi"); got != "modern" {
		t.Errorf("%s text = %q", tag, got)
	}
	cat.Set(oldTag, "hi", Message{Text: "original"})
	if got := tr.T(ctx, "hi"); got != "original" {
		t.Errorf("%s lost original priority: %q", tag, got)
	}
}

func TestDeprecatedTagsFindModernCatalog(t *testing.T) {
	for _, pair := range [][2]string{{"iw", "he"}, {"in", "id"}, {"ji", "yi"}, {"tl", "fil"}, {"mo", "ro"}} {
		for _, suffix := range []string{"", "-IL"} {
			checkDeprecatedTag(t, pair[0], pair[1], suffix)
		}
	}
}

func TestMiddlewareVariesOnLocaleHeaders(t *testing.T) {
	tr := NewTranslator(NewMapCatalog(), "en")
	serve := func(ctx context.Context) []string {
		rec := httptest.NewRecorder()
		Middleware(tr)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx))
		return rec.Header().Values("Vary")
	}
	if got := strings.Join(serve(context.Background()), ","); got != "Accept-Language,X-Locale" {
		t.Errorf("Vary = %q", got)
	}
	if got := serve(WithPathLocale(context.Background(), PathLocales{Default: "en", Prefixed: []string{"es"}}, "es")); len(got) != 0 {
		t.Errorf("path locale Vary = %q", got)
	}
}

func TestCookieResolverVariesOnCookie(t *testing.T) {
	tr := NewTranslator(NewMapCatalog(), "en")
	if got := varyOf(tr, WithLocaleResolver(CookieLocale("locale"))); !slices.Contains(got, "Cookie") {
		t.Errorf("Vary = %q, want Cookie", got)
	}
	if got := varyOf(tr); slices.Contains(got, "Cookie") {
		t.Errorf("Vary = %q, want no Cookie", got)
	}
	own := LocaleResolver{Resolve: func(*http.Request) (string, bool) { return "", false }, Vary: []string{"x-user-lang"}}
	if got := varyOf(tr, WithLocaleResolver(own)); !slices.Contains(got, "X-User-Lang") {
		t.Errorf("Vary = %q, want X-User-Lang", got)
	}
}

func TestAcceptLanguageBounded(t *testing.T) {
	build := func(seg string, n int) string {
		if n == 0 {
			return ""
		}
		return strings.Repeat(seg+",", n-1) + seg
	}
	for _, tc := range []struct{ name, header string }{
		{"happy path", "fr-CA,fr;q=0.8,en;q=0.5"},
		{"comma flood bare tags", build("a", 200000)},
		{"comma flood with q", build("a;q=1.0", 200000)},
		{"empty segments flood", build("", 200000)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, _ := parseAcceptLanguage(tc.header); len(got) > 32 {
				t.Fatalf("returned %d > 32", len(got))
			}
		})
	}
	if got, _ := parseAcceptLanguage("fr-CA,fr;q=0.8,en;q=0.5"); len(got) == 0 || got[0] != "fr-ca" {
		t.Fatalf("ordering broken: %v", got)
	}
}

func benchAllocBytes(fn func()) int64 {
	return testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			fn()
		}
	}).AllocedBytesPerOp()
}

func TestAcceptLangWorkIsBounded(t *testing.T) {
	bytesFor := func(h string) int64 { return benchAllocBytes(func() { parseAcceptLanguage(h) }) }
	normal := bytesFor("en-US,en;q=0.9,fr;q=0.8")
	budget := normal*8 + 4096
	if got := bytesFor(strings.Repeat("en,", 200000)); got > budget {
		t.Errorf("SECURITY: [i18n] comma flood %d > %d", got, budget)
	}
	if got := bytesFor("en;" + strings.Repeat("q=0.1;", 200000)); got > budget {
		t.Errorf("SECURITY: [i18n] semicolon flood %d > %d", got, budget)
	}
	if got, _ := parseAcceptLanguage("fr-CA,fr;q=0.8,en;q=0.5"); len(got) == 0 || got[0] != "fr-ca" {
		t.Fatalf("ordering broken: %v", got)
	}
}

func TestNegotiatedTagIsBounded(t *testing.T) {
	tr := NewTranslator(NewMapCatalog(), "en")
	for _, bad := range []string{"../../etc/passwd", "..%2f..%2fsecrets", strings.Repeat("a", 400), "en\nX-Injected: 1", "en/../../x"} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("X-Locale", bad)
		if got := Negotiate(tr, r).Tag; got != "" && sanitizeTag(got) != got {
			t.Errorf("SECURITY: X-Locale %q -> %q", bad, got)
		}
		if got := negotiateHeader(nil, bad); got != "" && sanitizeTag(got) != got {
			t.Errorf("SECURITY: nil-translator %q -> %q", bad, got)
		}
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("X-Locale", "ja")
	if got := Negotiate(tr, r).Tag; got != "ja" {
		t.Errorf("X-Locale got %q want ja", got)
	}
}

func TestAcceptLangTagLengthBounded(t *testing.T) {
	tags, refused := parseAcceptLanguage("fr-CA, *;q=0.5, " + strings.Repeat("x-", 40) + "en, de;q=0, ../x")
	for _, tag := range append(append([]string{}, tags...), refused...) {
		if tag != "*" && sanitizeTag(tag) != tag {
			t.Errorf("SECURITY: kept unbounded tag %q", tag)
		}
	}
	if len(tags) != 2 || tags[0] != "fr-ca" || tags[1] != "*" {
		t.Errorf("lost entries: %v", tags)
	}
	tr := qTestTranslator("en", "en", "fr", "de", "es", "it", "pt", "ja", "ko", "zh", "nl")
	bytesFor := func(h string) int64 { return benchAllocBytes(func() { negotiateHeader(tr, h) }) }
	normal, hostile := bytesFor("fr-CA,fr;q=0.8"), "en"+strings.Repeat("-x", 400000)
	if got, budget := bytesFor(hostile), normal*8+4096; got > budget {
		t.Errorf("SECURITY: %d-byte tag allocated %d > %d", len(hostile), got, budget)
	}
	if got := negotiateHeader(tr, "fr-CA,fr;q=0.8"); got != "fr" {
		t.Errorf("got %q want fr", got)
	}
}

func TestSweepI18nAcceptLanguageSegmentsCapped(t *testing.T) {
	tr := qTestTranslator("en", "en", "fr")
	if got := negotiateHeader(tr, strings.Repeat(",", 600)+"fr"); got != "en" {
		t.Fatalf("read past 512 empty segments to %q", got)
	}
	if got := negotiateHeader(tr, strings.Repeat(",", 100)+"fr"); got != "fr" {
		t.Fatalf("got %q want fr", got)
	}
}

func pathSet() PathLocales {
	return PathLocales{Default: "en", Prefixed: []string{"es", "fr-ca"}}
}

func TestSplitLocalePrefix(t *testing.T) {
	for _, c := range []struct{ path, tag, rest string }{
		{"/fr-ca/pricing", "fr-ca", "/pricing"}, {"/es", "es", "/"}, {"/es/", "es", "/"},
		{"/es/a/b", "es", "/a/b"}, {"/en/pricing", "en", "/pricing"}, {"/esx/pricing", "", "/esx/pricing"},
		{"/ES/pricing", "", "/ES/pricing"}, {"/fr/pricing", "", "/fr/pricing"}, {"/", "", "/"}, {"", "", ""},
	} {
		if tag, rest := pathSet().Split(c.path); tag != c.tag || rest != c.rest {
			t.Errorf("Split(%q) = %q, %q; want %q, %q", c.path, tag, rest, c.tag, c.rest)
		}
	}
}

func FuzzSplitLocalePrefix(f *testing.F) {
	for _, s := range []string{"/es/a", "/es", "/en/", "/", "", "//es", "/es//x", "/fr-ca?x"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, path string) {
		set := pathSet()
		tag, rest := set.Split(path)
		if tag == "" {
			if rest != path {
				t.Fatalf("no tag but rest %q != %q", rest, path)
			}
			return
		}
		if tag != set.Default && !slices.Contains(set.Prefixed, tag) {
			t.Fatalf("tag %q not in set", tag)
		}
		if !strings.HasPrefix(rest, "/") {
			t.Fatalf("rest %q missing /", rest)
		}
		if got := "/" + tag + strings.TrimSuffix(rest, "/"); rest != "/" && got != strings.TrimSuffix(path, "/") {
			t.Fatalf("Split(%q) lost bytes: %q + %q", path, tag, rest)
		}
	})
}

func TestNewPathLocales(t *testing.T) {
	tr := qTestTranslator("en", "en", "fr", "es")
	got, err := NewPathLocales(tr)
	if err != nil || got.Default != "en" || !slices.Equal(got.Prefixed, []string{"es", "fr"}) {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	if _, err := NewPathLocales(qTestTranslator("", "en")); err == nil {
		t.Fatal("no fallback: want error")
	}
	if _, err := NewPathLocales(nil); err == nil {
		t.Fatal("nil translator: want error")
	}
}

func TestPathLocaleRejectsOddTags(t *testing.T) {
	if _, err := NewPathLocales(qTestTranslator("en", "en", "fr_FR")); err == nil {
		t.Fatal("odd tag accepted")
	}
}

func TestPrefixWinsOverCookie(t *testing.T) {
	tr := qTestTranslator("en", "en", "es", "de")
	r := httptest.NewRequest("GET", "/x", nil)
	r.Header.Set("Accept-Language", "de")
	r.Header.Set("X-Locale", "de")
	r = r.WithContext(WithPathLocale(r.Context(), pathSet(), "es"))
	if got := Negotiate(tr, r, WithLocaleResolver(LocaleResolver{Resolve: func(*http.Request) (string, bool) { return "de", true }})).Tag; got != "es" {
		t.Fatalf("Negotiate = %q want es", got)
	}
}

func TestPathPrefixAndLocalePath(t *testing.T) {
	ctx := context.Background()
	if PathPrefix(ctx) != "" || LocalePath(ctx, "es", "/a") != "/a" {
		t.Fatal("no path locale: want no prefix")
	}
	es := WithPathLocale(ctx, pathSet(), "es")
	if PathPrefix(es) != "/es" || PathPrefix(WithPathLocale(ctx, pathSet(), "en")) != "" {
		t.Fatal("unexpected PathPrefix")
	}
	for _, c := range []struct{ tag, path, want string }{
		{"es", "/a", "/es/a"}, {"es", "/", "/es"}, {"en", "/a", "/a"}, {"de", "/a", "/a"}, {"fr-ca", "/a?q=1", "/fr-ca/a?q=1"},
	} {
		if got := LocalePath(es, c.tag, c.path); got != c.want {
			t.Errorf("LocalePath(%q, %q) = %q want %q", c.tag, c.path, got, c.want)
		}
	}
}

func TestLocaleRootPathWithFragment(t *testing.T) {
	if got := (PathLocales{Default: "en", Prefixed: []string{"fr"}}).Path("fr", "/#about"); got != "/fr#about" {
		t.Fatalf("localized fragment URL = %q", got)
	}
}

func TestZeroPathLocalesDoesNotStripEmptySegment(t *testing.T) {
	var set PathLocales
	if tag, rest := set.Split("//other"); tag != "" || rest != "//other" {
		t.Fatalf("Split = (%q, %q)", tag, rest)
	}
}

var (
	testPhrase    = Define("test.phrase.too_long", "must be at most {{max}} characters")
	testFrame     = Define("test.phrase.bad_filter", "invalid filters: {{detail}}")
	testWrapFrame = Define("test.phrase.nested", "nested {{key}}: {{detail}}")
	sweepRefusal  = Define("sweep.test.refusal", "the upload is too large")
)

func TestPhraseEnglishWithoutTranslator(t *testing.T) {
	if got := testPhrase.Text(context.Background(), map[string]any{"max": 80}); got != "must be at most 80 characters" {
		t.Fatalf("Text = %q", got)
	}
}

func TestPhraseUsesContextTranslator(t *testing.T) {
	_, tr := testTranslator("en", [3]string{"fr", "test.phrase.too_long", "{{max}} caractères au plus"})
	if got := testPhrase.Text(WithTranslator(inLocale("fr"), tr), map[string]any{"max": 80}); got != "80 caractères au plus" {
		t.Fatalf("Text = %q", got)
	}
}

func TestPhraseCatalogMissFallsBack(t *testing.T) {
	ctx := WithTranslator(inLocale("fr"), NewTranslator(NewMapCatalog(), "en"))
	if got := testPhrase.Text(ctx, map[string]any{"max": 3}); got != "must be at most 3 characters" {
		t.Fatalf("Text = %q", got)
	}
}

func TestPhraseCodeIsLastSegment(t *testing.T) {
	if testPhrase.Code() != "too_long" || testPhrase.Key() != "test.phrase.too_long" || testPhrase.English() != "must be at most {{max}} characters" {
		t.Fatalf("Code/Key/English mismatch")
	}
}

func TestPhrasesListsDefinitions(t *testing.T) {
	if got := Phrases()["test.phrase.too_long"]; got != testPhrase.English() {
		t.Fatalf("Phrases()[key] = %q", got)
	}
}

func TestDefineRefusesConflict(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("redefining key did not panic")
		}
	}()
	Define("test.phrase.too_long", "something else")
}

func TestDefineRefusesBadKeys(t *testing.T) {
	for _, key := range []string{"", "nodot", "has space.x", "trailing.", ".leading", "ctl.\x01"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("Define(%q) did not panic", key)
				}
			}()
			Define(key, "text")
		}()
	}
}

func TestErrorTextPrefersPhrasedError(t *testing.T) {
	err := fmt.Errorf("wrapped: %w", NewError(testPhrase, map[string]any{"max": 2}))
	if text, code := ErrorText(context.Background(), err, testFrame); text != "must be at most 2 characters" || code != "too_long" {
		t.Fatalf("got %q %q", text, code)
	}
	emptyErr := NewError(testPhrase)
	emptyErr.Params["max"] = 5
	if got := emptyErr.Error(); got != "must be at most 5 characters" {
		t.Fatalf("Error() = %q", got)
	}
	emptyExplicit := NewError(testPhrase, map[string]any{})
	emptyExplicit.Params["max"] = 7
	if got := emptyExplicit.Error(); got != "must be at most 7 characters" {
		t.Fatalf("Error() = %q", got)
	}
}

func TestWrapTranslatesCause(t *testing.T) {
	_, tr := testTranslator("en",
		[3]string{"fr", "test.phrase.too_long", "{{max}} caractères au plus"},
		[3]string{"fr", "test.phrase.nested", "imbriqué {{key}} : {{detail}}"},
	)
	ctx := WithTranslator(inLocale("fr"), tr)
	cause := NewError(testPhrase, map[string]any{"max": 2})
	err := Wrap(testWrapFrame, cause, map[string]any{"key": "a.b"})
	if text, code := ErrorText(ctx, err, testFrame); text != "imbriqué a.b : 2 caractères au plus" || code != "too_long" {
		t.Fatalf("got %q %q", text, code)
	}
	if err.Error() != "nested a.b: must be at most 2 characters" || !errors.Is(err, cause) {
		t.Fatalf("Wrap contract broken: %v", err)
	}
}

func TestWrapPlainCauseKeepsFrameCode(t *testing.T) {
	err := Wrap(testWrapFrame, errors.New("boom"), map[string]any{"key": "k"})
	if text, code := ErrorText(context.Background(), err, testFrame); text != "nested k: boom" || code != "nested" {
		t.Fatalf("got %q %q", text, code)
	}
}

func TestErrorTextFramesPlainError(t *testing.T) {
	if text, code := ErrorText(context.Background(), errors.New("unknown op"), testFrame); text != "invalid filters: unknown op" || code != "bad_filter" {
		t.Fatalf("got %q %q", text, code)
	}
}

func TestErrorTextZeroFrameKeepsAppText(t *testing.T) {
	if text, code := ErrorText(context.Background(), errors.New("stock too low"), Phrase{}); text != "stock too low" || code != "" {
		t.Fatalf("got %q %q", text, code)
	}
}

func TestZeroPhraseTextIsEmpty(t *testing.T) {
	var p Phrase
	if got := p.Text(context.Background()); got != "" {
		t.Fatalf("zero Phrase Text = %q", got)
	}
}

func TestHTTPErrorTranslates(t *testing.T) {
	_, tr := testTranslator("en", [3]string{"fr", "error.not_found", "introuvable"})
	w := httptest.NewRecorder()
	HTTPError(w, httptest.NewRequest("GET", "/x", nil).WithContext(WithTranslator(inLocale("fr"), tr)), http.StatusNotFound, StatusPhrase(http.StatusNotFound))
	if w.Code != 404 || w.Body.String() != "introuvable\n" || w.Header().Get("Content-Type") != "text/plain; charset=utf-8" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("got %d %q %v", w.Code, w.Body.String(), w.Header())
	}
}

func TestHTTPErrorUntranslatedIsStatusText(t *testing.T) {
	w := httptest.NewRecorder()
	HTTPError(w, httptest.NewRequest("GET", "/", nil), http.StatusMethodNotAllowed, StatusPhrase(http.StatusMethodNotAllowed))
	if w.Body.String() != "Method Not Allowed\n" {
		t.Fatalf("body %q", w.Body.String())
	}
}

func TestStatusPhraseUnnamedCodeIsZero(t *testing.T) {
	if !StatusPhrase(299).IsZero() {
		t.Error("StatusPhrase(299) should be zero")
	}
}

func TestStatusPhraseEveryNamedError(t *testing.T) {
	for code := 400; code < 600; code++ {
		if http.StatusText(code) != "" && StatusPhrase(code).IsZero() {
			t.Errorf("StatusPhrase(%d) is zero", code)
		}
	}
}

func TestHTTPErrorZeroPhraseUsesStatusText(t *testing.T) {
	w := httptest.NewRecorder()
	HTTPError(w, httptest.NewRequest("GET", "/", nil), http.StatusTeapot, Phrase{})
	if w.Body.String() != "I'm a teapot\n" {
		t.Fatalf("body %q", w.Body.String())
	}
}

func TestHTTPErrorNilRequest(t *testing.T) {
	w := httptest.NewRecorder()
	HTTPError(w, nil, http.StatusForbidden, StatusPhrase(http.StatusForbidden))
	if w.Body.String() != "Forbidden\n" {
		t.Fatalf("body %q", w.Body.String())
	}
}

func TestSweepI18nHTTPErrorWritesOwnPhraseUntranslated(t *testing.T) {
	w := httptest.NewRecorder()
	HTTPError(w, httptest.NewRequest("GET", "/", nil), 413, sweepRefusal)
	if got := strings.TrimSpace(w.Body.String()); got != "the upload is too large" {
		t.Fatalf("body = %q", got)
	}
}

func TestHTTPErrorClampsStatus(t *testing.T) {
	for _, status := range []int{0, 42, http.StatusOK, http.StatusFound, 600} {
		w := httptest.NewRecorder()
		func() {
			defer func() {
				if v := recover(); v != nil {
					t.Errorf("status %d panicked: %v", status, v)
				}
			}()
			HTTPError(w, httptest.NewRequest("GET", "/", nil), status, StatusPhrase(status))
		}()
		if w.Code != http.StatusInternalServerError {
			t.Errorf("status %d: sent %d", status, w.Code)
		}
	}
	w := httptest.NewRecorder()
	HTTPError(w, httptest.NewRequest("GET", "/", nil), http.StatusTeapot, StatusPhrase(http.StatusTeapot))
	if w.Code != http.StatusTeapot {
		t.Fatalf("4xx got %d", w.Code)
	}
}
