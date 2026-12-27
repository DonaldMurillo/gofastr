package headless

import (
	_ "embed"

	"github.com/DonaldMurillo/gofastr/internal/gzembed"
)

//go:generate go run ../../internal/gzembed/cmd/packembed -out behaviors.tar.gz *.js

//go:embed behaviors.tar.gz
var behaviorsTarGZ []byte

var behaviorsFS = &gzembed.TarFS{DataPtr: &behaviorsTarGZ}
