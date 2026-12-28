package ui

import (
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
)

func registerStaticStyle(name, css string, opts ...registry.Option) *registry.Style {
	return registry.RegisterStyle(name, func(_ style.Theme) string { return css }, opts...)
}

func registerStaticCSS(name, file string, opts ...registry.Option) *registry.Style {
	return registry.RegisterStyle(name, func(_ style.Theme) string { return staticCSS(file) }, opts...)
}
