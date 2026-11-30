package access_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/access"
)

func TestEveryEntrypointTakesTheDecidersVerdict(t *testing.T) {
	entrypoints := map[string]func(ctx context.Context, p access.Permission) bool{
		"CanResource": func(ctx context.Context, p access.Permission) bool {
			return access.CanResource(ctx, p, access.Ref{Type: "posts", ID: "1"})
		},
		"CanResourceExact": func(ctx context.Context, p access.Permission) bool {
			return access.CanResourceExact(ctx, p, access.Ref{Type: "posts", ID: "1"})
		},
		"RequirePermission": func(ctx context.Context, p access.Permission) bool {
			passed := false
			h := access.RequirePermission(p)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { passed = true }))
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx))
			return passed
		},
	}
	for _, verdict := range []access.Decision{access.DecisionAllow, access.DecisionDeny, access.DecisionAbstain} {
		for _, granted := range []bool{true, false} {
			rp := access.NewRolePolicy()
			if granted {
				rp.Grant("editor", "posts:write")
			}
			ctx := access.WithDecider(ctxFor(rp, "editor"), func(context.Context, []string, access.Permission, access.Ref) access.Decision {
				return verdict
			})
			want := verdict == access.DecisionAllow || (verdict == access.DecisionAbstain && granted)
			for name, ask := range entrypoints {
				if got := ask(ctx, "posts:write"); got != want {
					t.Errorf("%s with verdict %d and the role granted=%v: %v, want %v", name, verdict, granted, got, want)
				}
			}
		}
	}
}
