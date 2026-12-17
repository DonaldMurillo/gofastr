package components

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func TerminalBlock(label, command string, output ...render.HTML) render.HTML {
	lines := make([]render.HTML, 0, len(output)+2)
	if command != "" {
		lines = append(lines, ui.TerminalOut("$ "), render.Text(command+"\n"))
	}
	lines = append(lines, output...)
	return ui.TerminalBlock(ui.TerminalBlockConfig{
		Label: label,
	}, lines...)
}
