package crud

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

// projectCtx is a context signed in as uid holding perms ("" for no user).
func projectCtx(uid string, perms ...string) context.Context {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	if uid != "" {
		r = withTestUser(r, uid)
	}
	ctx := r.Context()
	if len(perms) > 0 {
		policy := access.NewRolePolicy()
		for _, p := range perms {
			policy.Grant("granted", access.Permission(p))
		}
		ctx = access.WithRoles(access.WithPolicy(ctx, policy), []string{"granted"})
	}
	return ctx
}

func projectedEvent(ch *CrudHandler, record map[string]any) event.Event {
	return event.Event{Type: event.EntityCreated, Data: ch.eventData(context.Background(), record)}
}

func TestProjectEventRequiresTableReadScope(t *testing.T) {
	fields := []schema.Field{{Name: "title", Type: schema.String}}
	cfg := makeEntityConfig("notes", "private_notes", "", fields)
	ch, _ := setupSecurityTestHandler(t, cfg, `CREATE TABLE private_notes (id TEXT PRIMARY KEY, title TEXT);`)
	ev := projectedEvent(ch, map[string]any{"id": "n1", "title": "x"})
	ctx := projectCtx("u1")
	if _, ok := ch.ProjectEvent(access.WithHeldScopes(ctx, []string{"notes:read"}), ev); ok {
		t.Error("a token without private_notes:read was shown the record")
	}
	if _, ok := ch.ProjectEvent(access.WithHeldScopes(ctx, []string{"private_notes:read"}), ev); !ok {
		t.Error("a token holding private_notes:read was refused")
	}
}

// ProjectEvent applies the read gates a GET of the record applies before
// its query: the Access.Read permission on the record, authentication for a
// non-public entity, and the record's owner and tenant against the
// reader's. Each case was shown to an anonymous or wrong reader.
func TestProjectEventAppliesTheReadGates(t *testing.T) {
	fields := []schema.Field{{Name: "title", Type: schema.String}}
	t.Run("read-permission", func(t *testing.T) {
		cfg := makeEntityConfig("payslips", "payslips", "", fields)
		cfg.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Read: "hr:read"}}
		ch, _ := setupSecurityTestHandler(t, cfg, `CREATE TABLE payslips (id TEXT PRIMARY KEY, title TEXT);`)
		ev := projectedEvent(ch, map[string]any{"id": "p1", "title": "salary"})
		for name, ctx := range map[string]context.Context{"anonymous": projectCtx(""), "no-permission": projectCtx("u1")} {
			if _, ok := ch.ProjectEvent(ctx, ev); ok {
				t.Errorf("%s reader was shown a record that needs hr:read", name)
			}
		}
		if _, ok := ch.ProjectEvent(projectCtx("u1", "hr:read"), ev); !ok {
			t.Error("a reader holding hr:read was refused")
		}
	})
	t.Run("record-decider", func(t *testing.T) {
		cfg := makeEntityConfig("payslips", "payslips", "", fields)
		cfg.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Read: "hr:read"}}
		ch, _ := setupSecurityTestHandler(t, cfg, `CREATE TABLE payslips (id TEXT PRIMARY KEY, title TEXT);`)
		ctx := access.WithDecider(projectCtx("u1", "hr:read"), func(_ context.Context, _ []string, _ access.Permission, ref access.Ref) access.Decision {
			if ref.ID == "p2" {
				return access.DecisionDeny
			}
			return access.DecisionAbstain
		})
		if _, ok := ch.ProjectEvent(ctx, projectedEvent(ch, map[string]any{"id": "p2", "title": "x"})); ok {
			t.Error("a record the Decider denies was shown")
		}
		if _, ok := ch.ProjectEvent(ctx, projectedEvent(ch, map[string]any{"id": "p1", "title": "x"})); !ok {
			t.Error("a record the Decider allows was refused")
		}
	})
	t.Run("non-public", func(t *testing.T) {
		cfg := makeEntityConfig("notes", "notes", "", fields)
		ch, _ := setupSecurityTestHandler(t, cfg, `CREATE TABLE notes (id TEXT PRIMARY KEY, title TEXT);`)
		ev := projectedEvent(ch, map[string]any{"id": "n1", "title": "x"})
		if _, ok := ch.ProjectEvent(projectCtx(""), ev); ok {
			t.Error("an anonymous reader was shown a non-public entity's record")
		}
		if _, ok := ch.ProjectEvent(projectCtx("u1"), ev); !ok {
			t.Error("a signed-in reader was refused a session-gated record")
		}
		cfg.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Read: entity.Anyone}}
		ch, _ = setupSecurityTestHandler(t, cfg, `CREATE TABLE notes (id TEXT PRIMARY KEY, title TEXT);`)
		if _, ok := ch.ProjectEvent(projectCtx(""), projectedEvent(ch, map[string]any{"id": "n1", "title": "x"})); ok {
			t.Error("an anonymous reader was shown a record of an entity that is not Public")
		}
	})
	t.Run("owner", func(t *testing.T) {
		cfg := makeEntityConfig("orders", "orders", "user_id", append(fields, schema.Field{Name: "user_id", Type: schema.String}))
		cfg.Scope.CrossOwnerRead = "orders:read_all"
		ch, _ := setupSecurityTestHandler(t, cfg, `CREATE TABLE orders (id TEXT PRIMARY KEY, title TEXT, user_id TEXT);`)
		ev := projectedEvent(ch, map[string]any{"id": "o1", "title": "x", "user_id": "alice"})
		if _, ok := ch.ProjectEvent(projectCtx("bob"), ev); ok {
			t.Error("bob was shown alice's record")
		}
		if _, ok := ch.ProjectEvent(projectCtx(""), ev); ok {
			t.Error("an anonymous reader was shown an owned record")
		}
		if _, ok := ch.ProjectEvent(projectCtx("alice"), ev); !ok {
			t.Error("alice was refused her own record")
		}
		if _, ok := ch.ProjectEvent(projectCtx("bob", "orders:read_all"), ev); !ok {
			t.Error("a reader holding CrossOwnerRead was refused")
		}
	})
	t.Run("tenant", func(t *testing.T) {
		cfg := makeEntityConfig("docs", "docs", "", fields)
		cfg.Scope.MultiTenant = true
		cfg.Exposure = &entity.ExposureConfig{Public: true}
		ch, _ := setupSecurityTestHandler(t, cfg, `CREATE TABLE docs (id TEXT PRIMARY KEY, title TEXT, tenant_id TEXT);`)
		ev := projectedEvent(ch, map[string]any{"id": "d1", "title": "x", "tenant_id": "t1"})
		if _, ok := ch.ProjectEvent(tenant.SetTenantID(projectCtx("u1"), "t2"), ev); ok {
			t.Error("a tenant t2 reader was shown tenant t1's record")
		}
		if _, ok := ch.ProjectEvent(projectCtx("u1"), ev); ok {
			t.Error("a reader with no tenant was shown a tenant's record")
		}
		if _, ok := ch.ProjectEvent(tenant.SetTenantID(projectCtx("u1"), "t1"), ev); !ok {
			t.Error("a tenant t1 reader was refused its own tenant's record")
		}
	})
}

// ProjectEvent withholds a row the entity's ReadScope hides from the reader
// and shows it to a reader the scope does not restrict.
func TestProjectEventHonoursReadScope(t *testing.T) {
	cfg := makeEntityConfig("notes", "notes", "", []schema.Field{
		{Name: "status", Type: schema.String},
		{Name: "body", Type: schema.String},
	})
	cfg.Exposure = &entity.ExposureConfig{
		Public: true,
		ReadScope: &entity.ReadScopeConfig{
			Filter:       []entity.RowPredicate{{Field: "status", Value: "published"}},
			Unrestricted: "notes:review",
		},
	}
	ch, _ := setupSecurityTestHandler(t, cfg, `CREATE TABLE notes (id TEXT PRIMARY KEY, status TEXT, body TEXT);`)
	draft := projectedEvent(ch, map[string]any{"id": "n1", "status": "draft", "body": "secret"})
	if _, ok := ch.ProjectEvent(projectCtx("u1"), draft); ok {
		t.Error("a draft the ReadScope hides was shown")
	}
	if _, ok := ch.ProjectEvent(projectCtx("u1"), projectedEvent(ch, map[string]any{"id": "n2", "status": "published", "body": "x"})); !ok {
		t.Error("a published row was withheld")
	}
	if _, ok := ch.ProjectEvent(projectCtx("u1", "notes:review"), draft); !ok {
		t.Error("an unrestricted reviewer was refused the draft")
	}
}

var _ = handler.GetUser

// A versioned entity's event stream carries only events written through
// that version, whose config it reads them with, and the unversioned
// stream only unversioned ones.
func TestEventStreamMatchesTheEntityVersion(t *testing.T) {
	cfg := makeEntityConfig("posts", "posts", "", []schema.Field{{Name: "body", Type: schema.String}})
	cfg.Exposure = &entity.ExposureConfig{Public: true}
	ddl := `CREATE TABLE posts (id TEXT PRIMARY KEY, body TEXT);`
	v1, _ := setupSecurityTestHandler(t, cfg, ddl)
	v2, _ := setupSecurityTestHandler(t, cfg, ddl)
	v2.Entity.Version = "/v2"
	bus := event.NewEventBus()
	v1.Events, v2.Events = bus, bus
	unversioned, versioned := subscribeEvents(t, v1, "u1"), subscribeEvents(t, v2, "u1")
	v1.EmitEvent(context.Background(), event.EntityCreated, map[string]any{"id": "a", "body": "from-unversioned"})
	v2.EmitEvent(context.Background(), event.EntityCreated, map[string]any{"id": "b", "body": "from-v2"})
	time.Sleep(200 * time.Millisecond)
	if body := versioned(); strings.Contains(body, "from-unversioned") || !strings.Contains(body, "from-v2") {
		t.Errorf("the /v2 stream = %s", body)
	}
	if body := unversioned(); strings.Contains(body, "from-v2") || !strings.Contains(body, "from-unversioned") {
		t.Errorf("the unversioned stream = %s", body)
	}
}
