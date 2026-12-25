package appgen

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/dotenv"
)

// What the generated .env says is what core/dotenv reads back, with no
// ${VAR} expansion, for values that need quoting and values that do not.
func TestEnvValueReadsBackVerbatim(t *testing.T) {
	t.Parallel()
	for _, v := range []string{"plain", "a$b", " lead ${HOME}", `"quoted`, "'single", "tab\tend ", "x${PATH} ", ` x\`, ` a\$HOME`} {
		got, err := dotenv.Parse(strings.NewReader("K=" + envQuote(v) + "\n"))
		if err != nil {
			t.Fatalf("%q: %v", v, err)
		}
		if got["K"] != v {
			t.Errorf("envQuote(%q) = %s reads back as %q", v, envQuote(v), got["K"])
		}
	}
}

// An app with no description and no entities still gets one: uihost's
// strict mode, which every generated app runs, refuses a site without it.
func TestSiteDescriptionIsNeverEmpty(t *testing.T) {
	t.Parallel()
	main := fileContent(renderSpecYAML(t, `app:
  name: Bare
  module: example.com/bare
screens:
  - name: home
    route: /
`), "main.go")
	if !strings.Contains(main, `uihost.WithDescription("Bare, built with GoFastr.")`) {
		t.Errorf("main.go has no derived site description:\n%s", main)
	}
}
