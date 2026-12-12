//go:build red

package access_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework/access"
)

// Open finding. CachedResolver keys its entries on the user id, the tenant
// package's tenant id and the tenant the auth middleware seeded, but the
// last only when it is a string: handler.SetTenant with a row or a typed id
// leaves it out of the key, so where no tenant id is set either, roles
// resolved for tenant A are served to the same user under tenant B.
//
// The registry records the present behaviour (access:
// resolver-key-is-user-and-tenant, "a non-string auth tenant is left out of
// the key", pinned by TestSweepAccessNonStringAuthTenantSharesEntry).
// Resolving such a context uncached fixes it; which way that contract goes
// is the owner's call.
func TestRedResolverTenantThatIsNotAString(t *testing.T) {
	type tenantRow struct{ ID string }
	tenantA := tenantRow{"A"}
	resolver := access.NewCachedResolver(func(ctx context.Context) []string {
		if row, _ := handler.GetTenant(ctx); row == tenantA {
			return []string{"admin"}
		}
		return []string{"viewer"}
	})
	if got := resolver.Resolve(handler.SetTenant(resolverCtx("alice"), tenantA)); !reflect.DeepEqual(got, []string{"admin"}) {
		t.Fatalf("Resolve(alice@A) = %v", got)
	}
	if got := resolver.Resolve(handler.SetTenant(resolverCtx("alice"), tenantRow{"B"})); !reflect.DeepEqual(got, []string{"viewer"}) {
		t.Fatalf("SECURITY: Resolve(alice@B) = %v, want viewer: tenant A's roles served a B request", got)
	}
}
