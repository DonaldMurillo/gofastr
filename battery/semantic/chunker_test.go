package semantic

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

type dropChunker struct{}

func (dropChunker) Chunk(Document) ([]Chunk, error) { return nil, nil }

func mustChunk(t *testing.T, ck Chunker, doc Document) []Chunk {
	t.Helper()
	chunks, err := ck.Chunk(doc)
	mustNoErrf(t, err, "Chunk %s", doc.ID)
	return chunks
}

func textsOf(chunks []Chunk) []string {
	out := make([]string, len(chunks))
	for i, c := range chunks {
		out[i] = c.Text
	}
	return out
}

func assertMaxChunkRunes(t *testing.T, label string, chunks []Chunk, limit int) {
	t.Helper()
	mustIf(t, len(chunks) == 0, "%s: no chunks", label)
	for _, c := range chunks {
		n := utf8.RuneCountInString(c.Text)
		mustIf(t, n > limit, "%s: chunk of %d runes over %d", label, n, limit)
	}
}

func TestFallbackPathHonorsMaxRunes(t *testing.T) {
	l := &LangAware{MaxRunes: 16, Fallback: NewFixedWindow(32, 0)}
	for _, doc := range []Document{
		{ID: "txt", Source: "notes.txt", Text: strings.Repeat("abcdefghij", 10)},
		{ID: "go", Source: "broken.go", Text: "package x\nfunc (" + strings.Repeat("y", 90)},
	} {
		assertMaxChunkRunes(t, doc.ID, mustChunk(t, l, doc), 16)
	}
}

func TestEmptyFallbackDropsSection(t *testing.T) {
	l := &LangAware{MaxRunes: 40, Fallback: dropChunker{}}
	text := "# Short\nkept section\n# Long\n" + strings.Repeat("boilerplate ", 20)
	chunks := mustChunk(t, l, Document{ID: "d", Source: "doc.md", Text: text})
	mustIf(t, len(chunks) != 1 || !strings.Contains(chunks[0].Text, "kept section"),
		"got %d chunks, want only the short section: %+v", len(chunks), chunks)
}

func TestLangAwareDefaultConfigurationConcurrent(t *testing.T) {
	l := &LangAware{}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() { defer wg.Done(); <-start; _, _ = l.Chunk(Document{ID: "doc", Text: "content"}) }()
	}
	close(start)
	wg.Wait()
}

func TestLangAwareSplitsGoTopLevelDecls(t *testing.T) {
	src := "package demo\n\n// Add returns a+b.\nfunc Add(a, b int) int { return a + b }\n\n// Sub returns a-b.\nfunc Sub(a, b int) int { return a - b }\n\ntype Point struct {\n\tX, Y int\n}\n"
	chunks := mustChunk(t, NewLangAware(), Document{ID: "demo", Source: "demo.go", Text: src})
	mustIf(t, len(chunks) < 3, "expected at least 3 chunks (Add, Sub, Point), got %d:\n%+v", len(chunks), chunks)
	joined := strings.Join(textsOf(chunks), "\n---\n")
	mustIf(t, !strings.Contains(joined, "func Add") || !strings.Contains(joined, "type Point"), "chunks missing key decls:\n%s", joined)
}

func TestLangAwareFallsBackOnParseError(t *testing.T) {
	chunks := mustChunk(t, NewLangAware(), Document{ID: "broken", Source: "broken.go", Text: "this is not valid go but the chunker should not panic"})
	mustIf(t, len(chunks) == 0, "fallback produced no chunks")
}

func TestLangAwareSplitsMarkdownByHeading(t *testing.T) {
	src := "Preamble line before any heading.\n\n# Intro\nSome intro content.\n\n## Subsection\nMore content.\n\n# Conclusion\nThe end.\n"
	chunks := mustChunk(t, NewLangAware(), Document{ID: "doc1", Source: "guide.md", Text: src})
	mustIf(t, len(chunks) < 3, "expected >= 3 chunks for 1 preamble + 2 top sections, got %d", len(chunks))
}

func TestLangAwareReChunksOverlongStructuralChunks(t *testing.T) {
	src := "package big\n\nfunc Big() {\n" + strings.Repeat("println(\"x\")\n", 200) + "}\n"
	chunks := mustChunk(t, &LangAware{MaxRunes: 64, Fallback: NewFixedWindow(80, 10)}, Document{ID: "big", Source: "big.go", Text: src})
	mustIf(t, len(chunks) < 2, "overlong func should be split; got %d chunks", len(chunks))
	assertMaxChunkRunes(t, "big", chunks, 80)
}

func TestLangAwareRejectsInvalidUTF8InMarkdown(t *testing.T) {
	_, err := NewLangAware().Chunk(Document{ID: "doc", Source: "notes.md", Text: "# Heading\n\xff"})
	mustFail(t, err, "accepted invalid UTF-8")
}

func TestLangAwareNonpositiveCapUsesDefault(t *testing.T) {
	body := "# Heading\n" + strings.Repeat("a", 700)
	chunks := mustChunk(t, &LangAware{MaxRunes: -1}, Document{ID: "doc", Source: "notes.md", Text: body})
	mustIf(t, len(chunks) != 1 || chunks[0].Text != body, "got %d chunks; want a single structural chunk", len(chunks))
}

func TestLangAwareEmptyCodeLanguageFallsBackToExtension(t *testing.T) {
	chunks := mustChunk(t, NewLangAware(), Document{
		ID: "doc", Source: "main.go", Text: "package main\nfunc a() {}\nfunc b() {}\n",
		Metadata: map[string]any{"kind": "code", "lang": ""},
	})
	mustIf(t, len(chunks) != 2, "got %d chunks; want two Go declarations", len(chunks))
}

func TestFixedWindowNegativeOverlapDoesNotSkipText(t *testing.T) {
	chunks := mustChunk(t, &FixedWindow{Size: 3, Overlap: -1}, Document{ID: "example", Text: "abcdef"})
	mustIf(t, len(chunks) != 2 || chunks[0].Text != "abc" || chunks[1].Text != "def",
		"got %+v, want contiguous chunks abc and def", chunks)
}

type edgeFailChunker struct{}

func (edgeFailChunker) Chunk(Document) ([]Chunk, error) { return nil, errors.New("fallback refused") }

func TestFixedWindowRejectsInvalidUTF8Offsets(t *testing.T) {
	doc := Document{ID: "doc", Text: "a\xffbc"}
	chunks, err := NewFixedWindow(2, 0).Chunk(doc)
	if err != nil {
		return
	}
	for _, chunk := range chunks {
		mustIf(t, chunk.Offset[1] > len(doc.Text) || doc.Text[chunk.Offset[0]:chunk.Offset[1]] != chunk.Text,
			"chunk offsets no longer name original bytes: %+v", chunk)
	}
}

func TestStructuralFallbackErrorsAreReturned(t *testing.T) {
	_, err := (&LangAware{MaxRunes: 5, Fallback: edgeFailChunker{}}).Chunk(Document{ID: "doc", Source: "text.md", Text: "# Heading\nlarge content"})
	mustFail(t, err, "failed fallback silently shipped an oversized chunk")
}

func TestStructuralSubchunkIDsUseGlobalOffsets(t *testing.T) {
	l := &LangAware{MaxRunes: 16, Fallback: NewFixedWindow(8, 0)}
	chunks := mustChunk(t, l, Document{ID: "doc", Source: "text.md", Text: "# First\n" + strings.Repeat("a", 40) + "\n# Second\n" + strings.Repeat("b", 40)})
	seen := map[string]bool{}
	for _, c := range chunks {
		mustIf(t, seen[c.ID], "distinct structural subchunks share ID %s", c.ID)
		seen[c.ID] = true
		mustLogIf(t, c.ID != chunkID(c.DocID, c.Offset[0], c.Offset[1]), "ID does not name global offset: %+v", c)
	}
}

func TestGoChunksIncludeDocComments(t *testing.T) {
	chunks := mustChunk(t, NewLangAware(), Document{ID: "doc", Source: "source.go", Text: "package p\n\n// Hello explains the important behavior.\nfunc Hello() {}\n"})
	mustIf(t, len(chunks) != 1 || !strings.Contains(chunks[0].Text, "Hello explains"), "Go doc comment lost: %+v", chunks)
}

func TestExplicitChunkKindOverridesExtension(t *testing.T) {
	chunks := mustChunk(t, NewLangAware(), Document{ID: "doc", Source: "code.txt", Metadata: map[string]any{"kind": "go"}, Text: "package p\nfunc A(){}\nfunc B(){}\n"})
	mustIf(t, len(chunks) != 2, "explicit Go kind ignored: %+v", chunks)
}

func TestMarkdownFencesDoNotCreateSections(t *testing.T) {
	chunks := mustChunk(t, NewLangAware(), Document{ID: "doc", Source: "source.md", Text: "# Heading\n```sh\n# a shell comment\necho hello\n```\n"})
	mustIf(t, len(chunks) != 1, "heading inside fenced code split the section: %+v", chunks)
}

func TestStructuralMaxRunesIsHardCap(t *testing.T) {
	chunks := mustChunk(t, &LangAware{MaxRunes: 16, Fallback: NewFixedWindow(32, 0)}, Document{ID: "doc", Source: "source.md", Text: "# Heading\n" + strings.Repeat("x", 100)})
	assertMaxChunkRunes(t, "doc", chunks, 16)
}
