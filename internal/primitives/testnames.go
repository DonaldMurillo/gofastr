package primitives

import (
	"regexp"
	"slices"
	"strings"
)

// TestLister is the optional part of a LanguageAdapter that names the
// tests a test file declares and its runner runs. A name joins the
// enclosing groups and the test with "::", outermost first. A test_file
// enforcer can name a test only in a language whose adapter has it.
type TestLister interface {
	TestNames(rel string, src []byte) []string
}

// namesTest reports whether ref is one of names or the tail of one from a
// "::" on, so a test can be named with or without its groups.
func namesTest(names []string, ref string) bool {
	return slices.ContainsFunc(names, func(name string) bool {
		return name == ref || strings.HasSuffix(name, "::"+ref)
	})
}

// TestNames lists the test_ functions of a Python test file, with their
// class. It leaves out one that a skip decorator switches off, on the
// function or on its class, and a method of a class no runner collects.
func (a pyAdapter) TestNames(rel string, src []byte) []string {
	if !a.IsTestFile(rel) {
		return nil
	}
	lines := splitLines(scanPythonText(src, true))
	spans := a.funcSpans(src, lines, true)
	bases := pyClassBases(lines, spans)
	off := map[string]bool{}
	var out []string
	for _, span := range spans {
		dot := strings.LastIndexByte(span.Name, '.')
		class, name := span.Name[:max(dot, 0)], span.Name[dot+1:]
		skipped := off[class] || pySkipDecorated(lines, span.Start)
		if _, isClass := bases[span.Name]; isClass {
			off[span.Name] = skipped || !pyCollected(span.Name, bases)
			continue
		}
		if !skipped && strings.HasPrefix(name, "test_") {
			out = append(out, strings.ReplaceAll(span.Name, ".", "::"))
		}
	}
	return out
}

// pyClassBases gives, for each class among spans, the bases its header
// names: the text between its brackets, split at the commas, without the
// keyword arguments.
func pyClassBases(lines []string, spans []FuncSpan) map[string][]string {
	out := map[string][]string{}
	for _, span := range spans {
		if span.Start < 1 || span.Start > len(lines) || !rePyClass.MatchString(lines[span.Start-1]) {
			continue
		}
		header := pyClassHeader(lines[span.Start-1 : min(span.End, len(lines))])
		var bases []string
		for _, raw := range pyClassHeaderBases(header) {
			base, _, _ := strings.Cut(raw, "[")
			if !strings.Contains(base, "=") {
				bases = append(bases, strings.TrimSpace(base))
			}
		}
		out[span.Name] = bases
	}
	return out
}

// pyClassHeader joins a class's lines up to the colon that ends its header.
func pyClassHeader(body []string) string {
	end, col, ok := pySuiteHeaderColon(body, 0, len(body))
	if !ok {
		return ""
	}
	return strings.Join(body[:end], " ") + " " + body[end][:col]
}

// pyCollected reports whether a runner collects the class: pytest one named
// Test..., and both pytest and unittest one that descends from TestCase.
func pyCollected(class string, bases map[string][]string) bool {
	name := class[strings.LastIndexByte(class, '.')+1:]
	return strings.HasPrefix(name, "Test") || pyMayBeTestCase(class, bases, map[string]bool{})
}

// pyMayBeTestCase follows the bases declared in the file. A base from
// another module may descend from TestCase, so it counts.
func pyMayBeTestCase(class string, bases map[string][]string, seen map[string]bool) bool {
	own, inFile := bases[class]
	if !inFile {
		return class != "object"
	}
	if seen[class] {
		return false
	}
	seen[class] = true
	return slices.ContainsFunc(own, func(base string) bool {
		return pyMayBeTestCase(pyResolveBase(class, base, bases), bases, seen)
	})
}

// pyResolveBase looks in the class body that holds the class, then in the
// module. Python does not search the class bodies further out.
func pyResolveBase(class, base string, bases map[string][]string) string {
	name := class[:strings.LastIndexByte(class, '.')+1] + base
	if _, ok := bases[name]; ok && name != class {
		return name
	}
	return base
}

var rePySkip = regexp.MustCompile(`^@(?:pytest\.mark\.|unittest\.)?skip\s*(?:\(|$)`)

// pySkipDecorated reports an unconditional skip among the decorators above
// the declaration at the 1-based line start. skipif and skipIf run sometimes.
// lines has its strings and comments blanked, so a bracket in one does not
// count. A decorator may span lines: reading upward, a line belongs to the
// one above it until the brackets it closes are opened.
func pySkipDecorated(lines []string, start int) bool {
	open := 0
	for i := min(start-2, len(lines)-1); i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		open += strings.Count(line, ")") + strings.Count(line, "]") + strings.Count(line, "}")
		open -= strings.Count(line, "(") + strings.Count(line, "[") + strings.Count(line, "{")
		if open > 0 || line == "" {
			continue
		}
		if open < 0 || !strings.HasPrefix(line, "@") {
			return false
		}
		if rePySkip.MatchString(line) {
			return true
		}
	}
	return false
}

var (
	jsTestCallers  = []string{"it", "test", "describe", "suite", "fit", "fdescribe", "xit", "xtest", "xdescribe"}
	jsTestGroups   = []string{"describe", "suite", "fdescribe", "xdescribe"}
	jsTestSkips    = []string{"skip", "todo", "fixme"}
	jsTestArgument = []string{"each", "for", "skipIf", "runIf"}
)

type jsTestCall struct {
	title      string
	open, end  int
	group, off bool
}

// TestNames lists the titles a JavaScript or TypeScript test file passes to
// it, test, describe and suite. It leaves out a call spelled skip, todo,
// fixme or with a leading x, every test inside such a group, and a title
// that is not one plain string.
func (jsAdapter) TestNames(_ string, src []byte) []string {
	calls := jsTestCalls(blankCStyleComments(src, jsCommentOpts), blankCStyleStructure(src, jsCommentOpts))
	off := make([]bool, len(calls))
	paths := make([][]string, len(calls))
	for n, call := range calls {
		off[n], paths[n] = jsTestPath(calls[:n], call)
	}
	var out []string
	for n, call := range calls {
		if off[n] || (call.group && !jsGroupRunsATest(calls, off, n)) {
			continue
		}
		out = append(out, strings.Join(paths[n], "::"))
	}
	return out
}

// jsTestCalls finds the test calls in source order. shape is text with its
// strings and comments blanked, so a name inside one is never a call.
func jsTestCalls(text, shape []byte) []jsTestCall {
	var calls []jsTestCall
	for i := 0; i < len(shape); i++ {
		if !isJSIdentByte(shape[i]) || (i > 0 && isJSIdentByte(shape[i-1])) {
			continue
		}
		end := i
		for end < len(shape) && isJSIdentByte(shape[end]) {
			end++
		}
		if call, ok := jsTestCallAt(text, shape, i, end); ok {
			calls = append(calls, call)
		}
		i = end - 1
	}
	return calls
}

// jsTestPath names call by the groups before it that hold it, outermost
// first, and reports whether it or one of them is switched off.
func jsTestPath(before []jsTestCall, call jsTestCall) (off bool, path []string) {
	off = call.off || call.title == ""
	for _, outer := range before {
		if !outer.group || call.open >= outer.end {
			continue
		}
		off = off || outer.off
		if outer.title != "" {
			path = append(path, outer.title)
		}
	}
	return off, append(path, call.title)
}

// jsGroupRunsATest reports whether the group at n holds a test that runs.
func jsGroupRunsATest(calls []jsTestCall, off []bool, n int) bool {
	for i := n + 1; i < len(calls) && calls[i].open < calls[n].end; i++ {
		if !calls[i].group && !off[i] {
			return true
		}
	}
	return false
}

func jsTestCallAt(text, shape []byte, start, end int) (jsTestCall, bool) {
	word := string(shape[start:end])
	if !slices.Contains(jsTestCallers, word) || jsIsMemberOrDecl(shape, start) {
		return jsTestCall{}, false
	}
	call := jsTestCall{group: slices.Contains(jsTestGroups, word), off: word[0] == 'x'}
	i, takesArgs, ok := jsTestModifiers(shape, end, &call)
	if takesArgs && i < len(shape) && shape[i] == '<' {
		end, balanced := scanBalancedAngle(shape, i)
		if !balanced {
			return jsTestCall{}, false
		}
		i = skipJSSpace(shape, end)
	}
	for ok && i < len(shape) && shape[i] == '(' {
		closing := matchJSParen(shape, i)
		// each(rows) and for(rows) take the rows first and the title in a second call.
		if next := skipJSSpace(shape, closing); takesArgs && next < len(shape) && shape[next] == '(' {
			i, takesArgs = next, false
			continue
		}
		call.open, call.end = i, closing
		call.title = jsTitleAt(text, shape, skipJSSpace(text, i+1))
		return call, true
	}
	return jsTestCall{}, false
}

// jsTestModifiers reads the names chained after a test call, as in
// it.skip.each. It returns where they end and whether the last one takes
// arguments of its own.
func jsTestModifiers(shape []byte, i int, call *jsTestCall) (end int, takesArgs, ok bool) {
	for {
		i = skipJSSpace(shape, i)
		if i >= len(shape) || shape[i] != '.' {
			return i, takesArgs, true
		}
		start := skipJSSpace(shape, i+1)
		i = start
		for i < len(shape) && isJSIdentByte(shape[i]) {
			i++
		}
		mod := string(shape[start:i])
		if mod == "" {
			return i, false, false
		}
		call.off = call.off || slices.Contains(jsTestSkips, mod)
		call.group = call.group || mod == "describe"
		takesArgs = slices.Contains(jsTestArgument, mod)
	}
}

// jsIsMemberOrDecl reports a name that is a property, as in re.test(s), or
// that a declaration introduces.
func jsIsMemberOrDecl(shape []byte, start int) bool {
	i := start - 1
	for i >= 0 && (shape[i] == ' ' || shape[i] == '\t' || shape[i] == '\n' || shape[i] == '\r') {
		i--
	}
	if i < 0 {
		return false
	}
	if shape[i] == '.' {
		return true
	}
	j := i + 1
	for i >= 0 && isJSIdentByte(shape[i]) {
		i--
	}
	switch string(shape[i+1 : j]) {
	case "function", "const", "let", "var", "class", "async", "get", "set", "static":
		return true
	}
	return false
}

func skipJSSpace(src []byte, i int) int {
	for i < len(src) && (src[i] == ' ' || src[i] == '\t' || src[i] == '\n' || src[i] == '\r') {
		i++
	}
	return i
}

// matchJSParen returns the offset after the parenthesis that closes the one
// at open, in text whose strings and comments are blanked.
func matchJSParen(shape []byte, open int) int {
	depth := 0
	for i := open; i < len(shape); i++ {
		switch shape[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return len(shape)
}

// jsTitleAt reads the title at i: one string literal that is the whole
// argument. It returns "" for anything else, such as two strings joined.
func jsTitleAt(text, shape []byte, i int) string {
	title, end := jsStringAt(text, i)
	if next := skipJSSpace(shape, end); next >= len(shape) || (shape[next] != ',' && shape[next] != ')') {
		return ""
	}
	return title
}

// jsStringAt reads the string literal that starts at i and returns the
// offset after it. It returns "" for anything else, and for a template
// that takes a value.
func jsStringAt(text []byte, i int) (string, int) {
	if i >= len(text) || (text[i] != '\'' && text[i] != '"' && text[i] != '`') {
		return "", i
	}
	quote := text[i]
	var b strings.Builder
	for i++; i < len(text); i++ {
		switch c := text[i]; {
		case c == '\\' && i+1 < len(text):
			i++
			b.WriteByte(text[i])
		case c == quote:
			return b.String(), i + 1
		case c == '\n' && quote != '`':
			return "", i
		case c == '$' && quote == '`' && i+1 < len(text) && text[i+1] == '{':
			return "", i
		default:
			b.WriteByte(c)
		}
	}
	return "", len(text)
}
