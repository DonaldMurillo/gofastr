package main

import (
	"regexp"
	"strings"
	"testing"
)

// The browse tiles filter through ?group=, which a static mirror ignores,
// so the browse page and its llm.md must link every detail page directly.

func TestComponentIndexLinksEveryPage(t *testing.T) {
	t.Parallel()
	var want []string
	for _, group := range componentGroups {
		for _, entry := range group.Entries {
			want = append(want, "/components/"+entry.Slug)
		}
	}
	assertIndexLinks(t, "/components/", want)
}

func TestHeadlessIndexLinksEveryPage(t *testing.T) {
	t.Parallel()
	var want []string
	for _, group := range headlessGroups {
		for _, spec := range group.Specs {
			want = append(want, headlessPath(spec.Name))
		}
	}
	assertIndexLinks(t, "/headless/", want)
}

var idAttr = regexp.MustCompile(` id="([^"]+)"`)

func assertIndexLinks(t *testing.T, index string, want []string) {
	t.Helper()
	page := body(t, index)
	md := body(t, index+"llm.md")
	for _, p := range want {
		if !strings.Contains(page, `href="`+p+`"`) {
			t.Errorf("%s does not link %s", index, p)
		}
		if !strings.Contains(md, "]("+p+")") {
			t.Errorf("%sllm.md does not link %s", index, p)
		}
	}
	seen := map[string]bool{}
	for _, m := range idAttr.FindAllStringSubmatch(page, -1) {
		if seen[m[1]] {
			t.Errorf("%s repeats id %q", index, m[1])
		}
		seen[m[1]] = true
	}
}
