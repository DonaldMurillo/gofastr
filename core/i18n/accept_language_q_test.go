package i18n

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func negotiateHeader(tr *Translator, header string) string {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Accept-Language", header)
	return Negotiate(tr, r).Tag
}

// qTestTranslator builds a translator over a "k" message per locale
// with the given fallback.
func qTestTranslator(fallback string, locales ...string) *Translator {
	c := NewMapCatalog()
	for _, l := range locales {
		c.Set(l, "k", Message{Text: l})
	}
	return NewTranslator(c, fallback)
}

func TestAcceptLanguageWeightIsCaseInsensitive(t *testing.T) {
	tr := qTestTranslator("en", "en", "fr")
	for _, header := range []string{"en;Q=0.2, fr;q=0.8", "en;Q=0, *"} {
		if got := negotiateHeader(tr, header); got != "fr" {
			t.Errorf("%q negotiated %q, want fr", header, got)
		}
	}
}

// A wildcard matches any catalog locale the header did not refuse with
// q=0; it used to match nothing, so the refused fallback was served.
func TestWildcardSkipsRefusedLocale(t *testing.T) {
	tr := qTestTranslator("en", "en", "fr")

	if got := negotiateHeader(tr, "en;q=0, *;q=1"); got != "fr" {
		t.Errorf("en;q=0, * negotiated %q, want fr", got)
	}
	if got := negotiateHeader(tr, "de, *;q=0.5"); got != "en" {
		t.Errorf("de, * negotiated %q, want the fallback en", got)
	}
}

// A locale refused with q=0 stays refused when a longer accepted tag
// truncates to it: en-GB falling back to the refused en served it ahead
// of the accepted fr (2026-10-27 C11).
func TestTruncationSkipsRefusedLocale(t *testing.T) {
	tr := qTestTranslator("en", "en", "fr")

	if got := negotiateHeader(tr, "en;q=0, en-GB;q=0.9, fr;q=0.8"); got != "fr" {
		t.Errorf("en;q=0, en-GB, fr negotiated %q, want fr", got)
	}
	if got := negotiateHeader(tr, "en-GB;q=0, en-GB-oxendict, fr;q=0.8"); got != "en" {
		t.Errorf("refusing en-GB negotiated %q, want en (only en-GB was refused)", got)
	}
}

// A q the grammar does not allow drops its entry; it used to keep the
// default q=1 and outrank every well-formed entry.
func TestMalformedQDropsEntry(t *testing.T) {
	tr := qTestTranslator("de", "en", "fr", "de")

	for _, h := range []string{"fr;q=garbage, en;q=0.8", "fr;q=NaN, en;q=0.8", "fr;q=2, en;q=0.8"} {
		if got := negotiateHeader(tr, h); got != "en" {
			t.Errorf("%q negotiated %q, want en", h, got)
		}
	}
}

// Refusing a deprecated code refuses the language it names: iw;q=0
// must not let an accepted iw-IL reach the he catalog through its alias.
func TestRefusedAliasStaysRefused(t *testing.T) {
	c := NewMapCatalog()
	for _, l := range []string{"en", "he", "id", "fr"} {
		c.Set(l, "k", Message{Text: l})
	}
	tr := NewTranslator(c, "en")
	for _, h := range []string{"iw-IL, iw;q=0, fr;q=0.8", "in, in;q=0, fr;q=0.8", "iw, he;q=0, fr;q=0.8"} {
		if got := negotiateHeader(tr, h); got != "fr" {
			t.Errorf("%q negotiated %q, want fr", h, got)
		}
	}
	if got := negotiateHeader(tr, "iw-IL;q=0, iw, fr;q=0.8"); got != "he" {
		t.Errorf("refusing only iw-IL negotiated %q, want he", got)
	}
}
