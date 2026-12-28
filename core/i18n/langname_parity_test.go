package i18n

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/casing"
	"golang.org/x/text/language"
	"golang.org/x/text/language/display"
)

func referenceLanguageName(tag string) string {
	t, err := language.Parse(tag)
	if err != nil {
		return tag
	}
	name := display.Self.Name(t)
	if name == "" {
		return tag
	}
	base, _ := t.Base()
	region, conf := t.Region()
	if conf == language.Exact {
		if bt, err := language.Compose(base); err == nil && display.Self.Name(bt) == name {
			rname := display.Regions(t).Name(region)
			if rname == "" {
				rname = region.String()
			}
			name += " (" + rname + ")"
		}
	}
	return casing.UpperFirst(name)
}

func TestLanguageNameMatchesDisplayExhaustively(t *testing.T) {
	// Check every tag in display.Self.Supported plus common regional/script variants.
	tags := make([]string, 0, 512)
	for _, tg := range display.Self.Supported.Tags() {
		tags = append(tags, tg.String())
	}
	extras := []string{
		"en", "en-US", "en-GB", "en-AU", "en-CA", "en-XA", "en-ZZ", "en-Latn-US", "en-Cyrl",
		"es", "es-ES", "es-MX", "es-AR", "es-419", "es-US",
		"pt", "pt-BR", "pt-PT", "pt-AO",
		"fr", "fr-FR", "fr-CA", "fr-CH", "fr-BE",
		"de", "de-DE", "de-AT", "de-CH",
		"zh", "zh-CN", "zh-TW", "zh-HK", "zh-SG", "zh-Hans", "zh-Hant", "zh-Hans-CN", "zh-Hant-TW",
		"sr", "sr-Cyrl", "sr-Latn", "sr-RS", "sr-ME", "sr-Cyrl-RS", "sr-Latn-RS",
		"ar", "ar-EG", "ar-SA", "ar-001", "ar-AE",
		"ja", "ja-JP", "ko", "ko-KR", "ru", "ru-RU", "uk", "uk-UA",
		"nl", "nl-NL", "nl-BE", "it", "it-IT", "it-CH",
		"nb", "nn", "no", "iw", "he", "in", "id", "fil", "tl",
		"zz", "und", "invalid-tag-$$$", "",
	}
	tags = append(tags, extras...)
	for _, tag := range tags {
		got := LanguageName(tag)
		want := referenceLanguageName(tag)
		if got != want {
			t.Errorf("LanguageName(%q) = %q, want %q", tag, got, want)
		}
	}

	// Also verify every (supported locale, region) pair matches display.Regions identically.
	d := loadCLDRRegionNames()
	regions := display.Values.Regions()
	for _, loc := range display.Supported.Tags() {
		namer := display.Regions(loc)
		for _, reg := range regions {
			var want string
			if namer != nil {
				want = namer.Name(reg)
			}
			got := d.regionName(loc, reg)
			if got != want {
				t.Fatalf("regionName(%s, %s) = %q, want %q", loc, reg, got, want)
			}
		}
	}
}
