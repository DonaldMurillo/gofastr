package ui

import (
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// TerminalBlockConfig configures a TerminalBlock.
type TerminalBlockConfig struct {
	Label string // required header text, e.g. "$ install"
	Class string
	ID    string

	// ExtraAttrs lands on the root <div>; class, id and data-cui-* are dropped.
	ExtraAttrs html.Attrs
}

// TerminalBlock renders a presentational CLI mock: a labelled head over a
// pre-wrapped mono body of lines, verbatim, toned with TerminalOut,
// TerminalOK and TerminalErr. It panics without Label.
func TerminalBlock(cfg TerminalBlockConfig, lines ...render.HTML) render.HTML {
	if cfg.Label == "" {
		panic("ui: TerminalBlock requires Label")
	}
	cls := "fui-terminal-block"
	if cfg.Class != "" {
		cls += " " + cfg.Class
	}
	head := html.Div(html.DivConfig{Class: "fui-terminal-block__head", ExtraAttrs: html.Attrs{"data-cui-internal": ""}},
		html.Span(html.TextConfig{
			Class:      "fui-terminal-block__dot",
			ExtraAttrs: html.Attrs{"aria-hidden": "true"},
		}),
		render.Text(cfg.Label),
	)
	var bodyOwn html.Attrs
	if len(lines) == 0 {
		bodyOwn = html.Attrs{"data-cui-internal": ""}
	}
	body := html.Div(html.DivConfig{Class: "fui-terminal-block__body", ExtraAttrs: bodyOwn}, lines...)
	return terminalBlockStyle.WrapHTML(
		html.Div(html.DivConfig{Class: cls, ID: cfg.ID,
			ExtraAttrs: html.SafeExtraAttrs(cfg.ExtraAttrs)}, head, body))
}

// TerminalOut wraps a line of dim, secondary output (echoed commands, noise).
func TerminalOut(s string) render.HTML {
	return html.Span(html.TextConfig{Class: "fui-terminal-block__out"}, render.Text(s))
}

// TerminalErr wraps a line of failure output ("✗ no route matched").
func TerminalErr(s string) render.HTML {
	return html.Span(html.TextConfig{Class: "fui-terminal-block__err"}, render.Text(s))
}

// TerminalOK wraps a line of success output ("→ installed …").
func TerminalOK(s string) render.HTML {
	return html.Span(html.TextConfig{Class: "fui-terminal-block__ok"}, render.Text(s))
}

var terminalBlockStyle = registry.LazyStyle{Name: "ui-terminal-block", CSS: terminalBlockCSS}

func terminalBlockCSS(_ style.Theme) string {
	return staticCSS("terminalBlock.css")
}
