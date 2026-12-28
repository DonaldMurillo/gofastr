package i18nui_test

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	_ "github.com/DonaldMurillo/gofastr/framework/entityui"
	_ "github.com/DonaldMurillo/gofastr/framework/headless"
	_ "github.com/DonaldMurillo/gofastr/framework/live"
	_ "github.com/DonaldMurillo/gofastr/framework/ui"
	_ "github.com/DonaldMurillo/gofastr/framework/uihost"
)

// What an app building its catalog in a package variable sees. This package's
// tests import no battery that calls runtime.RegisterStrings from its init,
// which would define the runtime's own phrases early and hide a lazy one.
var phrasesAtStartup = i18n.Phrases()

func TestEveryPhraseIsKnownAtStartup(t *testing.T) {
	registry.Prepare()
	runtime.RegisteredStrings()
	for key := range i18n.Phrases() {
		if _, ok := phrasesAtStartup[key]; !ok {
			t.Errorf("%s was defined on first use, so a catalog built at startup lacks it; define it in a package variable or init", key)
		}
	}
}
