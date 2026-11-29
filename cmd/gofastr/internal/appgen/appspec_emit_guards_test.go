package appgen

import (
	"strings"
	"testing"
)

func TestLoginFormNextIsARelativePath(t *testing.T) {
	login := fileContent(renderSpecYAML(t, wiringSpec), "screen_login.go")
	if !strings.Contains(login, `handler.SafeRelativePathOr(app.QueryFromContext(ctx).Get("next"), "/")`) {
		t.Errorf("the login form's next field is not checked as a relative path:\n%s", login)
	}
}

func TestAuthInitFailureStopsTheBoot(t *testing.T) {
	appGo := fileContent(renderSpecYAML(t, wiringSpec), "app.go")
	if !strings.Contains(appGo, "if err := authMgr.Init(fwApp); err != nil {\n\t\t\tlog.Fatal(err)\n\t\t}") {
		t.Errorf("app.go does not stop the boot when auth Init fails")
	}
}
