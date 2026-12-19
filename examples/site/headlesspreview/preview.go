package headlesspreview

import (
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

// Wrap places a live headless primitive preview inside the docsite-headless-preview
// owned style scope so structural behavior (overlay docking, drag handles, tab
// active states, resizable tracks, pane columns) is visible and interactive
// while framework/headless itself stays completely unstyled.
func Wrap(child render.HTML) render.HTML {
	return Style.Scope(html.Div(html.DivConfig{}, child))
}

// Row arranges inline preview controls without inserting a nested kit
// [data-cui-comp] boundary that would stop the owned @scope.
func Row(children ...render.HTML) render.HTML {
	return html.Div(html.DivConfig{Class: Style.OvRow()}, children...)
}

// Stack arranges vertical preview blocks without inserting a nested kit
// [data-cui-comp] boundary that would stop the owned @scope.
func Stack(children ...render.HTML) render.HTML {
	return html.Div(html.DivConfig{Class: Style.OvStack()}, children...)
}

// OverlayClasses maps headless.Overlay parts onto the owned preview stylesheet.
func OverlayClasses(p headless.OverlayPlacement) headless.Classes {
	root := Style.Ov()
	switch p {
	case headless.OverlayEnd:
		root += " " + Style.OvEnd()
	case headless.OverlayStart:
		root += " " + Style.OvStart()
	case headless.OverlayBottom:
		root += " " + Style.OvBottom()
	default:
		root += " " + Style.OvCenter()
	}
	return headless.Classes{
		headless.PartRoot:          root,
		headless.PartOverlayDialog: Style.OvDialog(),
		headless.PartOverlayPanel:  Style.OvPanel(),
		headless.PartOverlayHandle: Style.OvHandle(),
		headless.PartOverlayHeader: Style.OvHeader(),
		headless.PartOverlayTitle:  Style.OvTitle(),
	}
}

// ResizableClasses maps headless.Resizable parts onto the owned preview stylesheet.
func ResizableClasses() headless.Classes {
	return headless.Classes{
		headless.PartRoot:            Style.Res(),
		headless.PartResizableBar:    Style.ResBar(),
		headless.PartResizablePreset: Style.ResPreset(),
		headless.PartResizableSize:   Style.ResSize(),
		headless.PartResizableStage:  Style.ResStage(),
		headless.PartResizablePane:   Style.ResPane(),
		headless.PartResizableHandle: Style.ResHandle(),
	}
}

// PaneHostClasses maps headless.PaneHost parts onto the owned preview stylesheet.
func PaneHostClasses() headless.Classes {
	return headless.Classes{
		headless.PartRoot: Style.Ph(),
		headless.PartPane: Style.PhPane(),
	}
}

// FullscreenClasses maps headless.Fullscreen parts onto the owned preview stylesheet.
func FullscreenClasses() headless.Classes {
	return headless.Classes{
		headless.PartFullscreenBar:       Style.FsBar(),
		headless.PartFullscreenDialog:    Style.FsDialog(),
		headless.PartFullscreenDialogBar: Style.FsDialogBar(),
		headless.PartFullscreenTitle:     Style.FsTitle(),
	}
}
