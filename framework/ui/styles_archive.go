package ui

import (
	_ "embed"

	"github.com/DonaldMurillo/gofastr/internal/gzembed"
)

//go:embed styles.tar.gz
var uiStylesTarGZ []byte

var uiStylesFS = &gzembed.TarFS{DataPtr: &uiStylesTarGZ}

func staticCSS(name string) string {
	return uiStylesFS.MustString("styles/" + name)
}
