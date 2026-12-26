package appgen

import (
	"strings"
	"testing"
)

func TestLoginFormNextIsARelativePath(t *testing.T) {
	t.Parallel()
	login := fileContent(renderSpecYAML(t, wiringSpec), "screen_login.go")
	if !strings.Contains(login, `handler.SafeRelativePathOr(app.QueryFromContext(ctx).Get("next"), "/")`) {
		t.Errorf("the login form's next field is not checked as a relative path:\n%s", login)
	}
}
