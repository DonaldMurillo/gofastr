// Package lazyre compiles a package-level regular expression on its first use.
package lazyre

import (
	"regexp"
	"sync"
	"sync/atomic"
)

const compileCacheMax = 1024

var (
	compileCache     sync.Map // string -> *regexp.Regexp
	compileCacheSize atomic.Int64
)

// Compile returns a compiled regular expression, reusing a bounded in-memory
// cache for repeated dynamic patterns (such as schema Field.Pattern checks).
// Invalid expressions are never cached.
func Compile(expr string) (*regexp.Regexp, error) {
	if v, ok := compileCache.Load(expr); ok {
		return v.(*regexp.Regexp), nil
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return nil, err
	}
	if compileCacheSize.Load() < compileCacheMax {
		if actual, loaded := compileCache.LoadOrStore(expr, re); loaded {
			return actual.(*regexp.Regexp), nil
		}
		compileCacheSize.Add(1)
	}
	return re, nil
}

// Pattern is a regular expression compiled once, on its first use. Declare it
// as a package variable with Expr set; an invalid Expr panics on that first use.
type Pattern struct {
	Expr string
	once sync.Once
	re   *regexp.Regexp
}

// Get returns the compiled expression.
func (p *Pattern) Get() *regexp.Regexp {
	p.once.Do(func() {
		p.re = regexp.MustCompile(p.Expr)
	})
	return p.re
}

func (p *Pattern) Match(b []byte) bool                    { return p.Get().Match(b) }
func (p *Pattern) MatchString(s string) bool              { return p.Get().MatchString(s) }
func (p *Pattern) FindString(s string) string             { return p.Get().FindString(s) }
func (p *Pattern) FindStringIndex(s string) []int         { return p.Get().FindStringIndex(s) }
func (p *Pattern) FindStringSubmatch(s string) []string   { return p.Get().FindStringSubmatch(s) }
func (p *Pattern) FindStringSubmatchIndex(s string) []int { return p.Get().FindStringSubmatchIndex(s) }
func (p *Pattern) FindAllString(s string, n int) []string { return p.Get().FindAllString(s, n) }
func (p *Pattern) FindAllStringSubmatch(s string, n int) [][]string {
	return p.Get().FindAllStringSubmatch(s, n)
}
func (p *Pattern) FindAllStringSubmatchIndex(s string, n int) [][]int {
	return p.Get().FindAllStringSubmatchIndex(s, n)
}
func (p *Pattern) FindSubmatch(b []byte) [][]byte { return p.Get().FindSubmatch(b) }
func (p *Pattern) ReplaceAllString(src, repl string) string {
	return p.Get().ReplaceAllString(src, repl)
}
func (p *Pattern) ReplaceAllLiteralString(src, repl string) string {
	return p.Get().ReplaceAllLiteralString(src, repl)
}
func (p *Pattern) ReplaceAllStringFunc(src string, repl func(string) string) string {
	return p.Get().ReplaceAllStringFunc(src, repl)
}
func (p *Pattern) ReplaceAllFunc(src []byte, repl func([]byte) []byte) []byte {
	return p.Get().ReplaceAllFunc(src, repl)
}
func (p *Pattern) Split(s string, n int) []string { return p.Get().Split(s, n) }
