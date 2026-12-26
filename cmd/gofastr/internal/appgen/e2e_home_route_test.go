package appgen

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
)

// The generated e2e asserted GET / is 200 for every app, so a valid spec
// with no screen at / shipped a TestE2E that failed on a 404 nothing
// was meant to serve. It asserts the home page only when a screen sits
// there.
func TestE2EHomeCheckNeedsHomeScreen(t *testing.T) {
	t.Parallel()
	const home = `e2eDo(t, e2eClient, "GET", base+"/", "")`
	screen := func(name, route string) appspec.AppSpecScreen {
		return appspec.AppSpecScreen{Name: name, Route: route, Title: name, Body: []appspec.AppSpecBlock{{Type: "heading", Text: name}}}
	}
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "Desk", Module: "example.com/desk", DBDriver: "sqlite", DBURL: "desk.db"}}
	bp.Screens = []appspec.AppSpecScreen{screen("tickets", "/tickets"), screen("stats", "/stats")}
	if e2e := renderAppSpecE2ETest(bp); strings.Contains(e2e, home) {
		t.Errorf("e2e asserts GET / with no screen at /:\n%s", e2e)
	}
	bp.Screens = append(bp.Screens, screen("home", "/"))
	if e2e := renderAppSpecE2ETest(bp); !strings.Contains(e2e, home) {
		t.Errorf("e2e skips GET / with a screen at /:\n%s", e2e)
	}
}

func TestE2EHomeCheckLooksForTheEscapedBrand(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: `Ben & Jerry's "Best"`, Module: "example.com/ben", DBDriver: "sqlite", DBURL: "ben.db"}}
	bp.Screens = []appspec.AppSpecScreen{{Name: "home", Route: "/", Title: "Home", Body: []appspec.AppSpecBlock{{Type: "heading", Text: "Home"}}}}
	const want = `strings.Contains(body, "Ben &amp; Jerry&#39;s &quot;Best&quot;")`
	if e2e := renderAppSpecE2ETest(bp); strings.Count(e2e, want) != 2 {
		t.Errorf("the home check does not look for the name as the page's HTML spells it, want %s in:\n%s", want, e2e)
	}
}
