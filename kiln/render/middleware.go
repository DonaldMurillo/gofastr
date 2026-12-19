package render

import (
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/router"
)

type middlewareBuilder func(cfg map[string]any) (router.Middleware, error)

var middlewareCatalog = map[string]middlewareBuilder{
	"recover": buildRecover,
}

func buildRecover(_ map[string]any) (router.Middleware, error) {
	return middleware.Recovery(), nil
}
