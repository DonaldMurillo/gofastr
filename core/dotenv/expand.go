package dotenv

import (
	"errors"
	"strings"
)

// Expand substitutes ${NAME} in s from local, then envFn (which may be nil); undefined names are empty,
// looked-up values go in verbatim, \$ is a literal $, and bare $NAME or an unclosed ${ is left as is.
func Expand(s string, local map[string]string, envFn func(string) (string, bool)) string {
	e := &expander{local: local, envFn: envFn, limit: -1}
	e.expand(s)
	return e.b.String()
}

var errTrailingBackslash = errors.New("trailing backslash in double-quoted value")

func expandDouble(s string, src *sources, limit int) (out string, ok bool, err error) {
	e := &expander{limit: limit, quoted: true, src: src}
	e.expand(s)
	if e.err != nil {
		return "", true, e.err
	}
	if e.over {
		return "", false, nil
	}
	return e.b.String(), true, nil
}

type expander struct {
	local  map[string]string
	envFn  func(string) (string, bool)
	limit  int
	quoted bool
	src    *sources
	over   bool
	err    error
	b      strings.Builder
}

func (e *expander) write(s string) {
	if e.over {
		return
	}
	if e.limit >= 0 && e.b.Len()+len(s) > e.limit {
		e.over = true
		return
	}
	e.b.WriteString(s)
}

func (e *expander) expand(s string) {
	references := e.src != nil || !e.quoted
	i, lit := 0, 0
	for i < len(s) && !e.over {
		if e.isEscape(s[i:]) {
			if i+1 == len(s) {
				e.err = errTrailingBackslash
				return
			}
			e.write(s[lit:i])
			e.write(quotedEscape(s[i : i+2]))
			i += 2
			lit = i
			continue
		}
		if references && strings.HasPrefix(s[i:], "${") {
			switch end := e.writeReference(s, lit, i); {
			case end >= 0:
				i, lit = end, end
				continue
			case !e.quoted:
				e.write(s[lit:])
				return
			}
		}
		i++
	}
	e.write(s[lit:])
}

func (e *expander) isEscape(s string) bool {
	return s[0] == '\\' && (e.quoted || strings.HasPrefix(s, "\\$"))
}

func (e *expander) writeReference(s string, lit, start int) int {
	end := strings.IndexByte(s[start+2:], '}')
	if end < 0 {
		return -1
	}
	e.write(s[lit:start])
	name := s[start+2 : start+2+end]
	if name == "" {
		e.write("${}")
	} else {
		e.lookup(name)
	}
	return start + 2 + end + 1
}

func quotedEscape(s string) string {
	switch s[1] {
	case 'n':
		return "\n"
	case 't':
		return "\t"
	case 'r':
		return "\r"
	case '"', '\\', '$':
		return s[1:]
	default:
		return s
	}
}

func (e *expander) lookup(name string) {
	if e.src != nil {
		e.lookupSources(name)
		return
	}
	if v, ok := e.local[name]; ok {
		e.write(v)
		return
	}
	if e.envFn != nil {
		//gofastr:allow(recovercallback) envFn is Expand's caller-supplied lookup (os.LookupEnv in practice), called synchronously on the caller's goroutine exactly as it was as a parameter; no dispatch loop runs it
		if v, ok := e.envFn(name); ok {
			e.write(v)
		}
	}
}

func (e *expander) lookupSources(name string) {
	src := e.src
	outside := func(v string) {
		if !src.external[name] {
			src.external[name] = true
			src.credited += len(v)
			if e.limit >= 0 {
				e.limit += expansionFactor * len(v)
			}
		}
		e.write(v)
	}
	if src.envFn != nil {
		//gofastr:allow(recovercallback) envFn is os.LookupEnv from Load, called synchronously on the caller's goroutine; no dispatch loop runs it
		if v, ok := src.envFn(name); ok {
			outside(v)
			return
		}
	}
	if v, ok := src.shadow[name]; ok {
		outside(v)
		return
	}
	if v, ok := src.local[name]; ok {
		e.write(v)
	}
}
