package appgen

import (
	"strings"
	"testing"
)

// The chrome links only to routes a screen mounts: with /pricing and
// /about/{slug} registered, /about (another route) and /terms are not.
func TestMarketingChromeLinksOnlyRegisteredRoutes(t *testing.T) {
	t.Parallel()
	appGo := fileContent(renderSpecYAML(t, `app:
  name: Chrome
  module: example.com/chrome
screens:
  - name: home
    route: /
    layout: marketing
  - name: pricing
    route: /pricing
    layout: marketing
  - name: about_page
    route: /about/{slug}
    layout: marketing
`), "app.go")
	if !strings.Contains(appGo, `Href: "/pricing"`) {
		t.Errorf("the registered /pricing route is not linked:\n%s", appGo)
	}
	for _, dead := range []string{`Href: "/about"`, `Href: "/terms"`, `Href: "/privacy"`} {
		if strings.Contains(appGo, dead) {
			t.Errorf("the chrome links %s, which no screen mounts", dead)
		}
	}
}

// With app.output_dir the app is a subpackage, and main.go and app.go
// import its packages, and the chrome is copied, under that path.
func TestOutputDirMovesTheAppsImports(t *testing.T) {
	t.Parallel()
	files := renderSpecYAML(t, `app:
  name: Sub
  module: example.com/sub
  output_dir: ./web/
entities:
  - name: posts
    fields:
      - name: title
        type: string
screens:
  - name: home
    route: /
    layout: marketing
`)
	if !strings.Contains(fileContent(files, "main.go"), `"example.com/sub/web/entities"`) {
		t.Error("main.go does not import the entities under the output dir")
	}
	if !strings.Contains(fileContent(files, "app.go"), `"example.com/sub/web/siteheader"`) {
		t.Error("app.go does not import the chrome under the output dir")
	}
}
