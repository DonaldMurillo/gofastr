package lazyre

import (
	"regexp"
	"sync"
)

type Regexp struct {
	expr string
	once sync.Once
	re   *regexp.Regexp
}

func Must(expr string) *Regexp {
	return &Regexp{expr: expr}
}

func (r *Regexp) compile() *regexp.Regexp {
	r.once.Do(func() {
		r.re = regexp.MustCompile(r.expr)
	})
	return r.re
}

func (r *Regexp) MatchString(s string) bool {
	return r.compile().MatchString(s)
}

func (r *Regexp) FindStringSubmatch(s string) []string {
	return r.compile().FindStringSubmatch(s)
}

func (r *Regexp) FindAllStringSubmatch(s string, n int) [][]string {
	return r.compile().FindAllStringSubmatch(s, n)
}
