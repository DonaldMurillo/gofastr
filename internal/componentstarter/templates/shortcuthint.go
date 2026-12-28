package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func ShortcutHint(chord, bindTarget string) render.HTML {
	return ui.ShortcutHint(ui.ShortcutHintConfig{
		Chord:      chord,
		BindTarget: bindTarget,
	})
}
