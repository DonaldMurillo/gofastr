package main

import (
	"encoding/json"
	"os/exec"
	"testing"
)

// TestRouteSlicesMatchReducers runs one table of paths and ids through
// crumbsFor and mixFor and through the lab.crumbs and lab.mix reducers
// under Node, and requires the same strings from each.
func TestRouteSlicesMatchReducers(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("running the lab reducers requires Node.js")
	}
	cases := [][2]string{
		{"/", ""}, {"", ""}, {"/items", ""}, {"/items/42", "42"}, {"/a/b/c?x=1", "c"},
		{"//double//slash/", "x"}, {"/Upper/lower", ""}, {"/1st/_x/-y/%C3%A9", "%C3%A9"},
	}
	in, _ := json.Marshal(cases)
	script := "global.window = {};\n" + labReducersJS + "\n" +
		"const R = window.__gofastr._reducers;\n" +
		"const out = JSON.parse(process.argv[1]).map(([p, id]) => {\n" +
		"  const deps = {'route.path': p, 'route.params.id': id};\n" +
		"  return [R['lab.crumbs'](deps), R['lab.mix'](deps)];\n" +
		"});\n" +
		"process.stdout.write(JSON.stringify(out));\n"
	out, err := exec.Command(node, "-e", script, string(in)).Output()
	if err != nil {
		t.Fatalf("node: %v", err)
	}
	var js [][2]string
	if err := json.Unmarshal(out, &js); err != nil || len(js) != len(cases) {
		t.Fatalf("node answered %q: %v", out, err)
	}
	for i, c := range cases {
		if got := crumbsFor(c[0]); got != js[i][0] {
			t.Errorf("crumbs %q: Go %q, reducer %q", c[0], got, js[i][0])
		}
		if got := mixFor(c[0], c[1]); got != js[i][1] {
			t.Errorf("mix %q %q: Go %q, reducer %q", c[0], c[1], got, js[i][1])
		}
	}
}
