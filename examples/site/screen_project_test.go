package main

import "testing"

func TestProjectPagesRenderTheirMarkdownOnce(t *testing.T) {
	read := 0
	s := newProjectDocScreen(projectPage{Path: "/x", File: "x.md", source: func(string) string { read++; return "# X\n\n## One\n\ntext\n\n## Two\n\ntext\n\n## Three\n\ntext\n" }})
	if read != 0 {
		t.Errorf("building the screen read its document %d times, want 0", read)
	}
	for range 2 {
		if s.Render() == "" || s.TOC() == "" {
			t.Fatal("the page or its outline is empty")
		}
	}
	if read != 1 {
		t.Errorf("two views read the document %d times, want 1", read)
	}
}
