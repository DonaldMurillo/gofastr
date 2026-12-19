package livehub

import (
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
)

// TestValueShapeParity runs one table of JSON shapes through checkShape
// and the live-value module's shape check (core-ui/live/livevalue.js)
// under Node, and requires each to give the answer the table holds.
// Without Node it skips on a developer machine and fails on CI, as
// pgtest does for Postgres, so the twin is never left unchecked there.
func TestValueShapeParity(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		if os.Getenv("CI") != "" || os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatal("CI runs this package without Node.js, so the browser's shape check goes untested")
		}
		t.Skip("running the browser's shape check requires Node.js")
	}
	src, err := os.ReadFile("../../../core-ui/live/livevalue.js")
	if err != nil {
		t.Fatal(err)
	}
	js := jsShapeCheck(t, string(src))
	// wrap puts leaf inside n objects, so leaf sits at depth n.
	wrap := func(n int, leaf string) string {
		return strings.Repeat(`{"a":`, n) + leaf + strings.Repeat("}", n)
	}
	// list puts leaf inside n arrays.
	list := func(n int, leaf string) string {
		return strings.Repeat("[", n) + leaf + strings.Repeat("]", n)
	}
	cases := []struct {
		json string
		ok   bool
	}{
		{`{}`, true}, {`{"a":1,"b":"x","c":null,"d":true}`, true},
		{wrap(MaxValueDepth, `1`), true}, {wrap(MaxValueDepth+1, `1`), false},
		{wrap(MaxValueDepth, `{}`), true}, {wrap(MaxValueDepth+1, `{}`), false},
		{wrap(MaxValueDepth-1, `[]`), true}, {wrap(MaxValueDepth, `[1]`), false},
		{`{"a":` + list(MaxValueDepth-1, `1`) + `}`, true}, {`{"a":` + list(MaxValueDepth, `1`) + `}`, false},
		{list(MaxValueDepth, `1`), true}, {list(MaxValueDepth+1, `1`), false},
		{`{"__proto__":1}`, false}, {`{"constructor":{}}`, false}, {`{"prototype":null}`, false},
		{`{"a":{"b":{"__proto__":{"x":1}}}}`, false}, {`{"a":[1,{"constructor":1}]}`, false},
		{`[{"prototype":1}]`, false}, {wrap(MaxValueDepth, `{"__proto__":1}`), false},
		{`{"a":"__proto__","b":["constructor","prototype"]}`, true},
		{`{"Constructor":1,"__proto":1,"proto":1,"prototype ":1}`, true},
		{`"text"`, true}, {`null`, true}, {`7`, true},
	}
	in := make([]string, len(cases))
	for i, c := range cases {
		in[i] = c.json
	}
	got := js(in)
	for i, c := range cases {
		var v any
		if err := jsonexact.Unmarshal([]byte(c.json), &v); err != nil {
			t.Fatalf("case %d: %v", i, err)
		}
		goOK := checkShape(v, 0) == nil
		if goOK != c.ok || got[i] != c.ok {
			t.Errorf("%s: Go accepts %v, browser accepts %v, want %v", c.json, goOK, got[i], c.ok)
		}
	}
}

// jsShapeCheck lifts bad, shape and safe out of livevalue.js and returns
// a function that runs safe over each JSON text under Node.
func jsShapeCheck(t *testing.T, src string) func([]string) []bool {
	t.Helper()
	var lines []string
	in := false
	for line := range strings.SplitSeq(src, "\n") {
		s := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(s, "const bad ="), strings.HasPrefix(s, "const safe ="):
			lines = append(lines, s)
		case strings.HasPrefix(s, "const shape ="):
			in = true
		}
		if in {
			lines = append(lines, s)
			in = s != "};"
		}
	}
	if len(lines) < 5 || !strings.HasPrefix(lines[0], "const bad =") || !strings.HasPrefix(lines[len(lines)-1], "const safe =") {
		t.Fatalf("could not locate bad, shape and safe in livevalue.js: %q", lines)
	}
	node, _ := exec.LookPath("node")
	return func(texts []string) []bool {
		arg, _ := json.Marshal(texts)
		script := strings.Join(lines, "\n") + "\n" +
			"process.stdout.write(JSON.stringify(JSON.parse(process.argv[1]).map((s) => !!safe(JSON.parse(s)))));\n"
		out, err := exec.Command(node, "-e", script, string(arg)).Output()
		if err != nil {
			t.Fatalf("node: %v", err)
		}
		var res []bool
		if err := json.Unmarshal(out, &res); err != nil || len(res) != len(texts) {
			t.Fatalf("node answered %q: %v", out, err)
		}
		return res
	}
}
