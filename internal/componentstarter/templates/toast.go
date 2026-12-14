package components

import (
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core-ui/widget/preset"
)

func Toast(name string) *widget.Builder {
	return preset.ToastStack(name).Mount(widget.TopRight)
}
