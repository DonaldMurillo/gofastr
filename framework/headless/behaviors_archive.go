package headless

import (
	_ "embed"

	"github.com/DonaldMurillo/gofastr/internal/gzembed"
)

//go:embed behaviors.tar.gz
var behaviorsTarGZ []byte

var behaviorsFS = gzembed.TarFS{Data: behaviorsTarGZ}
