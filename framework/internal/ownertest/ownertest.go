// Package ownertest installs a framework/owner extractor for tests.
package ownertest

import (
	"context"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework/owner"
)

// Install maps a user of type U on the request context to its GetID as
// the owner id, the way an auth battery's extractor does, until t ends.
// Any other user, or none, has no owner.
func Install[U interface{ GetID() string }](t testing.TB) {
	t.Helper()
	prev := owner.GetExtractor()
	owner.SetExtractor(func(ctx context.Context) (any, bool) {
		raw, ok := handler.GetUser(ctx)
		if !ok || raw == nil {
			return nil, false
		}
		if u, ok := raw.(U); ok {
			return u.GetID(), true
		}
		return nil, false
	})
	t.Cleanup(func() { owner.SetExtractor(prev) })
}
