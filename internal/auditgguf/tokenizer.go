package auditgguf

import (
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Tokenizer implements GPT-2 / SmolLM2 byte-level BPE encoding and decoding from GGUF metadata.
type Tokenizer struct {
	tokens     []string
	tokenToID  map[string]int
	tokenTypes []int32
	mergeRanks map[string]int
	specials   []specialToken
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
	applyTokenizerKV(f, tok)
	if err := indexTokenizerVocab(tok, rawTokens, rawTypes); err != nil {
		return nil, err
	}
	for rank, m := range rawMerges {
		tok.mergeRanks[m] = rank
	}
	tok.byteToRune, tok.runeToByte = buildGPT2ByteTables()
	return tok, nil
}

func applyTokenizerKV(f *GGUFFile, tok *Tokenizer) {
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
}

func indexTokenizerVocab(tok *Tokenizer, rawTokens []string, rawTypes []int32) error {
	for i, s := range rawTokens {
		tok.tokenToID[s] = i
		if i < len(rawTypes) && rawTypes[i] == 3 {
			if s == "" {
				return fmt.Errorf("gguf: control token %d has empty text", i)
			}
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
	return nil
}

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

// Encode tokenizes text (including ChatML control tokens) into token IDs.
func (t *Tokenizer) Encode(text string) []int {
	if text == "" {
		return nil
	}
	var ids []int
	pos := 0
	for pos < len(text) {
		if sp, ok := t.matchSpecialAt(text, pos); ok {
			ids = append(ids, sp.id)
			pos += len(sp.text)
			continue
		}
		nextSpecial := t.nextSpecialIndex(text, pos+1)
		for _, piece := range preTokenizeSmolLM(text[pos:nextSpecial], t.preType == "smollm") {
			ids = append(ids, t.encodePiece(piece)...)
		}
		pos = nextSpecial
	}
	return ids
}

func (t *Tokenizer) matchSpecialAt(text string, pos int) (specialToken, bool) {
	if text[pos] != '<' {
		return specialToken{}, false
	}
	for _, sp := range t.specials {
		if strings.HasPrefix(text[pos:], sp.text) {
			return sp, true
		}
	}
	return specialToken{}, false
}

func (t *Tokenizer) nextSpecialIndex(text string, from int) int {
	for search := from; search < len(text); search++ {
		if _, ok := t.matchSpecialAt(text, search); ok {
			return search
		}
	}
	return len(text)
}

// Decode converts token IDs back into a UTF-8 string.
func (t *Tokenizer) Decode(ids []int, skipSpecial bool) string {
	var raw []byte
	for _, id := range ids {
		if id < 0 || id >= len(t.tokens) {
			continue
		}
		isSpecial := id < len(t.tokenTypes) && t.tokenTypes[id] == 3
		if skipSpecial && isSpecial {
			continue
		}
		if isSpecial {
			raw = append(raw, t.tokens[id]...)
			continue
		}
		raw = t.appendTokenBytes(raw, t.tokens[id])
	}
	return string(raw)
}

func (t *Tokenizer) appendTokenBytes(raw []byte, tokStr string) []byte {
	for _, r := range tokStr {
		if b, ok := t.runeToByte[r]; ok {
			raw = append(raw, b)
		} else {
			var tmp [4]byte
			n := utf8.EncodeRune(tmp[:], r)
			raw = append(raw, tmp[:n]...)
		}
	}
	return raw
}

func (t *Tokenizer) encodePiece(piece string) []int {
	if cached, ok := t.bpeCache[piece]; ok {
		return cached
	}
	symbols := make([]string, len(piece))
	for i := 0; i < len(piece); i++ {
		symbols[i] = string(t.byteToRune[piece[i]])
	}
	for len(symbols) > 1 {
		bestIdx := t.findBestMerge(symbols)
		if bestIdx < 0 {
			break
		}
		symbols = mergeSymbolPair(symbols, symbols[bestIdx], symbols[bestIdx+1])
	}
	ids := t.symbolsToIDs(symbols)
	if len(t.bpeCache) < 16384 {
		t.bpeCache[piece] = ids
	}
	return ids
}

func (t *Tokenizer) findBestMerge(symbols []string) int {
	bestRank := int(^uint(0) >> 1)
	bestIdx := -1
	for i := 0; i < len(symbols)-1; i++ {
		if rank, ok := t.mergeRanks[symbols[i]+" "+symbols[i+1]]; ok && rank < bestRank {
			bestRank = rank
			bestIdx = i
		}
	}
	return bestIdx
}

func mergeSymbolPair(symbols []string, first, second string) []string {
	merged := first + second
	next := make([]string, 0, len(symbols)-1)
	for i := 0; i < len(symbols); {
		if i < len(symbols)-1 && symbols[i] == first && symbols[i+1] == second {
			next = append(next, merged)
			i += 2
		} else {
			next = append(next, symbols[i])
			i++
		}
	}
	return next
}

func (t *Tokenizer) symbolsToIDs(symbols []string) []int {
	ids := make([]int, 0, len(symbols))
	for _, sym := range symbols {
		if id, ok := t.tokenToID[sym]; ok {
			ids = append(ids, id)
			continue
		}
		for i := 0; i < len(sym); i++ {
			if id, ok := t.tokenToID[string(t.byteToRune[sym[i]])]; ok {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

func preTokenizeSmolLM(text string, splitDigits bool) []string {
	if text == "" {
		return nil
	}
	var out []string
	if !splitDigits {
		return appendGPT2Pieces(out, text)
	}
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
		if clen := matchGPT2Contraction(s[i:]); clen > 0 {
			out = append(out, s[i:i+clen])
			i += clen
			continue
		}
		if end, ok := matchGPT2SpacePrefixed(s, i); ok {
			out = append(out, s[i:end])
			i = end
			continue
		}
		if end, ok := matchGPT2ClassSpan(s, i); ok {
			out = append(out, s[i:end])
			i = end
			continue
		}
		end := scanGPT2Whitespace(s, i)
		out = append(out, s[i:end])
		i = end
	}
	return out
}

func matchGPT2SpacePrefixed(s string, i int) (int, bool) {
	if s[i] != ' ' || i+1 >= len(s) {
		return i, false
	}
	return matchGPT2ClassSpan(s, i+1)
}

func matchGPT2ClassSpan(s string, start int) (int, bool) {
	r, sz := utf8.DecodeRuneInString(s[start:])
	switch {
	case unicode.IsLetter(r):
		return scanRunesWhile(s, start+sz, unicode.IsLetter), true
	case unicode.IsNumber(r):
		return scanRunesWhile(s, start+sz, unicode.IsNumber), true
	case !unicode.IsSpace(r):
		return scanRunesWhile(s, start+sz, isGPT2Punct), true
	default:
		return start, false
	}
}

func scanRunesWhile(s string, j int, pred func(rune) bool) int {
	for j < len(s) {
		rr, rsz := utf8.DecodeRuneInString(s[j:])
		if !pred(rr) {
			break
		}
		j += rsz
	}
	return j
}

func isGPT2Punct(r rune) bool {
	return !unicode.IsSpace(r) && !unicode.IsLetter(r) && !unicode.IsNumber(r)
}

func scanGPT2Whitespace(s string, i int) int {
	_, sz := utf8.DecodeRuneInString(s[i:])
	j := i + sz
	lastStart := i
	for j < len(s) {
		rr, rsz := utf8.DecodeRuneInString(s[j:])
		if !unicode.IsSpace(rr) {
			break
		}
		lastStart = j
		j += rsz
	}
	if j < len(s) && lastStart > i {
		return lastStart
	}
	return j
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
