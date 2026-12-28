package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func Counter(signalName string) render.HTML {
	return ui.Counter(ui.CounterConfig{
		SignalName: signalName,
		Step:       1,
	})
}
