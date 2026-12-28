package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Cluster(children ...render.HTML) render.HTML {
	return ui.Cluster(ui.ClusterConfig{
		Gap:   ui.GapSM,
		Align: ui.AlignCenter,
	}, children...)
}
