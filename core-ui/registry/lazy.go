package registry

import (
	"sync"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// RegisterBuiltinsOnce runs fn inside [RegisterBuiltins] the first time it is called with once.
func RegisterBuiltinsOnce(once *sync.Once, fn func()) {
	once.Do(func() { RegisterBuiltins(fn) })
}

// LazyStyle is a kit stylesheet that registers itself the first time it is used. Declare it as
// a package variable. Like [RegisterBuiltins] it is for the kit only; an app calls [RegisterStyle].
type LazyStyle struct {
	Name string
	CSS  func(style.Theme) string
	Load LoadMode

	once  sync.Once
	style *Style
}

// Register registers the stylesheet on the first call and returns its handle on every call.
func (s *LazyStyle) Register() *Style {
	RegisterBuiltinsOnce(&s.once, func() {
		s.style = RegisterStyle(s.Name, s.CSS, WithLoad(s.Load))
	})
	return s.style
}

// Entry registers the stylesheet if needed and returns its catalog entry.
func (s *LazyStyle) Entry() *Entry { return s.Register().Entry() }

// WrapHTML registers the stylesheet if needed and marks h's outermost tag, as [Style.WrapHTML].
func (s *LazyStyle) WrapHTML(h render.HTML) render.HTML { return s.Register().WrapHTML(h) }
