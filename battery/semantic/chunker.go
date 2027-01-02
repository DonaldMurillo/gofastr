package semantic

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"maps"
	"strconv"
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
	runes := utf8.RuneCountInString(text)
	if runes <= f.Size {
		return []Chunk{newChunk(doc, 0, len(text), text)}, nil
	}
	chunks := make([]Chunk, 0, windowCount(runes, f.Size, step))
	if runes == len(text) {
		return appendByteWindows(chunks, doc, f.Size, step), nil
	}
	byteStart, byteEnd := 0, advanceRunes(text, 0, f.Size)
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

// windowCount is 1 + ceil((n-size)/step) for n > size, written so that no sum
// can overflow.
func windowCount(n, size, step int) int {
	return 2 + (n-size-1)/step
}

func appendByteWindows(chunks []Chunk, doc Document, size, step int) []Chunk {
	text := doc.Text
	for start := 0; ; start += step {
		end := min(start+size, len(text))
		chunks = append(chunks, newChunk(doc, start, end, text[start:end]))
		if end == len(text) {
			return chunks
		}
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
	b := make([]byte, 0, len(docID)+24)
	b = append(b, docID...)
	b = append(b, ':')
	b = strconv.AppendInt(b, int64(start), 10)
	b = append(b, ':')
	b = strconv.AppendInt(b, int64(end), 10)
	h := sha1.Sum(b)
	return hex.EncodeToString(h[:8])
}
