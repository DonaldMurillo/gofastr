package semantic

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"maps"
	"strings"
	"unicode/utf8"
)

// FixedWindow splits text into fixed-size rune windows with overlap.
type FixedWindow struct {
	Size    int // window size, in runes
	Overlap int // overlap between consecutive windows, in runes
}

// NewFixedWindow returns a FixedWindow, clamping overlap to [0, size-1].
func NewFixedWindow(size, overlap int) *FixedWindow {
	if size <= 0 {
		size = 512
	}
	if overlap < 0 {
		overlap = 0
	}
	if overlap >= size {
		overlap = size - 1
	}
	return &FixedWindow{Size: size, Overlap: overlap}
}

// Chunk implements [Chunker].
func (f *FixedWindow) Chunk(doc Document) ([]Chunk, error) {
	if !utf8.ValidString(doc.Text) {
		return nil, fmt.Errorf("semantic: document text must be valid UTF-8")
	}
	if f.Size <= 0 {
		return nil, fmt.Errorf("semantic: window size must be positive")
	}
	text := doc.Text
	if strings.TrimSpace(text) == "" {
		return nil, nil
	}
	step := f.Size - min(max(f.Overlap, 0), f.Size-1)
	byteStart, byteEnd := 0, advanceRunes(text, 0, f.Size)
	if byteEnd == len(text) {
		return []Chunk{newChunk(doc, 0, len(text), text)}, nil
	}
	chunks := make([]Chunk, 0, len(text)/step+1)
	for {
		chunks = append(chunks, newChunk(doc, byteStart, byteEnd, text[byteStart:byteEnd]))
		if byteEnd == len(text) {
			return chunks, nil
		}
		byteStart = advanceRunes(text, byteStart, step)
		if byteStart >= len(text) {
			return chunks, nil
		}
		byteEnd = advanceRunes(text, byteEnd, step)
	}
}

func advanceRunes(s string, i, n int) int {
	for remaining := n; remaining > 0 && i < len(s); remaining-- {
		_, w := utf8.DecodeRuneInString(s[i:])
		i += w
	}
	return i
}

func newChunk(doc Document, byteStart, byteEnd int, text string) Chunk {
	id := chunkID(doc.ID, byteStart, byteEnd)
	var md map[string]any
	if len(doc.Metadata) > 0 {
		md = make(map[string]any, len(doc.Metadata))
		maps.Copy(md, doc.Metadata)
	}
	return Chunk{
		ID:       id,
		DocID:    doc.ID,
		Source:   doc.Source,
		Text:     text,
		Offset:   [2]int{byteStart, byteEnd},
		Metadata: md,
	}
}

func chunkID(docID string, start, end int) string {
	h := sha1.Sum([]byte(fmt.Sprintf("%s:%d:%d", docID, start, end)))
	return hex.EncodeToString(h[:8])
}
