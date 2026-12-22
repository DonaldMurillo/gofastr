package main

import (
	"path"
	"strings"
)

// command is one simple shell command: its words with quotes removed and
// variables left as written.
type command []string

// parseShell splits a script into its simple commands, including those in
// $(...), backquotes, sh -c strings and here-documents fed to a shell. It
// is no full shell parser: it only has to keep quoted text and
// here-document bodies apart from commands.
func parseShell(src string) []command {
	p := &parser{src: src}
	p.run()
	return p.out
}

type heredoc struct {
	end   string
	owner int // index of the command it feeds
}

type parser struct {
	src    string
	pos    int
	out    []command
	words  command
	word   strings.Builder
	inWord bool
	docs   []heredoc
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
	p.out = append(p.out, p.words)
	if p.words.shell() {
		for _, w := range p.words {
			if strings.ContainsAny(w, " \t\n") {
				p.out = append(p.out, parseShell(w)...)
			}
		}
	}
	p.words = nil
}

// shell reports whether the command hands its text to another shell.
func (c command) shell() bool {
	for _, w := range c {
		switch path.Base(w) {
		case "sh", "bash", "zsh", "dash", "eval":
			return true
		}
	}
	return false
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
			p.double()
		case c == '`' || strings.HasPrefix(p.src[p.pos:], "$("):
			p.substitution()
		case c == '#' && !p.inWord:
			if i := strings.IndexByte(p.src[p.pos:], '\n'); i >= 0 {
				p.pos += i
			} else {
				p.pos = len(p.src)
			}
		case strings.HasPrefix(p.src[p.pos:], "<<<"):
			p.endWord()
			p.pos += 3
		case strings.HasPrefix(p.src[p.pos:], "<<"):
			p.startDoc()
		case c == '\n':
			p.endCommand()
			p.pos++
			p.readDocs()
		case strings.IndexByte(";&|()", c) >= 0:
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

// until returns the text between the quote at pos and the next one.
func (p *parser) until(quote string) string {
	p.pos++
	text, _, found := strings.Cut(p.src[p.pos:], quote)
	p.pos += len(text)
	if found {
		p.pos++
	}
	return text
}

func (p *parser) double() {
	p.inWord = true
	for p.pos++; p.pos < len(p.src); {
		c := p.src[p.pos]
		switch {
		case c == '"':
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

// substitution reads $(...) or `...`, parses what is inside as commands of
// its own and leaves "$()" in the word.
func (p *parser) substitution() {
	p.add("$()")
	if p.src[p.pos] == '`' {
		p.out = append(p.out, parseShell(p.until("`"))...)
		return
	}
	p.pos += 2
	start, depth := p.pos, 1
	for p.pos < len(p.src) {
		switch p.src[p.pos] {
		case '\'':
			p.until("'")
			continue
		case '\\':
			p.pos++
		case '(':
			depth++
		case ')':
			depth--
		}
		if depth == 0 {
			break
		}
		p.pos++
	}
	end := min(p.pos, len(p.src))
	p.out = append(p.out, parseShell(p.src[start:end])...)
	p.pos = min(end+1, len(p.src))
}

func (p *parser) startDoc() {
	p.endWord()
	p.pos += 2
	rest := strings.TrimLeft(strings.TrimPrefix(p.src[p.pos:], "-"), " \t")
	end := rest
	if i := strings.IndexAny(rest, " \t\n;&|)<>"); i >= 0 {
		end = rest[:i]
	}
	p.pos = len(p.src) - len(rest) + len(end)
	p.docs = append(p.docs, heredoc{strings.Trim(end, `'"\`), len(p.out)})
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
			if strings.TrimLeft(strings.TrimRight(line, "\r"), "\t") == d.end {
				break
			}
			body.WriteString(line + "\n")
		}
		if d.owner < len(p.out) && p.out[d.owner].shell() {
			p.out = append(p.out, parseShell(body.String())...)
		}
	}
	p.docs = nil
}
