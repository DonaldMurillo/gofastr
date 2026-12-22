package main

import (
	"path"
	"slices"
	"strings"
)

// command is the words of one command, unquoted, variables left as written.
type command []string

// open and end mark where a subshell starts and stops.
const (
	open = "\x00("
	end  = "\x00)"
)

// parseShell splits a script into its simple commands, including those in
// $(...), backquotes, sh -c strings and here-documents fed to a shell.
func parseShell(src string) []command {
	p := &parser{src: src}
	p.run()
	return p.out
}

type heredoc struct {
	stop  string
	plain bool // unquoted, so substitutions in the body run
	owner int  // index of the command it feeds, or -1 until that ends
}

type parser struct {
	src    string
	pos    int
	out    []command
	words  command
	word   strings.Builder
	inWord bool
	docs   []heredoc
	depth  int  // open brackets
	nested bool // stop at the bracket that closes a substitution
}

func (p *parser) endWord() {
	if p.inWord {
		p.words = append(p.words, p.word.String())
	}
	p.word.Reset()
	p.inWord = false
}

func (p *parser) endCommand() {
	p.endWord()
	if len(p.words) == 0 {
		return
	}
	for i := range p.docs {
		if p.docs[i].owner < 0 {
			p.docs[i].owner = len(p.out)
		}
	}
	p.out = append(p.out, p.words)
	p.out = append(p.out, p.words.inner()...)
	p.words = nil
}

// inner is the script the command hands to a shell in its arguments.
func (c command) inner() []command {
	at := c.shell()
	if at < 0 {
		return nil
	}
	vars := command{"export"}
	for _, w := range c[:at] {
		if assignment.MatchString(w) {
			vars = append(vars, w)
		}
	}
	inner := []command{vars}
	for _, w := range c {
		if strings.ContainsAny(w, " \t\n") {
			inner = append(inner, parseShell(w)...)
		}
	}
	if c[at] == "eval" {
		return inner[1:]
	}
	return scoped(inner)
}

// scoped keeps what a child shell does to its directory and variables inside.
func scoped(inner []command) []command {
	return slices.Concat([]command{{open}}, inner, []command{{end}})
}

// shell is the index of the shell the command starts, or -1.
func (c command) shell() int {
	return slices.IndexFunc(c, func(w string) bool {
		return slices.Contains([]string{"sh", "bash", "zsh", "dash", "eval"}, path.Base(w))
	})
}

func (p *parser) add(s string) {
	p.word.WriteString(s)
	p.inWord = true
}

func (p *parser) run() {
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		switch {
		case c == '\\' && p.pos+1 < len(p.src):
			if p.src[p.pos+1] != '\n' {
				p.add(p.src[p.pos+1 : p.pos+2])
			}
			p.pos += 2
		case c == '\'':
			p.add(p.until("'"))
		case c == '"':
			p.inWord = true
			p.pos++
			p.expand(`"`)
		case c == '`' || strings.HasPrefix(p.src[p.pos:], "$("):
			p.substitution()
		case c == '#' && !p.inWord:
			comment, _, _ := strings.Cut(p.src[p.pos:], "\n")
			p.pos += len(comment)
		case strings.HasPrefix(p.src[p.pos:], "<<<"):
			p.endWord()
			p.pos += 3
		case strings.HasPrefix(p.src[p.pos:], "<<"):
			p.startDoc()
		case c == '\n':
			p.endCommand()
			p.pos++
			p.readDocs()
		case c == ')' && p.nested && p.depth == 0:
			p.endCommand()
			return
		case c == '(' || c == ')':
			p.bracket(c)
		case strings.IndexByte(";&|", c) >= 0:
			p.endCommand()
			p.pos++
		case c == ' ' || c == '\t' || c == '\r':
			p.endWord()
			p.pos++
		default:
			p.add(p.src[p.pos : p.pos+1])
			p.pos++
		}
	}
	p.endCommand()
}

func (p *parser) bracket(c byte) {
	p.endCommand()
	p.pos++
	if c == '(' {
		p.depth++
		p.out = append(p.out, command{open})
	} else if p.depth > 0 { // a case pattern closes nothing
		p.depth--
		p.out = append(p.out, command{end})
	}
}

func (p *parser) until(quote string) string {
	p.pos++
	text, _, found := strings.Cut(p.src[p.pos:], quote)
	p.pos += len(text)
	if found {
		p.pos++
	}
	return text
}

// expand reads text up to the quote, or to the end without one, where only
// substitutions run.
func (p *parser) expand(quote string) {
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		switch {
		case string(c) == quote:
			p.pos++
			return
		case c == '\\' && p.pos+1 < len(p.src):
			p.add(p.src[p.pos+1 : p.pos+2])
			p.pos += 2
		case c == '`' || strings.HasPrefix(p.src[p.pos:], "$("):
			p.substitution()
		default:
			p.add(p.src[p.pos : p.pos+1])
			p.pos++
		}
	}
}

// substitution parses $(...) or `...` and leaves "$()" in the word.
func (p *parser) substitution() {
	p.add("$()")
	inner := &parser{src: p.src, pos: p.pos + 2, nested: true}
	if p.src[p.pos] == '`' {
		inner = &parser{src: p.until("`")}
		inner.run()
	} else {
		inner.run()
		p.pos = min(inner.pos+1, len(p.src))
	}
	p.out = append(p.out, scoped(inner.out)...)
}

func (p *parser) startDoc() {
	p.endWord()
	p.pos += 2
	rest := strings.TrimLeft(strings.TrimPrefix(p.src[p.pos:], "-"), " \t")
	p.pos = len(p.src) - len(rest)
	stop, plain := p.delimiter()
	p.docs = append(p.docs, heredoc{stop: stop, plain: plain, owner: -1})
}

// delimiter reads the word that ends a here-document, and whether no part of
// it was quoted.
func (p *parser) delimiter() (word string, plain bool) {
	plain = true
	for p.pos < len(p.src) && strings.IndexByte(" \t\r\n;&|()<>", p.src[p.pos]) < 0 {
		switch c := p.src[p.pos]; c {
		case '\'', '"':
			word, plain = word+p.until(string(c)), false
		case '\\':
			word, plain = word+p.src[p.pos+1:min(p.pos+2, len(p.src))], false
			p.pos = min(p.pos+2, len(p.src))
		default:
			word += p.src[p.pos : p.pos+1]
			p.pos++
		}
	}
	return word, plain
}

func (p *parser) readDocs() {
	for _, d := range p.docs {
		var body strings.Builder
		for p.pos < len(p.src) {
			line, _, found := strings.Cut(p.src[p.pos:], "\n")
			p.pos += len(line)
			if found {
				p.pos++
			}
			if strings.TrimLeft(strings.TrimRight(line, "\r"), "\t") == d.stop {
				break
			}
			body.WriteString(line + "\n")
		}
		// The rest of the line may pipe it into a shell.
		if d.owner >= 0 && slices.ContainsFunc(p.out[d.owner:], func(c command) bool { return c.shell() >= 0 }) {
			p.out = append(p.out, scoped(parseShell(body.String()))...)
		} else if d.plain {
			inner := &parser{src: body.String()}
			inner.expand("")
			p.out = append(p.out, inner.out...)
		}
	}
	p.docs = nil
}
