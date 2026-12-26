package main

import (
	"regexp"
	"sync"
)

type lazyRegexp struct {
	expr string
	once sync.Once
	re   *regexp.Regexp
}

func (p *lazyRegexp) get() *regexp.Regexp {
	p.once.Do(func() {
		p.re = regexp.MustCompile(p.expr)
	})
	return p.re
}

func (p *lazyRegexp) MatchString(s string) bool { return p.get().MatchString(s) }
func (p *lazyRegexp) FindStringSubmatch(s string) []string {
	return p.get().FindStringSubmatch(s)
}
func (p *lazyRegexp) FindAllString(s string, n int) []string {
	return p.get().FindAllString(s, n)
}
func (p *lazyRegexp) FindAllStringSubmatch(s string, n int) [][]string {
	return p.get().FindAllStringSubmatch(s, n)
}
func (p *lazyRegexp) ReplaceAllString(src, repl string) string {
	return p.get().ReplaceAllString(src, repl)
}
func (p *lazyRegexp) ReplaceAllStringFunc(src string, repl func(string) string) string {
	return p.get().ReplaceAllStringFunc(src, repl)
}
func (p *lazyRegexp) ReplaceAllFunc(src []byte, repl func([]byte) []byte) []byte {
	return p.get().ReplaceAllFunc(src, repl)
}
func (p *lazyRegexp) FindSubmatch(b []byte) [][]byte {
	return p.get().FindSubmatch(b)
}
