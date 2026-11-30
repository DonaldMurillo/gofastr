package store

import (
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestSignalURLGuardParity runs one table of attribute and value pairs
// through sanitizeSignalURL and the runtime's _isUnsafeSignalUrl under
// Node, and requires the same blank-or-keep answer from each.
func TestSignalURLGuardParity(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("running the runtime's URL guard requires Node.js")
	}
	src, err := os.ReadFile("../runtime/frag/kernel.js")
	if err != nil {
		t.Fatal(err)
	}
	const head = "_isUnsafeSignalUrl(attr, value) {"
	body, ok := strings.CutPrefix(string(src)[strings.Index(string(src), head):], head)
	end := strings.Index(body, "\n    },")
	if !ok || end < 0 {
		t.Fatal("could not locate _isUnsafeSignalUrl in kernel.js")
	}
	cases := [][2]string{
		{"href", "javascript:alert(1)"}, {"HREF", "JavaScript:x"}, {"src", " \tjava\nscript:x"},
		{"href", "\x00javascript:x"}, {"action", "vbscript:x"}, {"formaction", "data:text/html,x"},
		{"xlink:href", "data:image/png;base64,AA"}, {"src", "DATA:IMAGE/svg+xml,x"}, {"href", "/ok"},
		{"href", "https://example.com"}, {"title", "javascript:x"}, {"data-x", "data:text/html,x"},
		{"href", "\u00a0javascript:x"}, {"href", "\ufeffjavascript:x"}, {"href", "java\u2028script:x"},
		{"href", "\u0085javascript:x"}, {"href", "\u3000vbscript:x"}, {"href", "jav\x7fascript:x"},
	}
	in, _ := json.Marshal(cases)
	script := "const f = function(attr, value) {" + body[:end] + "\n};\n" +
		"const cases = JSON.parse(process.argv[1]);\n" +
		"process.stdout.write(JSON.stringify(cases.map(c => f(c[0], c[1]))));\n"
	out, err := exec.Command(node, "-e", script, string(in)).Output()
	if err != nil {
		t.Fatalf("node: %v", err)
	}
	var js []bool
	if err := json.Unmarshal(out, &js); err != nil || len(js) != len(cases) {
		t.Fatalf("node answered %q: %v", out, err)
	}
	for i, c := range cases {
		if goBlank := sanitizeSignalURL(c[0], c[1]) == ""; goBlank != js[i] {
			t.Errorf("%s=%q: Go blanks %v, runtime blanks %v", c[0], c[1], goBlank, js[i])
		}
	}
}
