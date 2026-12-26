package a

import (
	"fmt"
	"net/url"
	"strings"
)

// helper shape: patternWith encodes carry internally and returns it
// joined with its tail argument.
func patternWith(carry url.Values, tail string) string {
	enc := carry.Encode()
	if enc == "" {
		return "?" + tail
	}
	return "?" + enc + "&" + tail
}

// helper taint reaching a sink through a local variable.
func sinkViaHelper(v url.Values, key string) string {
	pattern := patternWith(v, "sort=%s&dir=%s")
	return fmt.Sprintf(pattern, key, "asc") // want `fmtformat: URL-encoded value in the fmt.Sprintf format string`
}

func sinkDirect(v url.Values) string {
	return fmt.Sprintf(v.Encode(), 1) // want `fmtformat: URL-encoded value in the fmt.Sprintf format string`
}

func sinkViaConcat(v url.Values) string {
	href := "?" + v.Encode() + "&p=%d"
	return fmt.Sprintf(href, 2) // want `fmtformat: URL-encoded value in the fmt.Sprintf format string`
}

func sinkQueryEscape(q string) string {
	p := "q=" + url.QueryEscape(q) + "&x=%s"
	return fmt.Sprintf(p, "y") // want `fmtformat: URL-encoded value in the fmt.Sprintf format string`
}

func sinkBuilder(q string) string {
	var carry strings.Builder
	carry.WriteString(url.QueryEscape(q))
	return fmt.Sprintf("?"+carry.String()+"&p=%d", 2) // want `fmtformat: URL-encoded value in the fmt.Sprintf format string`
}

// builder called with verb literals, no fmt sink: quiet.
func buildOnly(v url.Values) string {
	return patternWith(v, "p=%d")
}

type cfg struct{ Href string }

// handed-onward pattern with no fmt sink: quiet (consumer may use strings.Replace).
func buildField(q string) cfg {
	var carry strings.Builder
	carry.WriteString(url.QueryEscape(q))
	return cfg{Href: "?" + carry.String() + "&p=%d"}
}

// local var declaration carries taint into fmt sink.
func sinkViaVar(q string) string {
	var s = url.QueryEscape(q)
	return fmt.Sprintf(s, 1) // want `fmtformat: URL-encoded value in the fmt.Sprintf format string`
}

// chained helper wrappers propagate taint across multiple hops.
func wrapInner(q string) string { return url.QueryEscape(q) }
func wrapOuter(q string) string { return wrapInner(q) }

func sinkChainedHelper(q string) string {
	return fmt.Sprintf(wrapOuter(q), 1) // want `fmtformat: URL-encoded value in the fmt.Sprintf format string`
}

// method-name collision must not taint an unrelated package func or local func var.
type helperOwner struct{}

func (helperOwner) collide(q string) string { return url.QueryEscape(q) }

func collide() string { return "plain %s" }

func methodNameCollisionSafe() string {
	patternWith := func() string { return "local %s" }
	_ = fmt.Sprintf(patternWith(), "ok")
	return fmt.Sprintf(collide(), "ok")
}

func methodCallTainted(h helperOwner, q string) string {
	return fmt.Sprintf(h.collide(q), 1) // want `fmtformat: URL-encoded value in the fmt.Sprintf format string`
}

// helper that assigns WriteString's return values still taints its builder.
func builderAssignedHelper(q string) string {
	var b strings.Builder
	_, _ = b.WriteString(url.QueryEscape(q))
	return b.String()
}

func sinkBuilderAssignedHelper(q string) string {
	return fmt.Sprintf(builderAssignedHelper(q), 1) // want `fmtformat: URL-encoded value in the fmt.Sprintf format string`
}

// method on an instantiated generic type matches its declared *types.Func origin.
type genBox[T any] struct{}

func (genBox[T]) encode(q string) string { return url.QueryEscape(q) }

func sinkGenericMethod(b genBox[int], q string) string {
	return fmt.Sprintf(b.encode(q), 1) // want `fmtformat: URL-encoded value in the fmt.Sprintf format string`
}
