package names

import (
	"reflect"
	"testing"
)

func TestParseMarker(t *testing.T) {
	for _, c := range []struct {
		comment string
		want    Marker
		ok      bool
		dir     string
		line    bool
	}{
		{"// prose mentions gofastr:allow(rootwrite) here", Marker{}, false, "", false},
		{"/*\n gofastr:allow(rootwrite, rootread\tlayerprefix) — justified\n*/", Marker{Rules: []string{"rootwrite", "rootread", "layerprefix"}, Reason: "justified"}, true, "gofastr:allow", true},
		{"/* gofastr:allow(rootwrite) — : */", Marker{Rules: []string{"rootwrite"}}, true, "gofastr:allow", true},
		{"//gofastr:allow(rootwrite) -- */", Marker{Rules: []string{"rootwrite"}, Reason: "*/"}, true, "gofastr:allow", true},
		{"/* gofastr:allow-file(rendering/unknown-theme-token) vendored */", Marker{File: true, Rules: []string{"rendering/unknown-theme-token"}, Reason: "vendored"}, true, "gofastr:allow-file", false},
		{"//gofastr:allow-block(GOFASTR2202) intentional twin", Marker{Block: true, Rules: []string{"GOFASTR2202"}, Reason: "intentional twin"}, true, "gofastr:allow-block", false},
		{"//gofastr:allow-begin(GOFASTR2202, GOFASTR1403) legacy section", Marker{Begin: true, Rules: []string{"GOFASTR2202", "GOFASTR1403"}, Reason: "legacy section"}, true, "gofastr:allow-begin", false},
		{"//gofastr:allow-end(GOFASTR2202)", Marker{End: true, Rules: []string{"GOFASTR2202"}}, true, "gofastr:allow-end", false},
		{"//gofastr:allow-end", Marker{End: true}, true, "gofastr:allow-end", false},
		{"/* gofastr:allow-end */", Marker{End: true}, true, "gofastr:allow-end", false},
		{"//gofastr:allow-endless", Marker{}, false, "", false},
		{"//gofastr:allow()", Marker{}, true, "gofastr:allow", true},
	} {
		got, ok := ParseMarker(c.comment)
		if ok != c.ok || !reflect.DeepEqual(got, c.want) {
			t.Errorf("ParseMarker(%q) = %#v, %v; want %#v, %v", c.comment, got, ok, c.want, c.ok)
		}
		if ok && (got.DirectiveName() != c.dir || got.LineScoped() != c.line) {
			t.Errorf("ParseMarker(%q): dir=%q line=%v, want %q %v", c.comment, got.DirectiveName(), got.LineScoped(), c.dir, c.line)
		}
	}
}
