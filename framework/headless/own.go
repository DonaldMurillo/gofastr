package headless

import (
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// Own marks every top-level element of h data-cui-internal, leaving text and
// marked elements as they are, so a slot holding only Own'd markup counts as
// the component's own.
func Own(h render.HTML) render.HTML {
	s := string(h)
	tags, _ := scanTop(s)
	var b strings.Builder
	last := 0
	for _, t := range tags {
		if t.marked {
			continue
		}
		b.WriteString(s[last:t.end])
		b.WriteString(` data-cui-internal=""`)
		last = t.end
	}
	if last == 0 {
		return h
	}
	b.WriteString(s[last:])
	return render.HTML(b.String())
}

// OwnedSlot reports whether h consists exclusively of elements marked owned
// via [Own] (data-cui-internal), matching the slot ownership rule used by
// [Disclosure] and [Card].
func OwnedSlot(h render.HTML) bool { return ownedSlot(h) }

func ownedSlot(h render.HTML) bool {
	tags, text := scanTop(string(h))
	if len(tags) == 0 || text {
		return false
	}
	for _, t := range tags {
		if !t.marked {
			return false
		}
	}
	return true
}

func internalIf(on bool, own html.Attrs) html.Attrs {
	if on {
		return Internal(own)
	}
	return own
}

func allOwn(hs ...render.HTML) bool {
	for _, h := range hs {
		if h != "" && !ownedSlot(h) {
			return false
		}
	}
	return true
}

type topTag struct {
	end    int
	marked bool
}

func scanTop(s string) (tags []topTag, text bool) {
	depth := 0
	for i := 0; i < len(s); {
		if s[i] != '<' || i+1 >= len(s) {
			text = text || (depth == 0 && !isSpaceByte(s[i]))
			i++
			continue
		}
		next, stop := scanTagAt(s, i, &depth, &tags, &text)
		if stop {
			return tags, text
		}
		i = next
	}
	return tags, text
}

func scanTagAt(s string, i int, depth *int, tags *[]topTag, text *bool) (int, bool) {
	if strings.HasPrefix(s[i:], "<!--") {
		end := strings.Index(s[i+4:], "-->")
		return i + 4 + end + 3, end < 0
	}
	if s[i+1] == '/' {
		end := strings.IndexByte(s[i:], '>')
		*depth--
		return i + end + 1, end < 0
	}
	if !isTagStart(s[i+1]) {
		*text = *text || *depth == 0
		return i + 1, false
	}
	return scanOpenTag(s, i, depth, tags)
}

func scanOpenTag(s string, i int, depth *int, tags *[]topTag) (int, bool) {
	name, attrs, end, selfClose := scanStartTag(s, i)
	if end < 0 {
		return 0, true
	}
	if *depth == 0 {
		at := end
		if selfClose {
			at = end - 1
		}
		*tags = append(*tags, topTag{end: at, marked: attrs["data-cui-internal"]})
	}
	next := end + 1
	if selfClose || isVoid(name) {
		return next, false
	}
	if rawText(name) {
		close := strings.Index(strings.ToLower(s[next:]), "</"+name)
		if close < 0 {
			return 0, true
		}
		next += close
	}
	*depth++
	return next, false
}

func scanStartTag(s string, i int) (name string, attrs map[string]bool, end int, selfClose bool) {
	j := scanWord(s, i+1, false)
	name = strings.ToLower(s[i+1 : j])
	attrs = map[string]bool{}
	for j < len(s) {
		j = skipSpaceBytes(s, j)
		if j >= len(s) {
			return name, attrs, -1, false
		}
		if s[j] == '>' {
			return name, attrs, j, false
		}
		if s[j] == '/' {
			if j+1 < len(s) && s[j+1] == '>' {
				return name, attrs, j + 1, true
			}
			j++
			continue
		}
		k := scanWord(s, j, true)
		attrs[strings.ToLower(s[j:k])] = true
		j = scanAttrValue(s, k)
		if j < 0 {
			return name, attrs, -1, false
		}
	}
	return name, attrs, -1, false
}

func skipSpaceBytes(s string, j int) int {
	for j < len(s) && isSpaceByte(s[j]) {
		j++
	}
	return j
}

func scanWord(s string, j int, stopOnEq bool) int {
	for j < len(s) && !isSpaceByte(s[j]) && s[j] != '>' && s[j] != '/' && (!stopOnEq || s[j] != '=') {
		j++
	}
	return j
}

func scanAttrValue(s string, j int) int {
	if j >= len(s) || s[j] != '=' {
		return j
	}
	j++
	if j < len(s) && (s[j] == '"' || s[j] == '\'') {
		close := strings.IndexByte(s[j+1:], s[j])
		if close < 0 {
			return -1
		}
		return j + close + 2
	}
	for j < len(s) && !isSpaceByte(s[j]) && s[j] != '>' {
		j++
	}
	return j
}

func isTagStart(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

func isSpaceByte(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f'
}

func rawText(name string) bool {
	switch name {
	case "script", "style", "textarea", "title":
		return true
	}
	return false
}
