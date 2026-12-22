package webhookapi

import (
	"net/http"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/access"
)

// The numbers are webhooks.md's, written out.
func TestDefaultWebhookCaps(t *testing.T) {
	policy := access.NewRolePolicy()
	if err := policy.Grant("admin", "webhooks:manage_tenant"); err != nil {
		t.Fatal(err)
	}
	admin := caller{user: "carol", tenant: "t1", roles: []string{"admin"}, policy: policy}
	for _, c := range []struct {
		who  caller
		path string
		most int
	}{{alice, "/webhooks", 10}, {admin, "/tenant-webhooks", 25}} {
		e := newEnv(t, nil)
		const hook = `{"url":"https://example.com/h","events":["order.paid"]}`
		for range c.most {
			e.create(c.who, c.path, hook)
		}
		if got := e.do(c.who, http.MethodPost, c.path, hook); got.code != http.StatusConflict {
			t.Errorf("%s: create %d = %d, want 409", c.path, c.most+1, got.code)
		}
	}
}
