package ui

import (
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
)

// CSS comes before Name in both: the kit catalog test takes "LazyStyle{Name:" as the declaration of a sheet.
func registerStaticStyle(name, css string) registry.LazyStyle {
	return registry.LazyStyle{CSS: func(style.Theme) string { return css }, Name: name}
}

func registerStaticCSS(name, file string) registry.LazyStyle {
	return registry.LazyStyle{CSS: func(style.Theme) string { return staticCSS(file) }, Name: name}
}
