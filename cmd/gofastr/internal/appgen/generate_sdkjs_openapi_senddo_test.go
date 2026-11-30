package appgen

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework"
)

// TestJSClientsShareOneSendDo keeps do and _send written once, in jsSendDo,
// for the entity client.js and the --from-openapi one: each file carries
// the block once and declares neither method anywhere else.
func TestJSClientsShareOneSendDo(t *testing.T) {
	opts := SdkOptions{name: "share", sdkVersion: "0.0.1"}
	spec, err := buildSDKSpec([]framework.EntityDeclaration{{
		Name: "posts", Table: "posts",
		Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}},
	}}, &opts)
	if err != nil {
		t.Fatal(err)
	}
	entity := renderSDKJSFiles(spec)[0]
	oaSpec, err := oaSDKSpecFor(t, oaSDKDoc(`{"/ping":{"get":{"operationId":"ping"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	oa := renderOASDKJSFiles(oaSpec)[0]
	for name, f := range map[string]GeneratedFile{"entity": entity, "openapi": oa} {
		if f.Name != "client.js" {
			t.Fatalf("%s: first file is %s, want client.js", name, f.Name)
		}
		if n := strings.Count(f.Content, jsSendDo); n != 1 {
			t.Errorf("%s client.js carries jsSendDo %d times, want once", name, n)
		}
		rest := strings.Replace(f.Content, jsSendDo, "", 1)
		for _, decl := range []string{"async do(", "async _send(", "redirect:"} {
			if strings.Contains(rest, decl) {
				t.Errorf("%s client.js has its own %q outside jsSendDo", name, decl)
			}
		}
		if !strings.Contains(f.Content, "const tokenHeader = ") {
			t.Errorf("%s client.js declares no token scheme for _send", name)
		}
	}
}
