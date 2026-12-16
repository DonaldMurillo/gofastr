package textsafe

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestRecoveredStripsControlBytes(t *testing.T) {
	got := Recovered("bad \x1b]0;pwned\x07 ‮  end")
	for _, r := range got {
		if IsUnsafe(r) {
			t.Fatalf("Recovered left %U in %q", r, got)
		}
	}
	if !strings.HasPrefix(got, "bad ") || !strings.HasSuffix(got, " end") {
		t.Fatalf("Recovered mangled the visible text: %q", got)
	}
}

func TestRecoveredTruncates(t *testing.T) {
	got := Recovered(strings.Repeat("é", maxRecoveredLen))
	if len(got) > maxRecoveredLen {
		t.Fatalf("Recovered did not truncate: %d bytes", len(got))
	}
	if !strings.HasSuffix(got, truncateMarker) {
		t.Fatalf("Recovered lost the truncation marker: %q", got[len(got)-20:])
	}
	if !strings.HasPrefix(got, "éé") {
		t.Fatalf("Recovered cut inside a rune: %q", got[:8])
	}
}

func TestRecoveredRendersErrors(t *testing.T) {
	if got := Recovered(errString("boom")); got != "boom" {
		t.Fatalf("Recovered(error) = %q, want boom", got)
	}
}

func TestRecoveredHandlesCyclicAndDeepValues(t *testing.T) {
	m := map[string]any{}
	m["self"] = m
	if got := Recovered(m); got != "<map[string]interface {}>" {
		t.Fatalf("Recovered(cyclic map) = %q, want type fallback", got)
	}
	s := make([]any, 1)
	s[0] = s
	if got := Recovered(s); got != "<[]interface {}>" {
		t.Fatalf("Recovered(cyclic slice) = %q, want type fallback", got)
	}
	type node struct{ next *node }
	n := &node{}
	n.next = n
	if got := Recovered(n); got != "<*textsafe.node>" {
		t.Fatalf("Recovered(cyclic ptr) = %q, want type fallback", got)
	}
	// Acyclic value exceeding maxRecoveredDepth falls back to type name.
	var deep *node
	for range maxRecoveredDepth + 2 {
		deep = &node{next: deep}
	}
	if got := Recovered(deep); got != "<*textsafe.node>" {
		t.Fatalf("Recovered(deep acyclic ptr) = %q, want type fallback", got)
	}
	// Cyclic fmt.Stringer falls back without calling String().
	cs := &cyclicStringer{}
	cs.self = cs
	if got := Recovered(cs); got != "<*textsafe.cyclicStringer>" {
		t.Fatalf("Recovered(cyclic Stringer) = %q, want type fallback", got)
	}
	// Panicking fmt.Stringer (including nested panic) never escapes Recovered.
	if got := Recovered(nestedPanicStringer{}); got == "" {
		t.Fatalf("Recovered(panicking Stringer) returned empty string")
	}
	// Non-cyclic map/struct still formats normally.
	if got := Recovered(map[string]int{"a": 1}); got != "map[a:1]" {
		t.Fatalf("Recovered(plain map) = %q, want map[a:1]", got)
	}
	if got := Recovered([1]int{7}); got != "[7]" {
		t.Fatalf("Recovered(array) = %q, want [7]", got)
	}
	if got := Recovered(nil); got != "<nil>" {
		t.Fatalf("Recovered(nil) = %q, want <nil>", got)
	}
}

type cyclicStringer struct{ self *cyclicStringer }

func (c *cyclicStringer) String() string { return fmt.Sprint(c.self) }

// cyclicStateErr formats a map that holds itself, so calling Error()
// overflows the stack.
type cyclicStateErr struct{ m map[string]any }

func (e *cyclicStateErr) Error() string { return "bad state: " + fmt.Sprint(e.m) }

// layerErr wraps without formatting at construction, unlike fmt.Errorf.
type layerErr struct{ err error }

func (e *layerErr) Error() string { return "layer: " + e.err.Error() }

func (e *layerErr) Unwrap() error { return e.err }

type nestedPanicStringer struct{}

func (nestedPanicStringer) String() string { panic(nestedPanicStringer{}) }

type errString string

func (e errString) Error() string { return string(e) }

// An error or Stringer renders through its own method, however deep its fields
// go: the depth walk is for plain composites, which fmt formats field by field.
func TestRecoveredKeepsMessageOfDeepErrors(t *testing.T) {
	err := errors.New("root cause")
	want := "root cause"
	for i := range 5 {
		err = fmt.Errorf("layer %d: %w", i, err)
		want = fmt.Sprintf("layer %d: %s", i, want)
	}
	if got := Recovered(err); got != want {
		t.Fatalf("Recovered(5-deep wrapped error) = %q, want %q", got, want)
	}

	client := &http.Client{Timeout: 2 * time.Second}
	resp, getErr := client.Get("http://127.0.0.1:1/x")
	if getErr == nil {
		resp.Body.Close()
		t.Skip("something is listening on 127.0.0.1:1")
	}
	var ue *url.Error
	if !errors.As(getErr, &ue) {
		t.Fatalf("Get returned %T, want *url.Error", getErr)
	}
	if got := Recovered(getErr); got != getErr.Error() {
		t.Fatalf("Recovered(*url.Error) = %q, want %q", got, getErr.Error())
	}
}

// An error whose Error() formats cyclic data falls back without calling
// Error(), at the top of the chain and below the depth plain values stop at.
func TestRecoveredDoesNotCallErrorOnCyclicData(t *testing.T) {
	m := map[string]any{}
	m["self"] = m
	e := &cyclicStateErr{m: m}
	if got := Recovered(e); got != "<*textsafe.cyclicStateErr>" {
		t.Fatalf("Recovered(error over cyclic data) = %q, want type fallback", got)
	}
	var wrapped error = e
	for range 5 {
		wrapped = &layerErr{err: wrapped}
	}
	if got := Recovered(wrapped); got != "<*textsafe.layerErr>" {
		t.Fatalf("Recovered(wrapped error over cyclic data) = %q, want type fallback", got)
	}
}

// sharedErr reaches the same next node through two fields: acyclic, but a
// walk that forgets visited nodes between branches doubles its work on every
// level.
type sharedErr struct{ a, b *sharedErr }

func (*sharedErr) Error() string { return "boom" }

// The walk is bounded by a shared budget, not only by depth, so a value of
// shared subtrees falls back promptly instead of walking 2^depth paths.
func TestRecoveredBoundsWorkOnSharedSubtrees(t *testing.T) {
	var n *sharedErr
	for range 28 {
		n = &sharedErr{a: n, b: n}
	}
	start := time.Now()
	got := Recovered(n)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Recovered(shared subtrees) took %v", elapsed)
	}
	if got != "<*textsafe.sharedErr>" {
		t.Fatalf("Recovered(shared subtrees) = %q, want type fallback", got)
	}
	// Scalar elements cost nothing: a long slice of them still prints.
	if got := Recovered(make([]int, 2*maxRecoveredNodes)); !strings.HasPrefix(got, "[0 0 ") {
		t.Fatalf("Recovered(long []int) = %q, want the formatted slice", got[:min(len(got), 40)])
	}
}
