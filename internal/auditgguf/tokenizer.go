package auditgguf

import (
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Tokenizer implements GPT-2 / SmolLM2 byte-level BPE encoding and decoding
// directly from GGUF tokenizer metadata.
type Tokenizer struct {
	tokens     []string
	tokenToID  map[string]int
	tokenTypes []int32
	mergeRanks map[string]int
	specials   []specialToken // sorted longest-first for greedy special matching
	preType    string
	BOSID      int
	EOSID      int
	EOTID      int
	byteToRune [256]rune
	runeToByte map[rune]byte
	bpeCache   map[string][]int
}

type specialToken struct {
	text string
	id   int
}

// LoadTokenizer constructs a Tokenizer from parsed GGUF KV metadata.
func LoadTokenizer(f *GGUFFile) (*Tokenizer, error) {
	rawTokens, ok := f.KV["tokenizer.ggml.tokens"].([]string)
	if !ok || len(rawTokens) == 0 {
		return nil, fmt.Errorf("gguf: missing tokenizer.ggml.tokens")
	}
	rawMerges, ok := f.KV["tokenizer.ggml.merges"].([]string)
	if !ok {
		return nil, fmt.Errorf("gguf: missing tokenizer.ggml.merges")
	}
	rawTypes, _ := f.KV["tokenizer.ggml.token_type"].([]int32)

	tok := &Tokenizer{
		tokens:     rawTokens,
		tokenToID:  make(map[string]int, len(rawTokens)),
		tokenTypes: rawTypes,
		mergeRanks: make(map[string]int, len(rawMerges)),
		preType:    "smollm",
		BOSID:      1,
		EOSID:      2,
		EOTID:      0,
		bpeCache:   make(map[string][]int, 2048),
	}
	if p, ok := f.kvString("tokenizer.ggml.pre"); ok && p != "" {
		tok.preType = p
	}
	if id, ok := f.kvInt("tokenizer.ggml.bos_token_id"); ok {
		tok.BOSID = id
	}
	if id, ok := f.kvInt("tokenizer.ggml.eos_token_id"); ok {
		tok.EOSID = id
	}
	if id, ok := f.kvInt("tokenizer.ggml.unknown_token_id"); ok {
		tok.EOTID = id
	}

	for i, s := range rawTokens {
		tok.tokenToID[s] = i
		if i < len(rawTypes) && rawTypes[i] == 3 {
			tok.specials = append(tok.specials, specialToken{text: s, id: i})
		}
	}
	if id, ok := tok.tokenToID["<|endoftext|>"]; ok {
		tok.EOTID = id
	}
	sort.Slice(tok.specials, func(i, j int) bool {
		if len(tok.specials[i].text) != len(tok.specials[j].text) {
			return len(tok.specials[i].text) > len(tok.specials[j].text)
		}
		return tok.specials[i].id < tok.specials[j].id
	})

	for rank, m := range rawMerges {
		tok.mergeRanks[m] = rank
	}

	tok.byteToRune, tok.runeToByte = buildGPT2ByteTables()
	return tok, nil
}

// buildGPT2ByteTables creates the canonical GPT-2 bytes_to_unicode bijection.
func buildGPT2ByteTables() ([256]rune, map[rune]byte) {
	var b2r [256]rune
	r2b := make(map[rune]byte, 256)
	used := [256]bool{}

	for b := int('!'); b <= int('~'); b++ {
		used[b] = true
		b2r[b] = rune(b)
		r2b[rune(b)] = byte(b)
	}
	for b := 0xA1; b <= 0xAC; b++ {
		used[b] = true
		b2r[b] = rune(b)
		r2b[rune(b)] = byte(b)
	}
	for b := 0xAE; b <= 0xFF; b++ {
		used[b] = true
		b2r[b] = rune(b)
		r2b[rune(b)] = byte(b)
	}

	extra := rune(256)
	for b := 0; b < 256; b++ {
		if !used[b] {
			b2r[b] = extra
			r2b[extra] = byte(b)
			extra++
		}
	}
	return b2r, r2b
}

// Encode tokenizes text (including ChatML control tokens such as <|im_start|>)
// into token IDs.
func (t *Tokenizer) Encode(text string) []int {
	if text == "" {
		return nil
	}
	var ids []int
	pos := 0
	for pos < len(text) {
		// Check for any control/special token starting at pos.
		if text[pos] == '<' {
			matched := false
			for _, sp := range t.specials {
				if strings.HasPrefix(text[pos:], sp.text) {
					ids = append(ids, sp.id)
					pos += len(sp.text)
					matched = true
					break
				}
			}
			if matched {
				continue
			}
		}
		// Find next potential special token boundary.
		nextSpecial := len(text)
		for search := pos + 1; search < len(text); search++ {
			if text[search] != '<' {
				continue
			}
			for _, sp := range t.specials {
				if strings.HasPrefix(text[search:], sp.text) {
					nextSpecial = search
					break
				}
			}
			if nextSpecial != len(text) {
				break
			}
		}
		segment := text[pos:nextSpecial]
		for _, piece := range preTokenizeSmolLM(segment, t.preType == "smollm") {
			ids = append(ids, t.encodePiece(piece)...)
		}
		pos = nextSpecial
	}
	return ids
}

// Decode converts token IDs back into a UTF-8 string.
func (t *Tokenizer) Decode(ids []int, skipSpecial bool) string {
	var raw []byte
	for _, id := range ids {
		if id < 0 || id >= len(t.tokens) {
			continue
		}
		if skipSpecial && id < len(t.tokenTypes) && t.tokenTypes[id] == 3 {
			continue
		}
		tokStr := t.tokens[id]
		if id < len(t.tokenTypes) && t.tokenTypes[id] == 3 {
			raw = append(raw, tokStr...)
			continue
		}
		for _, r := range tokStr {
			if b, ok := t.runeToByte[r]; ok {
				raw = append(raw, b)
			} else {
				var tmp [4]byte
				n := utf8.EncodeRune(tmp[:], r)
				raw = append(raw, tmp[:n]...)
			}
		}
	}
	return string(raw)
}

func (t *Tokenizer) encodePiece(piece string) []int {
	if cached, ok := t.bpeCache[piece]; ok {
		return cached
	}
	// Convert raw UTF-8 bytes into GPT-2 unicode symbols.
	symbols := make([]string, len(piece))
	for i := 0; i < len(piece); i++ {
		symbols[i] = string(t.byteToRune[piece[i]])
	}
	if len(symbols) > 1 {
		for {
			bestRank := int(^uint(0) >> 1)
			bestIdx := -1
			for i := 0; i < len(symbols)-1; i++ {
				if rank, ok := t.mergeRanks[symbols[i]+" "+symbols[i+1]]; ok && rank < bestRank {
					bestRank = rank
					bestIdx = i
				}
			}
			if bestIdx < 0 {
				break
			}
			merged := symbols[bestIdx] + symbols[bestIdx+1]
			next := make([]string, 0, len(symbols)-1)
			for i := 0; i < len(symbols); {
				if i < len(symbols)-1 && symbols[i] == symbols[bestIdx] && symbols[i+1] == symbols[bestIdx+1] {
					next = append(next, merged)
					i += 2
				} else {
					next = append(next, symbols[i])
					i++
				}
			}
			symbols = next
			if len(symbols) == 1 {
				break
			}
		}
	}
	ids := make([]int, 0, len(symbols))
	for _, sym := range symbols {
		if id, ok := t.tokenToID[sym]; ok {
			ids = append(ids, id)
		} else {
			// Fallback byte-by-byte if an unknown symbol ever appears.
			for i := 0; i < len(sym); i++ {
				if id, ok := t.tokenToID[string(t.byteToRune[sym[i]])]; ok {
					ids = append(ids, id)
				}
			}
		}
	}
	if len(t.bpeCache) < 16384 {
		t.bpeCache[piece] = ids
	}
	return ids
}

// preTokenizeSmolLM implements the exact SmolLM2 / StarCoder2 pre-tokenizer:
//  1. When splitDigits is true (smollm): isolate every Unicode digit (\p{N}).
//  2. On each remaining span, split using the GPT-2 regex:
//     's|'t|'re|'ve|'m|'ll|'d| ?\p{L}+| ?\p{N}+| ?[^\s\p{L}\p{N}]+|\s+(?!\S)|\s+
func preTokenizeSmolLM(text string, splitDigits bool) []string {
	if text == "" {
		return nil
	}
	var out []string
	if !splitDigits {
		return appendGPT2Pieces(out, text)
	}
	// Stage 1: isolate each \p{N} digit rune.
	start := 0
	for i := 0; i < len(text); {
		r, sz := utf8.DecodeRuneInString(text[i:])
		if unicode.IsNumber(r) {
			if i > start {
				out = appendGPT2Pieces(out, text[start:i])
			}
			out = append(out, text[i:i+sz])
			i += sz
			start = i
			continue
		}
		i += sz
	}
	if start < len(text) {
		out = appendGPT2Pieces(out, text[start:])
	}
	return out
}

func appendGPT2Pieces(out []string, s string) []string {
	n := len(s)
	for i := 0; i < n; {
		// 1. Contractions: 's|'t|'re|'ve|'m|'ll|'d
		if s[i] == '\'' {
			if clen := matchGPT2Contraction(s[i:]); clen > 0 {
				out = append(out, s[i:i+clen])
				i += clen
				continue
			}
		}

		r, sz := utf8.DecodeRuneInString(s[i:])

		// 2. Optional single ASCII space followed by letters, numbers, or punctuation.
		if r == ' ' && i+1 < n {
			nextR, nextSz := utf8.DecodeRuneInString(s[i+1:])
			if unicode.IsLetter(nextR) {
				j := i + 1 + nextSz
				for j < n {
					rr, rsz := utf8.DecodeRuneInString(s[j:])
					if !unicode.IsLetter(rr) {
						break
					}
					j += rsz
				}
				out = append(out, s[i:j])
				i = j
				continue
			}
			if unicode.IsNumber(nextR) {
				j := i + 1 + nextSz
				for j < n {
					rr, rsz := utf8.DecodeRuneInString(s[j:])
					if !unicode.IsNumber(rr) {
						break
					}
					j += rsz
				}
				out = append(out, s[i:j])
				i = j
				continue
			}
			if !unicode.IsSpace(nextR) {
				j := i + 1 + nextSz
				for j < n {
					rr, rsz := utf8.DecodeRuneInString(s[j:])
					if unicode.IsSpace(rr) || unicode.IsLetter(rr) || unicode.IsNumber(rr) {
						break
					}
					j += rsz
				}
				out = append(out, s[i:j])
				i = j
				continue
			}
		}

		// 3. Letters without leading space: \p{L}+
		if unicode.IsLetter(r) {
			j := i + sz
			for j < n {
				rr, rsz := utf8.DecodeRuneInString(s[j:])
				if !unicode.IsLetter(rr) {
					break
				}
				j += rsz
			}
			out = append(out, s[i:j])
			i = j
			continue
		}

		// 4. Numbers without leading space: \p{N}+
		if unicode.IsNumber(r) {
			j := i + sz
			for j < n {
				rr, rsz := utf8.DecodeRuneInString(s[j:])
				if !unicode.IsNumber(rr) {
					break
				}
				j += rsz
			}
			out = append(out, s[i:j])
			i = j
			continue
		}

		// 5. Punctuation/symbols without leading space: [^\s\p{L}\p{N}]+
		if !unicode.IsSpace(r) {
			j := i + sz
			for j < n {
				rr, rsz := utf8.DecodeRuneInString(s[j:])
				if unicode.IsSpace(rr) || unicode.IsLetter(rr) || unicode.IsNumber(rr) {
					break
				}
				j += rsz
			}
			out = append(out, s[i:j])
			i = j
			continue
		}

		// 6. Whitespace: \s+(?!\S) | \s+
		j := i + sz
		lastStart := i
		for j < n {
			rr, rsz := utf8.DecodeRuneInString(s[j:])
			if !unicode.IsSpace(rr) {
				break
			}
			lastStart = j
			j += rsz
		}
		if j < n && lastStart > i {
			// Followed by non-whitespace and we have >=2 whitespace runes:
			// \s+(?!\S) stops before the last whitespace rune so a single space
			// can attach to the next word/punctuation token.
			out = append(out, s[i:lastStart])
			i = lastStart
		} else {
			out = append(out, s[i:j])
			i = j
		}
	}
	return out
}

func matchGPT2Contraction(s string) int {
	if len(s) >= 3 {
		switch s[:3] {
		case "'re", "'ve", "'ll":
			return 3
		}
	}
	if len(s) >= 2 {
		switch s[:2] {
		case "'s", "'t", "'m", "'d":
			return 2
		}
	}
	return 0
}
