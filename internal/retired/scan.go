// Package retired reports retired kit class names and data-* attributes
// in rendered HTML, in Go test binaries and under gofastr dev.
package retired

import (
	"bytes"
	stdhtml "html"

	"github.com/DonaldMurillo/gofastr/internal/asciicase"
)

// Scan calls visit once per start tag of html with the tag name, its
// attribute names and its class tokens, read the way a browser reads
// them. Arguments are only valid until visit returns.
func Scan(html []byte, visit func(tag []byte, attrs [][]byte, classes [][]byte)) {
	var attrs, classes [][]byte
	i := 0
	for i < len(html) {
		lt := bytes.IndexByte(html[i:], '<')
		if lt < 0 {
			return
		}
		i += lt
		if i+1 >= len(html) {
			return
		}
		rest := html[i+1:]
		switch c := rest[0]; {
		case c == '!' || c == '?':
			if bytes.HasPrefix(rest, []byte("!--")) {
				if body := rest[3:]; bytes.HasPrefix(body, []byte(">")) || bytes.HasPrefix(body, []byte("->")) {
					i += 1 + 3 + bytes.IndexByte(body, '>') + 1
					continue
				}
				end := commentEnd(rest[3:])
				if end < 0 {
					return
				}
				i += 1 + 3 + end
				continue
			}
			gt := bytes.IndexByte(rest, '>')
			if gt < 0 {
				return
			}
			i += 1 + gt + 1
		case c == '/':
			gt := bytes.IndexByte(rest, '>')
			if gt < 0 {
				return
			}
			i += 1 + gt + 1
		case isAlpha(c):
			nameEnd := tagNameEnd(rest)
			name := rest[:nameEnd]
			attrs, classes = attrs[:0], classes[:0]
			pos := scanAttrs(rest[nameEnd:], &attrs, &classes)
			visit(name, attrs, classes)
			if bytes.EqualFold(name, []byte("plaintext")) {
				return
			}
			if isRawText(name) {
				i = skipRawText(html, i+1+nameEnd+pos, name)
				continue
			}
			i += 1 + nameEnd + pos
		default:
			i++
		}
	}
}

func commentEnd(body []byte) int {
	for i := 0; i < len(body); {
		next := bytes.Index(body[i:], []byte("--"))
		if next < 0 {
			break
		}
		i += next
		switch {
		case bytes.HasPrefix(body[i:], []byte("-->")):
			return i + 3
		case bytes.HasPrefix(body[i:], []byte("--!>")):
			return i + 4
		}
		i++
	}
	return -1
}

func scanAttrs(b []byte, attrs *[][]byte, classes *[][]byte) int {
	i := 0
	for i < len(b) {
		i += skipWS(b[i:])
		if i >= len(b) {
			return i
		}
		if b[i] == '>' {
			return i + 1
		}
		if b[i] == '/' {
			i++
			continue
		}
		start := i
		if b[i] == '=' {
			i++
		}
		for i < len(b) && !isWS(b[i]) && b[i] != '=' && b[i] != '>' && b[i] != '/' {
			i++
		}
		name := b[start:i]
		if len(name) == 0 {
			i++
			continue
		}
		dup := hasAttr(*attrs, name)
		if !dup {
			*attrs = append(*attrs, name)
		}
		j := i + skipWS(b[i:])
		if j >= len(b) || b[j] != '=' {
			continue
		}
		j++
		j += skipWS(b[j:])
		if j >= len(b) {
			i = j
			continue
		}
		valueStart, valueEnd := -1, -1
		switch q := b[j]; q {
		case '"', '\'':
			vStart := j + 1
			end := bytes.IndexByte(b[vStart:], q)
			if end < 0 {
				valueStart, valueEnd = vStart, len(b)
				if !dup {
					recordClassValue(name, b[valueStart:valueEnd], classes)
				}
				return len(b)
			}
			valueStart, valueEnd = vStart, vStart+end
			i = valueEnd + 1
		default:
			valueStart = j
			for j < len(b) && !isWS(b[j]) && b[j] != '>' {
				j++
			}
			valueEnd = j
			i = j
		}
		if !dup {
			recordClassValue(name, b[valueStart:valueEnd], classes)
		}
	}
	return i
}

func hasAttr(attrs [][]byte, name []byte) bool {
	for _, a := range attrs {
		if asciicase.EqualFold(a, name) {
			return true
		}
	}
	return false
}

func recordClassValue(name, value []byte, classes *[][]byte) {
	if len(value) == 0 || !asciicase.EqualFold(name, []byte("class")) {
		return
	}
	if bytes.IndexByte(value, '&') >= 0 {
		value = []byte(stdhtml.UnescapeString(string(value)))
	}
	for len(value) > 0 {
		value = value[skipWS(value):]
		if len(value) == 0 {
			return
		}
		end := 0
		for end < len(value) && !isWS(value[end]) {
			end++
		}
		*classes = append(*classes, value[:end])
		value = value[end:]
	}
}

func skipRawText(html []byte, from int, name []byte) int {
	closeTag := make([]byte, 0, len(name)+2)
	closeTag = append(closeTag, '<', '/')
	closeTag = append(closeTag, name...)
	i := from
	for {
		idx := indexFold(html[i:], closeTag)
		if idx < 0 {
			return len(html)
		}
		after := i + idx + len(closeTag)
		if after >= len(html) || isWS(html[after]) || html[after] == '>' || html[after] == '/' {
			gt := bytes.IndexByte(html[after:], '>')
			if gt < 0 {
				return len(html)
			}
			return after + gt + 1
		}
		i = after
	}
}

func isAlpha(c byte) bool {
	return ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z')
}

func isWS(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f'
}

func skipWS(b []byte) int {
	n := 0
	for n < len(b) && isWS(b[n]) {
		n++
	}
	return n
}

func tagNameEnd(b []byte) int {
	i := 0
	for i < len(b) && !isWS(b[i]) && b[i] != '>' && b[i] != '/' {
		i++
	}
	return i
}

var rawTextElements = [][]byte{
	[]byte("script"), []byte("style"), []byte("textarea"), []byte("title"),
	[]byte("iframe"), []byte("noembed"), []byte("noframes"), []byte("xmp"), []byte("noscript"),
}

func isRawText(name []byte) bool {
	for _, el := range rawTextElements {
		if bytes.EqualFold(name, el) {
			return true
		}
	}
	return false
}

func indexFold(b, sub []byte) int {
	for i := 0; i+len(sub) <= len(b); i++ {
		if bytes.EqualFold(b[i:i+len(sub)], sub) {
			return i
		}
	}
	return -1
}
