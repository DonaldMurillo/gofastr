package main

import (
	"path"
	"slices"
	"strings"
)

// command is one simple shell command: its words with quotes removed and
// variables left as written.
type command []string

// open and end stand between commands where a subshell starts and stops: a
// directory change inside one does not outlive it.
const (
	open = "\x00("
	end  = "\x00)"
)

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
	stop  string
	owner int // index of the command it feeds, or -1 until that ends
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
	inner := &parser{src: p.src, pos: p.pos + 2, nested: true}
	if p.src[p.pos] == '`' {
		inner = &parser{src: p.until("`")}
		inner.run()
	} else {
		inner.run()
		p.pos = min(inner.pos+1, len(p.src))
	}
	p.out = append(append(append(p.out, command{open}), inner.out...), command{end})
}

func (p *parser) startDoc() {
	p.endWord()
	p.pos += 2
	rest := strings.TrimLeft(strings.TrimPrefix(p.src[p.pos:], "-"), " \t")
	stop := rest
	if i := strings.IndexAny(rest, " \t\n;&|)<>"); i >= 0 {
		stop = rest[:i]
	}
	p.pos = len(p.src) - len(rest) + len(stop)
	p.docs = append(p.docs, heredoc{strings.Trim(stop, `'"\`), -1})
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
		if d.owner >= 0 && slices.ContainsFunc(p.out[d.owner:], command.shell) {
			p.out = append(p.out, parseShell(body.String())...)
		}
	}
	p.docs = nil
}
