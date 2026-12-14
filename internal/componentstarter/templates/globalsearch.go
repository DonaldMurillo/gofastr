package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func GlobalSearch(ctx context.Context, rpcPath, fallbackAction string) render.HTML {
	return ui.GlobalSearch(ui.GlobalSearchConfig{
		Ctx:            ctx,
		ID:             "global-search",
		Name:           "q",
		Label:          "Search",
		RPCPath:        rpcPath,
		SignalName:     "global-search-results",
		NoScriptAction: fallbackAction,
	})
}
