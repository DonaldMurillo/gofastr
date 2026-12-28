package lazyre

import (
	"bytes"
	"testing"
)

func TestPattern(t *testing.T) {
	p := Pattern{Expr: `^([a-z]+)-([0-9]+)$`}
	if !p.MatchString("abc-123") || p.MatchString("ABC") {
		t.Fatal("unexpected MatchString result")
	}
	if !p.Match([]byte("xy-9")) {
		t.Fatal("unexpected Match result")
	}
	if got := p.FindString("abc-123"); got != "abc-123" {
		t.Fatalf("FindString = %q", got)
	}
	if m := p.FindStringSubmatch("abc-123"); len(m) != 3 || m[1] != "abc" || m[2] != "123" {
		t.Fatalf("FindStringSubmatch = %v", m)
	}
	if got := p.ReplaceAllString("abc-123", "$2:$1"); got != "123:abc" {
		t.Fatalf("ReplaceAllString = %q", got)
	}
	if got := p.ReplaceAllFunc([]byte("abc-123"), bytes.ToUpper); string(got) != "ABC-123" {
		t.Fatalf("ReplaceAllFunc = %q", got)
	}
	if p.Get() != p.Get() {
		t.Fatal("Get returned different *regexp.Regexp instances")
	}
}
