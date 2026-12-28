package i18n

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
)

// Phrase is one user-facing string: its catalog key and English text. Make
// one with [Define] at package level.
type Phrase struct {
	key, english string
}

var (
	phrasesMu        sync.RWMutex
	phrases          = map[string]string{}
	phraseTables     []string
	phraseTableCount int
)

// Define registers a phrase; it panics on a malformed key, empty English, or
// a key already defined with other English.
func Define(key, english string) Phrase {
	if err := checkPhraseKey(key); err != nil {
		panic("i18n.Define: " + err.Error())
	}
	if english == "" {
		panic(fmt.Sprintf("i18n.Define(%q): empty English text", key))
	}
	phrasesMu.Lock()
	defer phrasesMu.Unlock()
	if prev, ok := lookupPhraseLocked(key); ok && prev != english {
		panic(fmt.Sprintf("i18n.Define(%q): already defined as %q", key, prev))
	}
	phrases[key] = english
	return Phrase{key: key, english: english}
}

// DefineTable registers a packed table of phrases into dsts. packed encodes
// len(dsts) entries in the form "\x1f<key>\x00<english>" terminated by "\x1f".
// It enforces the same validation and conflict checks as [Define] without
// emitting per-phrase init code or allocating permanent map entries.
func DefineTable(dsts []*Phrase, packed string) {
	if len(dsts) == 0 {
		return
	}
	if len(packed) < 2 || packed[0] != '\x1f' || packed[len(packed)-1] != '\x1f' {
		panic("i18n.DefineTable: malformed table framing")
	}
	phrasesMu.Lock()
	defer phrasesMu.Unlock()
	pos := 1
	for i, dst := range dsts {
		key, english, nextPos, ok := nextPackedEntry(packed, pos)
		if !ok {
			panic(fmt.Sprintf("i18n.DefineTable: truncated entry %d", i))
		}
		validateTableEntryLocked(key, english, packed[:pos])
		*dst = Phrase{key: key, english: english}
		pos = nextPos
	}
	if pos != len(packed) {
		panic("i18n.DefineTable: trailing entries past dsts")
	}
	phraseTables = append(phraseTables, packed)
	phraseTableCount += len(dsts)
}

func validateTableEntryLocked(key, english, prefix string) {
	if err := checkPhraseKey(key); err != nil {
		panic("i18n.Define: " + err.Error())
	}
	if english == "" {
		panic(fmt.Sprintf("i18n.Define(%q): empty English text", key))
	}
	if prev, ok := lookupPhraseLocked(key); ok && prev != english {
		panic(fmt.Sprintf("i18n.Define(%q): already defined as %q", key, prev))
	}
	if len(prefix) > 1 {
		if prev, ok := lookupInPacked(prefix, key); ok && prev != english {
			panic(fmt.Sprintf("i18n.Define(%q): already defined as %q", key, prev))
		}
	}
}

func nextPackedEntry(packed string, pos int) (key, english string, nextPos int, ok bool) {
	rest := packed[pos:]
	sep := strings.IndexByte(rest, 0)
	if sep < 0 {
		return "", "", 0, false
	}
	key = rest[:sep]
	afterKey := rest[sep+1:]
	end := strings.IndexByte(afterKey, '\x1f')
	if end < 0 {
		return "", "", 0, false
	}
	return key, afterKey[:end], pos + sep + 1 + end + 1, true
}

func lookupPhraseLocked(key string) (string, bool) {
	if prev, ok := phrases[key]; ok {
		return prev, true
	}
	for _, tbl := range phraseTables {
		if prev, ok := lookupInPacked(tbl, key); ok {
			return prev, true
		}
	}
	return "", false
}

func lookupInPacked(tbl, key string) (string, bool) {
	var needleBuf [128]byte
	var needle string
	if len(key)+2 <= len(needleBuf) {
		needleBuf[0] = '\x1f'
		copy(needleBuf[1:], key)
		needleBuf[1+len(key)] = 0
		needle = string(needleBuf[:len(key)+2])
	} else {
		needle = "\x1f" + key + "\x00"
	}
	idx := strings.Index(tbl, needle)
	if idx < 0 {
		return "", false
	}
	after := tbl[idx+len(needle):]
	end := strings.IndexByte(after, '\x1f')
	if end < 0 {
		return "", false
	}
	return after[:end], true
}

func isPhraseKeyByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-'
}

func checkPhraseKey(key string) error {
	dots := 0
	segStart := 0
	for i := 0; i <= len(key); i++ {
		if i < len(key) && key[i] != '.' {
			if !isPhraseKeyByte(key[i]) {
				return fmt.Errorf("key %q has byte %#x outside [A-Za-z0-9_-]", key, key[i])
			}
			continue
		}
		if i == segStart {
			return fmt.Errorf("key %q has an empty segment", key)
		}
		if i < len(key) {
			dots++
			segStart = i + 1
		}
	}
	if dots == 0 {
		return fmt.Errorf("key %q needs a namespace (a.b)", key)
	}
	return nil
}

// Phrases returns every defined key with its English text.
func Phrases() map[string]string {
	phrasesMu.RLock()
	defer phrasesMu.RUnlock()
	if len(phraseTables) == 0 {
		return maps.Clone(phrases)
	}
	out := make(map[string]string, len(phrases)+phraseTableCount)
	for _, tbl := range phraseTables {
		for pos := 1; pos < len(tbl); {
			key, english, nextPos, ok := nextPackedEntry(tbl, pos)
			if !ok {
				break
			}
			out[key] = english
			pos = nextPos
		}
	}
	maps.Copy(out, phrases)
	return out
}

// Key is the catalog key.
func (p Phrase) Key() string { return p.key }

// English is the text shown when no catalog has the key.
func (p Phrase) English() string { return p.english }

// Code is the key's last segment, the stable code clients branch on.
func (p Phrase) Code() string { return p.key[strings.LastIndexByte(p.key, '.')+1:] }

// Format is p's English text with params filled.
func (p Phrase) Format(params ...map[string]any) string {
	return Fill(p.english, mergeParams(params))
}

// IsZero reports whether p was never defined.
func (p Phrase) IsZero() bool { return p.key == "" }

// Text translates p for ctx's locale through ctx's translator, else
// [Default], filling params; the zero Phrase renders "".
func (p Phrase) Text(ctx context.Context, params ...map[string]any) string {
	if p.key == "" {
		return ""
	}
	var merged map[string]any
	if len(params) > 0 {
		merged = translateParams(ctx, mergeParams(params))
	}
	tr := TranslatorFrom(ctx)
	if tr == nil {
		tr = Default()
	}
	if tr != nil {
		if s := tr.T(ctx, p.key, merged); s != p.key {
			return s
		}
	}
	if len(merged) == 0 {
		return p.english
	}
	return fill(p.english, merged, cldrEnglish().loc)
}

func innermostCode(outer Phrased, code string) string {
	var cur error = outer
	for next := errors.Unwrap(cur); next != nil; next = errors.Unwrap(cur) {
		in, ok := errors.AsType[Phrased](next)
		if !ok {
			break
		}
		if p, _ := in.Phrased(); !p.IsZero() {
			code = p.Code()
		}
		cur = in
	}
	return code
}

func translateParams(ctx context.Context, params map[string]any) map[string]any {
	for k, v := range params {
		if e, ok := v.(Phrased); ok {
			if ph, pp := e.Phrased(); !ph.IsZero() {
				params[k] = ph.Text(ctx, pp)
			}
		}
	}
	return params
}

// Phrased is an error whose message is a phrase.
type Phrased interface {
	error
	Phrased() (Phrase, map[string]any)
}

// Error is the plain [Phrased] error; Error() is the English message.
type Error struct {
	Reason Phrase
	Params map[string]any
	Err    error // wrapped cause (optional), never shown
}

// NewError returns an *Error for p with params.
func NewError(p Phrase, params ...map[string]any) *Error {
	m := mergeParams(params)
	if m == nil {
		m = map[string]any{}
	}
	return &Error{Reason: p, Params: m}
}

// Wrap returns an *Error for p whose {{detail}} is err, which it wraps.
func Wrap(p Phrase, err error, params ...map[string]any) *Error {
	m := mergeParams(params)
	if m == nil {
		m = map[string]any{"detail": err}
	} else {
		m["detail"] = err
	}
	return &Error{Reason: p, Params: m, Err: err}
}

func (e *Error) Error() string { return e.Reason.Format(e.Params) }

func (e *Error) Unwrap() error { return e.Err }

// Phrased implements [Phrased].
func (e *Error) Phrased() (Phrase, map[string]any) { return e.Reason, e.Params }

// ErrorText renders err for ctx's locale with the innermost phrased code; an
// unphrased err fills frame's {{detail}}, or with a zero frame is its own text.
func ErrorText(ctx context.Context, err error, frame Phrase) (text, code string) {
	if e, ok := errors.AsType[Phrased](err); ok {
		if p, params := e.Phrased(); !p.IsZero() {
			return p.Text(ctx, params), innermostCode(e, p.Code())
		}
	}
	if frame.IsZero() {
		return err.Error(), ""
	}
	return frame.Text(ctx, map[string]any{"detail": err.Error()}), frame.Code()
}

type translatorCtxKey struct{}

// WithTranslator attaches tr to ctx.
func WithTranslator(ctx context.Context, tr *Translator) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, translatorCtxKey{}, tr)
}

// TranslatorFrom returns the translator on ctx, or nil.
func TranslatorFrom(ctx context.Context) *Translator {
	if ctx == nil {
		return nil
	}
	tr, _ := ctx.Value(translatorCtxKey{}).(*Translator)
	return tr
}
