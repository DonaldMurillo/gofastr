package ui

import (
	_ "embed"

	"github.com/DonaldMurillo/gofastr/internal/gzembed"
)

//go:generate go run ../../internal/gzembed/cmd/packembed -out styles.tar.gz styles/*.css

//go:embed styles.tar.gz
var uiStylesTarGZ []byte

var uiStylesFS = &gzembed.TarFS{DataPtr: &uiStylesTarGZ}

func staticCSS(name string) string {
	return uiStylesFS.MustString("styles/" + name)
}
