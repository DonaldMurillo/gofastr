package components

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func GlobalSearchConfig(ctx context.Context, rpcPath, fallbackAction string) ui.GlobalSearchConfig {
	return ui.GlobalSearchConfig{
		Ctx:            ctx,
		ID:             "global-search",
		Name:           "q",
		Label:          "Search",
		RPCPath:        rpcPath,
		SignalName:     "global-search-results",
		NoScriptAction: fallbackAction,
	}
}

func GlobalSearch(ctx context.Context, rpcPath, fallbackAction string) render.HTML {
	return ui.GlobalSearch(GlobalSearchConfig(ctx, rpcPath, fallbackAction))
}

func GlobalSearchRows(results []ui.ComboboxOption) render.HTML {
	return GlobalSearchConfig(context.Background(), "", "").Rows(results)
}
