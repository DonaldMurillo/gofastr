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

// multi-return helper tracks taint per return position, not across all slots.
func parts(q string) (string, string) {
	return "q=%s", url.QueryEscape(q)
}

func multiReturnCleanFormatOK(q string) string {
	format, value := parts(q)
	return fmt.Sprintf(format, value)
}

func multiReturnTaintedSlotReported(q string) string {
	_, value := parts(q)
	return fmt.Sprintf(value) // want `fmtformat: URL-encoded value in the fmt.Sprintf format string`
}

func multiReturnVarCleanFormatOK(q string) string {
	var format, value = parts(q)
	return fmt.Sprintf(format, value)
}

func multiReturnVarTaintedSlotReported(q string) string {
	var _, value = parts(q)
	return fmt.Sprintf(value) // want `fmtformat: URL-encoded value in the fmt.Sprintf format string`
}

// unconditional sanitizing reassignment clears taint; conditional reassignment keeps it.
func sanitizedUnconditionallyOK(q string) string {
	enc := url.QueryEscape(q)
	enc = strings.ReplaceAll(enc, "%", "%%")
	return fmt.Sprintf(enc)
}

func sanitizedConditionallyReported(q string, flag bool) string {
	enc := url.QueryEscape(q)
	if flag {
		enc = strings.ReplaceAll(enc, "%", "%%")
	}
	return fmt.Sprintf(enc) // want `fmtformat: URL-encoded value in the fmt.Sprintf format string`
}

func sanitizedHelperUnconditional(q string) string {
	enc := url.QueryEscape(q)
	enc = strings.ReplaceAll(enc, "%", "%%")
	return enc
}

func sanitizedHelperConditional(q string, flag bool) string {
	enc := url.QueryEscape(q)
	if flag {
		enc = strings.ReplaceAll(enc, "%", "%%")
	}
	return enc
}

func sinkViaSanitizedHelpers(q string, flag bool) string {
	_ = fmt.Sprintf(sanitizedHelperUnconditional(q))
	return fmt.Sprintf(sanitizedHelperConditional(q, flag)) // want `fmtformat: URL-encoded value in the fmt.Sprintf format string`
}

// closure writing into captured outer local taints the enclosing helper's return.
func closureAssignHelper(q string) string {
	var out string
	func() {
		out = url.QueryEscape(q)
	}()
	return out
}

// closure returning a tainted value does not taint an outer helper returning clean text.
func closureReturnOnlyHelper(q string) string {
	_ = func() string {
		return url.QueryEscape(q)
	}
	return "plain %s"
}

func sinkViaClosureHelpers(q string) string {
	_ = fmt.Sprintf(closureReturnOnlyHelper(q), "ok")
	return fmt.Sprintf(closureAssignHelper(q), 1) // want `fmtformat: URL-encoded value in the fmt.Sprintf format string`
}

func invokedLiteralHelper(q string) string {
	return func() string {
		p := url.QueryEscape(q)
		return p
	}()
}

func invokedLiteralPair(q string) (int, string) {
	return func() (int, string) {
		return 1, url.QueryEscape(q)
	}()
}

func invokedCleanLiteralHelper(q string) string {
	return func() string {
		_ = func() string { return url.QueryEscape(q) }
		return "plain %s"
	}()
}

func sinkViaInvokedLiterals(q string) string {
	_ = fmt.Sprintf(invokedCleanLiteralHelper(q), "ok")
	_, second := invokedLiteralPair(q)
	_ = fmt.Sprintf(second, 1)                                        // want `fmtformat: URL-encoded value in the fmt.Sprintf format string`
	_ = fmt.Sprintf(func() string { return url.QueryEscape(q) }(), 1) // want `fmtformat: URL-encoded value in the fmt.Sprintf format string`
	return fmt.Sprintf(invokedLiteralHelper(q), 1)                    // want `fmtformat: URL-encoded value in the fmt.Sprintf format string`
}

// A literal nobody can call leaves the enclosing function's variables alone.
func discardedLiteralHelper(q string) (s string) {
	_ = func() { s = url.QueryEscape(q) }
	return
}

func discardedNamedLiteralHelper(q string) (s string) {
	assign := func() { s = url.QueryEscape(q) }
	_ = assign
	var _ = func() { s = url.QueryEscape(q) }
	return
}

func calledNamedLiteralHelper(q string) (s string) {
	assign := func() { s = url.QueryEscape(q) }
	assign()
	return
}

func earlyReturnLiteralHelper(q string, short bool) (s string) {
	func() {
		s = url.QueryEscape(q)
		if short {
			return
		}
		s = "plain %s"
	}()
	return
}

func literalDoesNotClearHelper(q string) string {
	out := url.QueryEscape(q)
	reset := func() { out = "plain %s" }
	if q == "" {
		reset()
	}
	return out
}

func sinkViaLiteralAssignments(q string) {
	_ = fmt.Sprintf(discardedLiteralHelper(q), "ok")
	_ = fmt.Sprintf(discardedNamedLiteralHelper(q), "ok")
	_ = fmt.Sprintf(calledNamedLiteralHelper(q), 1)       // want `fmtformat: URL-encoded value in the fmt.Sprintf format string`
	_ = fmt.Sprintf(earlyReturnLiteralHelper(q, true), 1) // want `fmtformat: URL-encoded value in the fmt.Sprintf format string`
	_ = fmt.Sprintf(literalDoesNotClearHelper(q), 1)      // want `fmtformat: URL-encoded value in the fmt.Sprintf format string`
	_ = func() {
		p := url.QueryEscape(q)
		_ = fmt.Sprintf(p, 1) // want `fmtformat: URL-encoded value in the fmt.Sprintf format string`
	}
}
