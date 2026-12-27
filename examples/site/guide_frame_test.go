package main

import (
	"strings"
	"testing"
)

func TestRecordsExamplesUseDemoFrame(t *testing.T) {
	t.Parallel()
	cases := []struct {
		path string
		id   string
	}{
		{path: "/components/entrylist", id: `id="guide-entry-list-ranked"`},
		{path: "/components/timeline", id: `id="guide-timeline-deploy"`},
		{path: "/components/commentthread", id: `id="guide-comment-thread"`},
	}
	const wantBox = `fui-box fui-box--pad-lg fui-box--outlined`
	for _, tc := range cases {
		page := body(t, tc.path)
		idx := strings.Index(page, tc.id)
		if idx < 0 {
			t.Fatalf("%s: missing %s", tc.path, tc.id)
		}
		prefix := page[max(0, idx-200):idx]
		if !strings.Contains(prefix, wantBox) {
			t.Errorf("%s: example %s is not wrapped in %q; prefix=%q", tc.path, tc.id, wantBox, prefix)
		}
	}
}
