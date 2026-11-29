// Package admin is the second screen package the rule holds.
package admin

import (
	"context"

	"github.com/DonaldMurillo/gofastr/framework/crud"
)

func auditPage(ctx context.Context, ch *crud.CrudHandler) {
	_, _ = ch.ListAll(ctx, crud.ListOptions{}) // want `CrudHandler.ListAll reads stored values`
}
