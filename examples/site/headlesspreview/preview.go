package headlesspreview

import (
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

func Wrap(child render.HTML) render.HTML { return Style.Scope(html.Div(html.DivConfig{}, child)) }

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

func OverlayClasses(p headless.OverlayPlacement) headless.Classes {
	mod := map[headless.OverlayPlacement]string{
		headless.OverlayEnd: Style.OvEnd(), headless.OverlayStart: Style.OvStart(), headless.OverlayBottom: Style.OvBottom(),
	}[p]
	if mod == "" {
		mod = Style.OvCenter()
	}
	return headless.Classes{
		headless.PartRoot: Style.Ov() + " " + mod, headless.PartOverlayDialog: Style.OvDialog(),
		headless.PartOverlayPanel: Style.OvPanel(), headless.PartOverlayHandle: Style.OvHandle(),
		headless.PartOverlayHeader: Style.OvHeader(), headless.PartOverlayTitle: Style.OvTitle(),
	}
}

func ResizableClasses() headless.Classes {
	return headless.Classes{
		headless.PartRoot: Style.Res(), headless.PartResizableBar: Style.ResBar(),
		headless.PartResizablePreset: Style.ResPreset(), headless.PartResizableSize: Style.ResSize(),
		headless.PartResizableStage: Style.ResStage(), headless.PartResizablePane: Style.ResPane(),
		headless.PartResizableHandle: Style.ResHandle(),
	}
}

func PaneHostClasses() headless.Classes {
	return headless.Classes{headless.PartRoot: Style.Ph(), headless.PartPane: Style.PhPane()}
}

func FullscreenClasses() headless.Classes {
	return headless.Classes{
		headless.PartFullscreenBar: Style.FsBar(), headless.PartFullscreenDialog: Style.FsDialog(),
		headless.PartFullscreenDialogBar: Style.FsDialogBar(), headless.PartFullscreenTitle: Style.FsTitle(),
	}
}
