package render

import (
	"slices"
	"strconv"
	"sync"
)

const maxPooledBufCap = 256 << 10

var bufPool = sync.Pool{
	New: func() any { return &Buf{b: make([]byte, 0, 8<<10)} },
}

// Buf is a pooled top-down HTML byte buffer used by [Node] and streaming
// components to write a full document with zero intermediate subtree copies.
type Buf struct {
	b []byte
}

// AcquireBuf borrows a pooled Buf with at least hint bytes of capacity.
func AcquireBuf(hint int) *Buf {
	w := bufPool.Get().(*Buf)
	w.b = w.b[:0]
	if hint > cap(w.b) {
		w.b = make([]byte, 0, hint)
	}
	return w
}

// ReleaseBuf returns w to the pool unless its backing slice grew past the cap.
func ReleaseBuf(w *Buf) {
	if w == nil || cap(w.b) > maxPooledBufCap {
		return
	}
	w.b = w.b[:0]
	bufPool.Put(w)
}

// Len returns the number of bytes written so far.
func (w *Buf) Len() int { return len(w.b) }

// Bytes returns the underlying written bytes for read-only inspection prior to
// [ReleaseBuf]; callers must not retain the slice past release or mutation.
func (w *Buf) Bytes() []byte { return w.b }

// Truncate discards bytes written past n, used to roll back partial output on panic.
func (w *Buf) Truncate(n int) {
	if n >= 0 && n <= len(w.b) {
		w.b = w.b[:n]
	}
}

// WriteString appends raw trusted bytes to w.
func (w *Buf) WriteString(s string) { w.b = append(w.b, s...) }

// WriteBytes appends raw trusted bytes to w without copying to a string.
func (w *Buf) WriteBytes(p []byte) { w.b = append(w.b, p...) }

// PutByte appends a single byte to w.
func (w *Buf) PutByte(c byte) { w.b = append(w.b, c) }

// WriteHTML appends a trusted HTML fragment to w.
func (w *Buf) WriteHTML(h HTML) { w.b = append(w.b, h...) }

// WriteInt appends the base-10 representation of n with zero allocations.
func (w *Buf) WriteInt(n int) { w.b = strconv.AppendInt(w.b, int64(n), 10) }

// WriteEscaped appends s with &, <, >, " and ' HTML-escaped.
func (w *Buf) WriteEscaped(s string) {
	w.b = appendEscaped(w.b, s)
}

// WriteAttr appends ` key="escaped(value)"` when key passes [SafeAttrName].
func (w *Buf) WriteAttr(key, value string) {
	if !SafeAttrName(key) {
		return
	}
	w.b = append(w.b, ' ')
	w.b = append(w.b, key...)
	w.b = append(w.b, '=', '"')
	w.b = appendEscaped(w.b, value)
	w.b = append(w.b, '"')
}

// WriteAttrs writes attrs in sorted key order, dropping unsafe keys with no dangling space.
func (w *Buf) WriteAttrs(attrs map[string]string) {
	n := len(attrs)
	if n == 0 {
		return
	}
	if n == 1 {
		for k, v := range attrs {
			w.WriteAttr(k, v)
		}
		return
	}
	var stack [16]string
	var keys []string
	if n <= len(stack) {
		keys = stack[:0]
	} else {
		keys = make([]string, 0, n)
	}
	for k := range attrs {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		w.WriteAttr(k, attrs[k])
	}
}

// HTML copies the accumulated bytes into an immutable HTML fragment.
func (w *Buf) HTML() HTML { return HTML(string(w.b)) }

// Node is a lazy HTML tree element that streams its markup top-down into a [Buf].
// [HTML] implements Node, so existing HTML fragments compose directly inside Node trees.
type Node interface {
	RenderTo(w *Buf)
}

// RenderTo writes h directly into w, making [HTML] a valid [Node].
func (h HTML) RenderTo(w *Buf) { w.WriteHTML(h) }

// Render materializes any [Node] into an [HTML] string using a single pooled [Buf].
func Render(n Node) HTML {
	if n == nil {
		return ""
	}
	if h, ok := n.(HTML); ok {
		return h
	}
	w := AcquireBuf(256)
	n.RenderTo(w)
	out := w.HTML()
	ReleaseBuf(w)
	return out
}

type textNode string

func (t textNode) RenderTo(w *Buf) { w.WriteEscaped(string(t)) }

// TextNode returns a [Node] that writes s HTML-escaped directly into the output buffer.
func TextNode(s string) Node { return textNode(s) }

type intNode int

func (n intNode) RenderTo(w *Buf) { w.WriteInt(int(n)) }

// IntNode returns a [Node] that writes n in base 10 with zero string allocations.
func IntNode(n int) Node { return intNode(n) }

// Func adapts a streaming writer callback into a [Node] for extreme-speed hot paths.
type Func func(w *Buf)

// RenderTo invokes f when non-nil.
func (f Func) RenderTo(w *Buf) {
	if f != nil {
		f(w)
	}
}

type groupNode []Node

func (g groupNode) RenderTo(w *Buf) {
	for _, child := range g {
		if child != nil {
			child.RenderTo(w)
		}
	}
}

// Group returns a [Node] that renders children sequentially.
func Group(children ...Node) Node { return groupNode(children) }

type elNode struct {
	tag      string
	attrs    map[string]string
	children []Node
}

func (e elNode) RenderTo(w *Buf) {
	safeName := safeTagName(e.tag)
	w.PutByte('<')
	w.WriteString(safeName)
	w.WriteAttrs(e.attrs)
	w.PutByte('>')
	for _, child := range e.children {
		if child != nil {
			child.RenderTo(w)
		}
	}
	w.WriteString("</")
	w.WriteString(safeName)
	w.PutByte('>')
}

// SafeTagName validates an HTML element tag name with the same rule as [Tag]
// and [El], returning "span" when name is empty or contains unsafe characters.
func SafeTagName(name string) string {
	return safeTagName(name)
}

// El returns a lazy [Node] for <name attrs>children</name>, validating tag and attribute names like [Tag].
func El(name string, attrs map[string]string, children ...Node) Node {
	return elNode{tag: name, attrs: attrs, children: children}
}

type voidElNode struct {
	tag   string
	attrs map[string]string
}

func (e voidElNode) RenderTo(w *Buf) {
	safeName := safeTagName(e.tag)
	w.PutByte('<')
	w.WriteString(safeName)
	w.WriteAttrs(e.attrs)
	w.PutByte('>')
}

// VoidEl returns a lazy [Node] for a void element, validating tag and attribute names like [VoidTag].
func VoidEl(name string, attrs map[string]string) Node {
	return voidElNode{tag: name, attrs: attrs}
}

// IfNode returns n when cond is true, otherwise nil.
func IfNode(cond bool, n Node) Node {
	if cond {
		return n
	}
	return nil
}

// WhenNode returns fn() when cond is true, otherwise nil, calling fn only when cond is true.
func WhenNode(cond bool, fn func() Node) Node {
	if cond {
		return fn()
	}
	return nil
}
