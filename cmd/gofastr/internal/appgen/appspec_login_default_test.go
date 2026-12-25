package appgen

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
)

// With no screen hosting the login form, a gated screen sends its visitor
// to /login.
func TestGatedScreenDefaultsToLogin(t *testing.T) {
	t.Parallel()
	screen := appspec.AppSpecScreen{Name: "secret", Route: "/secret", Access: appspec.AppSpecAccess{Auth: true}}
	stmt := AppSpecScreenMountStmt(screen, appspec.AppSpec{Screens: []appspec.AppSpecScreen{screen}})
	if !strings.Contains(stmt, `authPolicy("/login", "")`) {
		t.Errorf("the gated screen does not default to /login: %s", stmt)
	}
}
