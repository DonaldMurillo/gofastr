package i18n

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

func testTranslator(fallback string, kvs ...[3]string) (*MapCatalog, *Translator) {
	c := NewMapCatalog()
	for _, kv := range kvs {
		c.Set(kv[0], kv[1], Message{Text: kv[2]})
	}
	return c, NewTranslator(c, fallback)
}

func TestTranslator_LooksUpInLocaleThenFallback(t *testing.T) {
	_, tr := testTranslator("en", [3]string{"en", "welcome", "Hello, {{name}}!"}, [3]string{"fr", "welcome", "Bonjour, {{name}} !"})
	for _, tc := range []struct{ tag, want string }{{"en", "Hello, Alice!"}, {"fr", "Bonjour, Alice !"}, {"de", "Hello, Alice!"}} {
		if got := tr.T(inLocale(tc.tag), "welcome", map[string]any{"name": "Alice"}); got != tc.want {
			t.Fatalf("%s: got %q want %q", tc.tag, got, tc.want)
		}
	}
}

func TestTranslator_LanguageBaseFallback(t *testing.T) {
	_, tr := testTranslator("en", [3]string{"fr", "hi", "Salut"})
	if got := tr.T(inLocale("fr-CA"), "hi"); got != "Salut" {
		t.Fatalf("fr-CA->fr fallback: got %q", got)
	}
}

func TestTranslator_MissingKeyReturnsKey(t *testing.T) {
	if got := NewTranslator(NewMapCatalog(), "en").T(context.Background(), "no.such.key"); got != "no.such.key" {
		t.Fatalf("missing key: got %q", got)
	}
}

func TestInterpolate_LeavesUnknownPlaceholdersIntact(t *testing.T) {
	if got := Fill("Hello, {{name}}! You are {{role}}.", map[string]any{"name": "Bob"}); !strings.Contains(got, "Bob") || !strings.Contains(got, "{{role}}") {
		t.Fatalf("Fill = %q", got)
	}
}

func TestInterpolate_PreservesUnbalancedBraces(t *testing.T) {
	if got := Fill("Look at this {{unclosed", map[string]any{"x": 1}); got != "Look at this {{unclosed" {
		t.Fatalf("unbalanced braces mangled: %q", got)
	}
}

func TestTranslator_PluralEnglish(t *testing.T) {
	c := NewMapCatalog()
	c.Set("en", "cart.items", Message{Plural: map[string]string{"one": "1 item in cart", "other": "{{count}} items in cart"}})
	tr, ctx := NewTranslator(c, "en"), inLocale("en")
	for _, tc := range []struct {
		n    int
		want string
	}{{0, "0 items in cart"}, {1, "1 item in cart"}, {2, "2 items in cart"}, {99, "99 items in cart"}} {
		if got := tr.T(ctx, "cart.items", map[string]any{"count": tc.n}); got != tc.want {
			t.Errorf("n=%d: got %q want %q", tc.n, got, tc.want)
		}
	}
}

func TestTranslator_PluralRussianCLDR(t *testing.T) {
	c := NewMapCatalog()
	c.Set("ru", "items", Message{Plural: map[string]string{
		"one": "{{count}} штука", "few": "{{count}} штуки", "many": "{{count}} штук", "other": "{{count}} штуки (дробь)",
	}})
	tr, ctx := NewTranslator(c, "ru"), inLocale("ru")
	for _, tc := range []struct {
		n    any
		want string
	}{
		{1, "1 штука"}, {2, "2 штуки"}, {5, "5 штук"}, {11, "11 штук"},
		{21, "21 штука"}, {22, "22 штуки"}, {25, "25 штук"}, {1.5, "1,5 штуки (дробь)"},
	} {
		if got := tr.T(ctx, "items", map[string]any{"count": tc.n}); got != tc.want {
			t.Errorf("n=%v: got %q want %q", tc.n, got, tc.want)
		}
	}
}

func TestPluralCategoryCLDR(t *testing.T) {
	for _, tc := range []struct {
		tag   string
		count any
		want  string
	}{
		{"ar", 0, "zero"}, {"ar", 1, "one"}, {"ar", 2, "two"}, {"ar", 3, "few"}, {"ar", 11, "many"}, {"ar", 100, "other"},
		{"fr", 1.5, "one"}, {"fr", 2, "other"}, {"fr", 1_000_000, "many"}, {"fr", 2_000_000, "many"}, {"fr", 1_000_001, "other"},
		{"pt", 0, "one"}, {"pt-PT", 0, "other"}, {"pt-AO", 0, "other"}, {"zh-Hant-TW", 1, "other"},
		{"en", "100000000000000000000000001", "other"}, {"en", "000000000000000000000000001", "one"},
		{"en", 1, "one"}, {"en", "1.0", "other"}, {"en", -1, "one"}, {"en", uint64(1), "one"},
		{"ja", 1, "other"}, {"pl", 22, "few"}, {"pl", 25, "many"}, {"zz-not-a-tag", 1, "one"},
		{"ru", "100000000000000000000000021", "one"}, {"ru", "100000000000000000000000000", "many"}, {"fr", "100000000000000000000000000", "many"},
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

func TestCountOperandsRefusesNonNumbers(t *testing.T) {
	for _, v := range []any{math.NaN(), math.Inf(1), "1e3", "one", "", "1.2.3", true} {
		if _, ok := countOperands(map[string]any{"count": v}); ok {
			t.Errorf("%v: read as a count", v)
		}
	}
}

func TestTranslator_PluralNoCountUsesOther(t *testing.T) {
	c := NewMapCatalog()
	c.Set("en", "x", Message{Plural: map[string]string{"one": "one", "other": "other"}})
	if got := NewTranslator(c, "en").T(inLocale("en"), "x"); got != "other" {
		t.Fatalf("no count: got %q", got)
	}
}

func TestLoadJSONCatalog_FlattensNestedKeysAndDetectsPluralBuckets(t *testing.T) {
	fsys := fstest.MapFS{
		"en.json": &fstest.MapFile{Data: []byte(`{"welcome":"Hello, {{name}}!","cart":{"items":{"one":"1 item","other":"{{count}} items"},"empty":"Your cart is empty"}}`)},
		"fr.json": &fstest.MapFile{Data: []byte(`{"welcome":"Bonjour, {{name}} !"}`)},
	}
	cat, err := LoadJSONCatalog(fsys, ".")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if m, ok := cat.Get("en", "welcome"); !ok || m.Text != "Hello, {{name}}!" {
		t.Fatalf("welcome: %+v %v", m, ok)
	}
	if m, ok := cat.Get("en", "cart.empty"); !ok || m.Text != "Your cart is empty" {
		t.Fatalf("cart.empty: %+v %v", m, ok)
	}
	if m, ok := cat.Get("en", "cart.items"); !ok || m.Plural["one"] != "1 item" {
		t.Fatalf("cart.items: %+v %v", m, ok)
	}
	if m, ok := cat.Get("fr", "welcome"); !ok || m.Text != "Bonjour, {{name}} !" {
		t.Fatalf("fr welcome: %+v %v", m, ok)
	}
}

func TestPackageT_UsesDefault(t *testing.T) {
	_, tr := testTranslator("en", [3]string{"en", "hello", "hi"})
	prev := Default()
	SetDefault(tr)
	defer SetDefault(prev)
	if got := T(inLocale("en"), "hello"); got != "hi" {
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

func TestCatalogOwnsPluralMaps(t *testing.T) {
	c := NewMapCatalog()
	msg := Message{Plural: map[string]string{"one": "one item", "other": "many items"}}
	c.Set("en", "items", msg)
	msg.Plural["one"] = "changed by setter"
	got, _ := c.Get("en", "items")
	if got.Plural["one"] != "one item" {
		t.Errorf("Set retained caller's mutable plural map: %+v", got)
	}
	got.Plural["other"] = "changed by reader"
	if again, _ := c.Get("en", "items"); again.Plural["other"] != "many items" {
		t.Errorf("Get exposed stored plural map: %+v", again)
	}
}

func TestInterpolatedValueNotReexpanded(t *testing.T) {
	cat := NewMapCatalog()
	cat.Set("en", "welcome", Message{Text: "Hi {{name}}!"})
	cat.Set("en", "items", Message{Plural: map[string]string{"one": "{{count}} item for {{name}}", "other": "{{count}} items for {{name}}"}})
	tr, ctx := NewTranslator(cat, "en"), context.Background()
	for _, c := range []struct {
		key    string
		params map[string]any
		want   string
	}{
		{"welcome", map[string]any{"name": "{{admin}}"}, "Hi {{admin}}!"},
		{"welcome", map[string]any{"name": "{{name}}"}, "Hi {{name}}!"},
		{"items", map[string]any{"count": 2, "name": "{{count}}"}, "2 items for {{count}}"},
	} {
		if got := tr.T(ctx, c.key, c.params); got != c.want {
			t.Errorf("T(%q, %v) = %q, want %q", c.key, c.params, got, c.want)
		}
	}
	if got := tr.T(ctx, "welcome", map[string]any{"name": "{{secret}}"}); !strings.Contains(got, "{{secret}}") || strings.Contains(got, "(redacted)") {
		t.Errorf("value placeholder mangled: %q", got)
	}
}

func TestPluralCountHostileShapesSafe(t *testing.T) {
	cat := NewMapCatalog()
	cat.Set("en", "items", Message{Plural: map[string]string{"one": "ONE", "other": "OTHER"}})
	tr, ctx := NewTranslator(cat, "en"), context.Background()
	for _, p := range []map[string]any{{"count": "not-a-number"}, {"count": true}, {"count": map[string]any{}}, {"count": "99999999999999999999999"}, {"count": nil}} {
		if got := tr.T(ctx, "items", p); got != "OTHER" {
			t.Errorf("T(items, %v) = %q, want OTHER", p, got)
		}
	}
	if got := tr.T(ctx, "items", map[string]any{"count": 1}); got != "ONE" {
		t.Errorf("numeric count 1 = %q", got)
	}
	if got := tr.T(ctx, "items", map[string]any{"n": "3"}); got != "OTHER" {
		t.Errorf(`string count "3" = %q`, got)
	}
}

func TestNilSurfacesReturnBareKey(t *testing.T) {
	ctx := context.Background()
	var nilTr *Translator
	if got := nilTr.T(ctx, "greeting"); got != "greeting" {
		t.Errorf("nil Translator T = %q", got)
	}
	if got := NewTranslator(nil, "en").T(ctx, "greeting"); got != "greeting" {
		t.Errorf("nil catalog T = %q", got)
	}
	cat := NewMapCatalog()
	cat.Set("en", "greeting", Message{Text: "hello"})
	if got := NewTranslator(cat, "").T(context.WithValue(ctx, ctxKey{}, Locale{Tag: "fr"}), "greeting"); got != "greeting" {
		t.Errorf("missing-locale lookup = %q", got)
	}
}

var (
	checkGreet = Define("checktest.greet", "Hello, {{name}}")
	checkCount = Define("checktest.count", "{{n}} results for {{q}}")
	checkWord  = Define("checktest.word", "Save")
	checkGlyph = Define("checktest.glyph", "…")
	cartItems  = Define("plural_miss_test.cart.items", "{{count}} items")
)

func TestPluralWithNoFormFallsBack(t *testing.T) {
	cat := NewMapCatalog()
	cat.Set("fr", cartItems.Key(), Message{Plural: map[string]string{"one": "{{count}} article"}})
	ctx := WithTranslator(inLocale("fr"), NewTranslator(cat, "en"))
	if got := cartItems.Text(ctx, map[string]any{"count": 2}); got != "2 items" {
		t.Errorf("count 2 = %q", got)
	}
	if got := cartItems.Text(ctx, map[string]any{"count": 1}); got != "1 article" {
		t.Errorf("count 1 = %q", got)
	}
	if got := cartItems.Text(ctx); got != "{{count}} items" {
		t.Errorf("no count = %q", got)
	}
}

func TestCheckReportsPluralWithoutOther(t *testing.T) {
	cat := NewMapCatalog()
	cat.Set("fr", cartItems.Key(), Message{Plural: map[string]string{"one": "{{count}} article"}})
	for _, is := range CheckCatalog(cat, "fr") {
		if is.Key == cartItems.Key() && is.Problem == ProblemNoOther {
			return
		}
	}
	t.Errorf("CheckCatalog did not report %s as %q", cartItems.Key(), ProblemNoOther)
}

func TestCheckCatalogFindsEachProblem(t *testing.T) {
	c := NewMapCatalog()
	c.Set("fr", "checktest.greet", Message{Text: "Bonjour, {{nom}}"})
	c.Set("fr", "checktest.count", Message{Plural: map[string]string{"one": "Un résultat pour {{q}}", "other": "{{n}} résultats pour {{q}}"}})
	c.Set("fr", "checktest.gone", Message{Text: "Parti"})
	c.Set("fr", "entity.invoices.singular", Message{Text: "Facture"})
	var summary []string
	for _, is := range CheckCatalog(c, "fr", Skip("entity."), Require("checktest.")) {
		summary = append(summary, is.Key+" "+string(is.Problem))
	}
	want := []string{"checktest.gone unknown key", "checktest.greet placeholders differ", "checktest.word missing"}
	if !slices.Equal(summary, want) {
		t.Fatalf("issues = %q want %q", summary, want)
	}
}

func TestCheckCatalogPluralMustCoverEnglish(t *testing.T) {
	c := NewMapCatalog()
	c.Set("de", "checktest.count", Message{Plural: map[string]string{"one": "Ein Ergebnis", "other": "{{n}} Ergebnisse"}})
	if got := CheckCatalog(c, "de"); len(got) != 1 || got[0].Problem != ProblemPlaceholders {
		t.Fatalf("got %+v", got)
	}
}

func TestCheckCatalogPluralFormKeepsParams(t *testing.T) {
	c := NewMapCatalog()
	c.Set("fr", "checktest.count", Message{Plural: map[string]string{"one": "Un résultat", "other": "{{n}} résultats pour {{q}}"}})
	if got := CheckCatalog(c, "fr"); len(got) != 1 || got[0].Problem != ProblemPlaceholders {
		t.Fatalf("got %+v", got)
	}
}

func TestCheckCatalogSpacedPlaceholder(t *testing.T) {
	c := NewMapCatalog()
	c.Set("fr", "checktest.greet", Message{Text: "Bonjour, {{ name }}"})
	if got := CheckCatalog(c, "fr"); len(got) != 1 || got[0].Problem != ProblemPlaceholders {
		t.Fatalf("got %+v", got)
	}
}

func TestCheckCatalogCleanAndNil(t *testing.T) {
	c := NewMapCatalog()
	c.Set("es", "checktest.greet", Message{Text: "Hola, {{name}}"})
	if got := CheckCatalog(c, "es"); len(got) != 0 {
		t.Fatalf("clean catalog reported %+v", got)
	}
	if got := CheckCatalog(nil, "es"); len(got) != 0 {
		t.Fatalf("nil catalog reported %+v", got)
	}
}

func TestPlaceholdersSortedDistinct(t *testing.T) {
	if got := Placeholders("{{b}} and {{a}} and {{b}} and {single} and {{open"); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("Placeholders = %q", got)
	}
}

func expandSampleRange(t *testing.T, item string) []string {
	t.Helper()
	lo, hi, isRange := strings.Cut(item, "~")
	if !isRange {
		return []string{item}
	}
	_, frac, _ := strings.Cut(lo, ".")
	scale := len(frac)
	a, err1 := strconv.Atoi(strings.ReplaceAll(lo, ".", ""))
	b, err2 := strconv.Atoi(strings.ReplaceAll(hi, ".", ""))
	if err1 != nil || err2 != nil || a > b {
		t.Fatalf("sample range %q", item)
	}
	out := make([]string, 0, b-a+1)
	for v := a; v <= b; v++ {
		digits := strconv.Itoa(v)
		if scale == 0 {
			out = append(out, digits)
			continue
		}
		for len(digits) <= scale {
			digits = "0" + digits
		}
		out = append(out, digits[:len(digits)-scale]+"."+digits[len(digits)-scale:])
	}
	return out
}

func expandSamples(t *testing.T, s string) []string {
	t.Helper()
	var out []string
	for _, sec := range strings.Split(s, "@") {
		_, items, _ := strings.Cut(sec, " ")
		for _, item := range strings.Split(items, ",") {
			item = strings.TrimSpace(item)
			if item == "" || item == "…" || strings.ContainsAny(item, "ce") {
				continue
			}
			out = append(out, expandSampleRange(t, item)...)
		}
	}
	return out
}

func checkPluralSampleList(t *testing.T, id, want, list string) int {
	t.Helper()
	samples := expandSamples(t, list)
	for _, n := range samples {
		ops, ok := decimalOperands(n)
		if !ok {
			t.Fatalf("%s %s: sample %q is no decimal", id, want, n)
		}
		if got := pluralCategory(id, ops); got != want {
			t.Errorf("%s %s: got %q want %q", id, n, got, want)
		}
	}
	return len(samples)
}

func checkPluralSampleSet(t *testing.T, id string, lists [6]string) int {
	t.Helper()
	for _, cond := range pluralRulesFor(id) {
		if cond != "" {
			if _, err := parsePluralCond(cond); err != nil {
				t.Errorf("%s: %v", id, err)
			}
		}
	}
	checked := 0
	for ci, list := range lists {
		want := "other"
		if ci < len(pluralNames) {
			want = pluralNames[ci]
		}
		checked += checkPluralSampleList(t, id, want, list)
	}
	return checked
}

func TestPluralRulesMatchCLDRSamples(t *testing.T) {
	if len(cldrPluralSamples) < 200 {
		t.Fatalf("only %d rule sets in the samples table", len(cldrPluralSamples))
	}
	checked := 0
	for id, lists := range cldrPluralSamples {
		checked += checkPluralSampleSet(t, id, lists)
	}
	if checked < 10000 {
		t.Fatalf("checked only %d samples", checked)
	}
}

func TestDocLang(t *testing.T) {
	cat, tr := testTranslator("fr", [3]string{"fr", "k", "v"}, [3]string{"ar", "k", "v"})
	noFallback := NewTranslator(cat, "")
	at := func(tr *Translator, tag string) context.Context {
		ctx := inLocale(tag)
		if tr != nil {
			ctx = WithTranslator(ctx, tr)
		}
		return ctx
	}
	for _, c := range []struct {
		name string
		ctx  context.Context
		want string
	}{
		{"catalog locale", at(tr, "ar"), "ar"},
		{"region of a catalog locale", at(tr, "fr-ca"), "fr-ca"},
		{"unknown tag reads the fallback", at(tr, "zz"), "fr"},
		{"unknown tag without a fallback is English", at(noFallback, "zz"), "en"},
		{"no translator is English", at(nil, "ar"), "en"},
		{"no locale", context.Background(), "en"},
	} {
		if got := DocLang(c.ctx); got != c.want {
			t.Errorf("%s: DocLang = %q; want %q", c.name, got, c.want)
		}
	}
}

func TestCatalogLocale(t *testing.T) {
	_, tr := testTranslator("en", [3]string{"es", "k", "v"}, [3]string{"fr-ca", "k", "v"})
	for tag, want := range map[string]string{"es": "es", "es-mx": "es", "fr-ca": "fr-ca", "zz-attacker": "en", "": "en"} {
		if got := CatalogLocale(WithTranslator(inLocale(tag), tr)); got != want {
			t.Errorf("CatalogLocale(%q) = %q; want %q", tag, got, want)
		}
	}
}

func setLocaleEnv(t *testing.T, language, lcAll, lcMessages, lang string) {
	t.Helper()
	t.Setenv("LANGUAGE", language)
	t.Setenv("LC_ALL", lcAll)
	t.Setenv("LC_MESSAGES", lcMessages)
	t.Setenv("LANG", lang)
}

func TestEnvLocale(t *testing.T) {
	_, tr := testTranslator("en", [3]string{"fr", "k", "v"}, [3]string{"de", "k", "v"})
	for _, c := range []struct {
		name                           string
		language, lcAll, lcMessages, l string
		want                           string
	}{
		{"LANG with region and charset", "", "", "", "fr_CA.UTF-8", "fr"},
		{"LC_ALL beats LANG", "", "de_DE.UTF-8", "", "fr_FR.UTF-8", "de"},
		{"LC_MESSAGES beats LANG", "", "", "de_AT@euro", "fr_FR", "de"},
		{"LANGUAGE list, first catalog hit", "pt:de:fr", "", "", "fr_FR", "de"},
		{"C locale is no preference", "", "C", "", "", "en"},
		{"POSIX locale is no preference", "", "", "", "POSIX", "en"},
		{"garbage falls back", "", "", "", "../../etc", "en"},
		{"unset falls back", "", "", "", "", "en"},
	} {
		t.Run(c.name, func(t *testing.T) {
			setLocaleEnv(t, c.language, c.lcAll, c.lcMessages, c.l)
			if got := EnvLocale(tr).Tag; got != c.want {
				t.Errorf("EnvLocale = %q; want %q", got, c.want)
			}
		})
	}
	t.Run("no translator takes the first tag", func(t *testing.T) {
		setLocaleEnv(t, "", "", "", "pt_BR.UTF-8")
		if got := EnvLocale(nil).Tag; got != "pt-br" {
			t.Errorf("EnvLocale(nil) = %q; want pt-br", got)
		}
	})
}

func TestEnvLocaleScriptModifier(t *testing.T) {
	_, tr := testTranslator("en", [3]string{"sr", "k", "v"}, [3]string{"sr-latn", "k", "v"}, [3]string{"uz-cyrl", "k", "v"})
	for _, c := range []struct{ lang, want string }{
		{"sr_RS.UTF-8@latin", "sr-latn"}, {"sr_RS@latin", "sr-latn"}, {"uz_UZ.UTF-8@cyrillic", "uz-cyrl"},
		{"sr_RS.UTF-8", "sr"}, {"sr_RS@euro", "sr"},
	} {
		setLocaleEnv(t, "", "", "", c.lang)
		if got := EnvLocale(tr).Tag; got != c.want {
			t.Errorf("LANG=%s: EnvLocale = %q; want %q", c.lang, got, c.want)
		}
	}
	if got := posixTag("sr_RS.UTF-8@latin"); got != "sr-latn-rs" {
		t.Errorf("posixTag = %q; want sr-latn-rs", got)
	}
}

func TestLanguageNameIsEndonym(t *testing.T) {
	for _, c := range []struct{ tag, want string }{
		{"en", "English"}, {"es", "Español"}, {"fr", "Français"}, {"de", "Deutsch"}, {"ja", "日本語"},
		{"pt-br", "Português (Brasil)"}, {"es-419", "Español latinoamericano"}, {"zz", "zz"}, {"", ""},
	} {
		if got := LanguageName(c.tag); got != c.want {
			t.Errorf("LanguageName(%q) = %q, want %q", c.tag, got, c.want)
		}
	}
}

func TestLanguageNameSplitsRegionTwins(t *testing.T) {
	if got := LanguageName("en-xa"); got == LanguageName("en") {
		t.Fatalf("LanguageName(en-xa) = %q, same as en", got)
	}
}

func TestHTTPErrorForNeverSendsTheErrorsOwnText(t *testing.T) {
	phrased := NewError(ReasonInvalidForm)
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"plain error", errors.New("pq: password leaked"), http.StatusText(http.StatusBadRequest)},
		{"phrased error", phrased, ReasonInvalidForm.English()},
		{"wrapped phrased error", fmt.Errorf("decode: %w", phrased), ReasonInvalidForm.English()},
		{"phrased error with no phrase", &Error{}, http.StatusText(http.StatusBadRequest)},
		{"nil error", nil, http.StatusText(http.StatusBadRequest)},
	} {
		rec := httptest.NewRecorder()
		HTTPErrorFor(rec, httptest.NewRequest(http.MethodGet, "/", nil), http.StatusBadRequest, tc.err)
		if rec.Code != http.StatusBadRequest || rec.Body.String() != tc.want+"\n" {
			t.Errorf("%s: wrote %d %q, want 400 %q", tc.name, rec.Code, rec.Body.String(), tc.want)
		}
	}
}

func TestContextHelpersAndNilReceivers(t *testing.T) {
	var nilCtx context.Context
	var nilTr *Translator
	_, tr := testTranslator("EN", [3]string{"fr", "k", "v"}, [3]string{"de", "k", "v"})
	if nilTr.Fallback() != "" || nilTr.Locales() != nil || NewTranslator(nil, "en").Locales() != nil {
		t.Error("a translator without a catalog reported locales or a fallback")
	}
	if tr.Fallback() != "en" || !slices.Equal(tr.Locales(), []string{"de", "fr"}) || (Locale{Tag: "es"}).String() != "es" {
		t.Errorf("fallback=%q locales=%v", tr.Fallback(), tr.Locales())
	}
	if TranslatorFrom(nilCtx) != nil || TranslatorFrom(context.Background()) != nil || TranslatorFrom(WithTranslator(nilCtx, tr)) != tr {
		t.Error("TranslatorFrom did not return exactly the translator WithTranslator attached")
	}
	set := PathLocales{Default: "en", Prefixed: []string{"es", "fr"}}
	if !slices.Equal(set.All(), []string{"en", "es", "fr"}) {
		t.Errorf("All() = %v", set.All())
	}
	if _, _, ok := PathLocale(nilCtx); ok {
		t.Error("PathLocale(nil) reported a path locale")
	}
	if PathLocaleStripped(nilCtx) || PathLocaleStripped(context.Background()) || !PathLocaleStripped(WithPathLocaleStripped(context.Background())) {
		t.Error("PathLocaleStripped is true only for a context marked by WithPathLocaleStripped")
	}
}

func TestLoadJSONCatalogFlattensAndRefusesBadInput(t *testing.T) {
	good := fstest.MapFS{
		"EN.json":    {Data: []byte(`{"hi":"Hello","n":{"one":"1 item","other":"{{count}} items"},"empty":{},"num":{"one":1},"mixed":{"one":"x","deep":{"k":"y"}}}`)},
		"notes.txt":  {Data: []byte("not a catalog")},
		"sub/x.json": {Data: []byte(`{"hi":"nested dir"}`)},
	}
	cat, err := LoadJSONCatalog(good, "")
	if err != nil || !slices.Equal(cat.Locales(), []string{"en"}) {
		t.Fatalf("LoadJSONCatalog = %v, %v; want only locale en", cat, err)
	}
	for key, want := range map[string]string{"hi": "Hello", "mixed.one": "x", "mixed.deep.k": "y"} {
		if m, ok := cat.Get("en", key); !ok || m.Text != want || m.Plural != nil {
			t.Errorf("Get(en, %s) = %+v, %v; want text %q", key, m, ok, want)
		}
	}
	if m, ok := cat.Get("en", "n"); !ok || m.Plural["one"] != "1 item" || m.Plural["other"] != "{{count}} items" {
		t.Errorf("plural message n = %+v, %v", m, ok)
	}
	for _, key := range []string{"empty", "num", "num.one", "mixed"} {
		if m, ok := cat.Get("en", key); ok {
			t.Errorf("Get(en, %s) = %+v, want no message", key, m)
		}
	}
	for wantErr, load := range map[string]func() (*MapCatalog, error){
		"i18n: nil FS":            func() (*MapCatalog, error) { return LoadJSONCatalog(nil, ".") },
		`i18n: read dir "absent"`: func() (*MapCatalog, error) { return LoadJSONCatalog(good, "absent") },
		"i18n: parse es.json":     func() (*MapCatalog, error) { return LoadJSONCatalog(fstest.MapFS{"es.json": {Data: []byte("{")}}, ".") },
	} {
		if cat, err := load(); cat != nil || err == nil || !strings.HasPrefix(err.Error(), wantErr) {
			t.Errorf("LoadJSONCatalog = %v, %v; want error %q", cat, err, wantErr)
		}
	}
}

func TestPluralConditionsParseAndMatch(t *testing.T) {
	for cond, wantRel := range map[string]string{
		"x = 1": "x=1", "n % = 1": "n%=1", "n % 0 = 1": "n%0=1", "n % a = 1": "n%a=1", "n > 1": "n>1",
		"n = a": "n=a", "n = 1..b": "n=1..b", "n = 3..1": "n=3..1", "n = 1 or ": "", "n = 1 and i =": "i=",
	} {
		c, err := parsePluralCond(cond)
		if c != nil || err == nil || err.Error() != "i18n: plural relation "+strconv.Quote(wantRel) {
			t.Errorf("parsePluralCond(%q) = %v, %v; want it to refuse relation %q", cond, c, err, wantRel)
		}
		if compiledPlural(cond).match(operands{i: 1}) {
			t.Errorf("malformed condition %q matched", cond)
		}
	}
	for _, tc := range []struct {
		cond string
		ops  operands
		want bool
	}{
		{"w = 1", operands{w: 1}, true},
		{"w = 1", operands{w: 2}, false},
		{"n = 1", operands{i: 1, f: 5}, false},
		{"n != 1", operands{i: 1, f: 5}, true},
		{"i % 10 = 2..4 and v = 0 or t != 0", operands{i: 23}, true},
		{"i % 10 = 2..4 and v = 0 or t != 0", operands{i: 25}, false},
		{"i % 10 = 2..4 and v = 0 or t != 0", operands{i: 25, v: 1, t: 7}, true},
	} {
		c, err := parsePluralCond(tc.cond)
		if err != nil || c.match(tc.ops) != tc.want {
			t.Errorf("%q on %+v: match=%v err=%v, want %v", tc.cond, tc.ops, c.match(tc.ops), err, tc.want)
		}
	}
}
