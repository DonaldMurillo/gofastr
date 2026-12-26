package ui

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
)

func TestSidebarPathMatchParity(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("running the activelink module requires Node.js")
	}
	source, ok := runtime.Module("activelink")
	if !ok {
		t.Fatal("missing activelink module")
	}
	type matchCase struct{ Path, Prefix string }
	var cases []matchCase
	for _, prefix := range []string{"/docs", "/docs/", "/", "/a/b", "true"} {
		for _, path := range []string{"/", "/docs", "/docs/", "/docs/x", "/docs/x/", "/docs-old", "/doc", "/a", "/a/b", "/a/b/c", "/a/bc", "/x/docs", "/true"} {
			cases = append(cases, matchCase{path, prefix})
		}
	}
	in, _ := json.Marshal(cases)
	const setup = `
const noop = () => {};
global.location = {origin: 'http://app.test', pathname: '/', search: ''};
global.document = {querySelectorAll: () => [], addEventListener: noop};
global.window = {__gofastr: {}, addEventListener: noop};`
	harness := `
const answers = ` + string(in) + `.map(({Path, Prefix}) => {
  let active = false;
  const attrs = {href: '/__elsewhere__', 'data-cui-match-prefix': Prefix};
  const link = {
    getAttribute: (n) => attrs[n] ?? null, hasAttribute: (n) => n in attrs,
    setAttribute: (n) => { if (n === 'aria-current') active = true; },
    removeAttribute: noop, closest: () => null, parentElement: null,
    classList: {add: noop, remove: noop, contains: () => false},
  };
  window.__gofastr._updateActiveLink(Path, true, {querySelectorAll: () => [link]});
  return active;
});
process.stdout.write(JSON.stringify(answers));`
	cmd := exec.CommandContext(t.Context(), node)
	cmd.Stdin = strings.NewReader(setup + "\n" + source + "\n" + harness)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("activelink under node: %v\n%s", err, out)
	}
	var js []bool
	if err := json.Unmarshal(out, &js); err != nil || len(js) != len(cases) {
		t.Fatalf("activelink answers %q: %v", out, err)
	}
	for i, c := range cases {
		if goSays := pathMatches(c.Path, c.Prefix); goSays != js[i] {
			t.Errorf("path %q under prefix %q: Go says %v, the runtime says %v", c.Path, c.Prefix, goSays, js[i])
		}
	}
}
