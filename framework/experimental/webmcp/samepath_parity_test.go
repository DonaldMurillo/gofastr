package webmcp

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

func TestToolPathAndScriptSrcShareOneGrammar(t *testing.T) {
	for p, ok := range map[string]bool{
		"/api/echo": true, "/api/echo?mode=x": true, "/caf%C3%A9": true,
		"": false, "api": false, "//evil.example/x": false, "/%2Fevil": false,
		"/a#f": false, `/a\b`: false, "/a/%5cb": false, "/a/%2e%2e/b": false,
		"/a/./b": false, "/a\x7fb": false, "/a\u0085b": false, "/a/%zz": false,
	} {
		tl := validTool()
		tl.Path = p
		if err := New().Register(tl); (err == nil) != ok {
			t.Errorf("Register Path %q: err %v, want accepted=%v", p, err, ok)
		}
		if err := uihost.New(app.NewApp("samepath")).RegisterExternalScript(p); (err == nil) != ok {
			t.Errorf("RegisterExternalScript %q: err %v, want accepted=%v", p, err, ok)
		}
	}
}
