package runtime

import (
	"context"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core/i18n"
)

func TestRegisterStringsRefusesAZeroPhrase(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("RegisterStrings took a zero Phrase")
		}
	}()
	RegisterStrings(i18n.Phrase{})
}

func TestStringReadersRunThePreparers(t *testing.T) {
	c := i18n.NewMapCatalog()
	c.Set("es", "runtimetest.block", i18n.Message{Text: "bloque"})
	ctx := i18n.WithTranslator(i18n.WithContext(context.Background(), i18n.Locale{Tag: "es"}), i18n.NewTranslator(c, "en"))
	listed, block := i18n.Define("runtimetest.listed", "listed"), i18n.Define("runtimetest.block", "block")

	registry.OnPrepare(func() { RegisterStrings(listed) })
	if _, ok := RegisteredStrings()[listed.Key()]; !ok {
		t.Error("RegisteredStrings leaves out a phrase a preparer registers")
	}
	registry.OnPrepare(func() { RegisterStrings(block) })
	if got := string(StringsJSON(ctx)); !strings.Contains(got, "bloque") {
		t.Errorf("StringsJSON = %s, which leaves out a translated phrase a preparer registers", got)
	}
}
