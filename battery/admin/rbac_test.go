package admin

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework/access"
)

type rbacEnv struct {
	*env
	policy *access.RolePolicy
	store  *access.GrantStore
	mgr    *auth.AuthManager
	editor auth.User
}

func newRBACEnv(t *testing.T, cfg Config) *rbacEnv {
	t.Helper()
	ctx := context.Background()
	r := &rbacEnv{}
	r.env = setup(t, nil, cfg, func(x *env, c *Config) {
		r.policy = access.NewRolePolicy()
		_ = r.policy.Grant("admin", access.Wildcard)
		_ = r.policy.Grant("editor", "posts:read")
		_ = r.policy.Grant("support", "queue:read")
		r.store = access.NewGrantStore(x.db, r.policy)
		mustNoErr(t, r.store.EnsureSchema(ctx))
		users := auth.NewEntityUserStore(x.db, "users")
		mustNoErr(t, users.EnsureSchema(ctx))
		_, err := users.CreateUser(ctx, "admin@example.com", "$2a$10$hash", []string{"admin"})
		mustNoErr(t, err)
		r.editor, err = users.CreateUser(ctx, "editor@example.com", "$2a$10$hash", []string{"editor"})
		mustNoErr(t, err)
		r.mgr = auth.New(auth.AuthConfig{JWTSecret: "test-secret", UserStore: users})
		c.Policy, c.GrantStore, c.Auth = r.policy, r.store, r.mgr
	})
	return r
}

func (r *rbacEnv) rolesOf(id string) []string {
	r.t.Helper()
	u, err := r.mgr.UserStore().FindByID(context.Background(), id)
	mustNoErr(r.t, err)
	return u.GetRoles()
}

func canAs(p *access.RolePolicy, role string, perm access.Permission) bool {
	return access.Can(access.WithRoles(access.WithPolicy(context.Background(), p), []string{role}), perm)
}

func TestRolesPageListsGrants(t *testing.T) {
	mustContain(t, get(newRBACEnv(t, Config{}).as(theAdmin), "/admin/rbac/roles").Body.String(), "editor", "posts:read", `action="/admin/rbac/_grant"`, `action="/admin/rbac/_permissions"`)
}

func TestRolesGridMarksHeldPermissions(t *testing.T) {
	body := get(newRBACEnv(t, Config{}).as(theAdmin), "/admin/rbac/roles").Body.String()
	input := func(id string) string {
		m := regexp.MustCompile(`<input[^>]*id="` + id + `"[^>]*>`).FindString(body)
		if m == "" {
			t.Fatalf("no box %s", id)
		}
		return m
	}
	in0 := input("admin-grant-0-0")
	mustContain(t, in0, "checked", "disabled")
	mustNotContain(t, in0, "value=")
	in1 := input("admin-grant-1-0")
	mustContain(t, in1, "checked", `value="0:0"`)
	mustNotContain(t, in1, "disabled")
	in2 := input("admin-grant-1-1")
	mustNotContain(t, in2, "checked")
	mustContain(t, in2, `value="0:1"`)
	if !strings.Contains(body, `aria-label="editor holds posts:read"`) && !strings.Contains(body, ">editor holds posts:read<") {
		t.Error("box missing role/permission label")
	}
	mustContain(t, body, `name="role" type="hidden" value="editor"`, `name="role" type="hidden" value="support"`, `name="permission" type="hidden" value="queue:read"`)
	mustNotContain(t, body, `name="role" type="hidden" value="admin"`)
}

func TestRolesGridReadOnlyWithoutStore(t *testing.T) {
	r := newRBACEnv(t, Config{})
	r.b.cfg.GrantStore = nil
	body := get(r.as(theAdmin), "/admin/rbac/roles").Body.String()
	mustNotContain(t, body, "/rbac/_permissions", "/rbac/_grant")
	for _, in := range regexp.MustCompile(`<input[^>]*name="grant"[^>]*>`).FindAllString(body, -1) {
		mustContain(t, in, "disabled")
	}
}

func TestRolesPageOffersDeclaredCapabilities(t *testing.T) {
	r := newRBACEnv(t, Config{})
	free := get(r.as(theAdmin), "/admin/rbac/roles").Body.String()
	mustContain(t, free, `name="permission"`)
	mustNotContain(t, free, `<select`)
	r.policy.Register("posts:read", "posts:write")
	_ = r.store.Grant(context.Background(), "editor", "legacy:dead")
	mustContain(t, get(r.as(theAdmin), "/admin/rbac/roles").Body.String(), `<select`, `value="posts:write"`, "legacy:dead", "Not declared")
}

func TestGrantUpdatesPolicyAndAudits(t *testing.T) {
	r := newRBACEnv(t, Config{})
	if resultOf(t, post(r.as(theAdmin), "/admin/rbac/_grant", url.Values{"role": {"editor"}, "permission": {"posts:write"}})) != "granted" || !canAs(r.policy, "editor", "posts:write") {
		t.Fatal("grant failed")
	}
	var actor, record string
	mustNoErr(t, r.db.QueryRow(`SELECT actor_id, record_id FROM audit_log WHERE entity = 'access' AND op = 'grant'`).Scan(&actor, &record))
	if actor != theAdmin.id || record != "editor" {
		t.Fatalf("audit = %s/%s", actor, record)
	}
}

func TestPermissionsSaveAppliesChangedBoxes(t *testing.T) {
	r := newRBACEnv(t, Config{})
	_ = r.policy.Grant("admin", "posts:write")
	vals := url.Values{"role": {"editor", "admin"}, "permission": {"posts:read", "posts:write"}, "grant": {"0:1"}}
	if resultOf(t, post(r.as(theAdmin), "/admin/rbac/_permissions", vals)) != "permissions-saved" {
		t.Fatal("save failed")
	}
	if canAs(r.policy, "editor", "posts:read") || !canAs(r.policy, "editor", "posts:write") || !slices.Equal(r.policy.PermissionsOf("admin"), []access.Permission{access.Wildcard, "posts:write"}) || !canAs(r.policy, "support", "queue:read") || !slices.Equal(r.auditOps("access"), []string{"revoke", "grant"}) {
		t.Fatal("grid save state mismatch")
	}
	if resultOf(t, post(r.as(theAdmin), "/admin/rbac/_permissions", vals)) != "permissions-saved" || len(r.auditOps("access")) != 2 {
		t.Error("unchanged save mutated audit")
	}
}

func TestPermissionsSaveRefusesBadInput(t *testing.T) {
	r := newRBACEnv(t, Config{})
	for _, vals := range []url.Values{
		{"permission": {"posts:read"}}, {"role": {"editor"}}, {"role": {"editor", "editor"}, "permission": {"posts:read"}},
		{"role": {"editor", " "}, "permission": {"posts:read"}}, {"role": {"editor"}, "permission": {"posts:read"}, "grant": {"1:0"}},
		{"role": {"editor"}, "permission": {"posts:read"}, "grant": {"0:-1"}}, {"role": {"editor"}, "permission": {"posts:read"}, "grant": {"0"}},
		{"role": {"editor"}, "permission": {"posts:read"}, "grant": {"a:b"}},
	} {
		if got := resultOf(t, post(r.as(theAdmin), "/admin/rbac/_permissions", vals)); got != "bad-input" {
			t.Errorf("%v: %q", vals, got)
		}
	}
	many := url.Values{}
	for i := range 100 {
		many.Add("role", "r"+strconv.Itoa(i))
	}
	for i := range maxGridCells/100 + 1 {
		many.Add("permission", "p:"+strconv.Itoa(i))
	}
	if resultOf(t, post(r.as(theAdmin), "/admin/rbac/_permissions", many)) != "bad-input" || !canAs(r.policy, "editor", "posts:read") {
		t.Error("cell cap check failed")
	}
}

func TestGrantRefusesBadInput(t *testing.T) {
	r := newRBACEnv(t, Config{})
	for _, vals := range []url.Values{{"role": {"editor"}}, {"permission": {"x:y"}}, {"role": {" "}, "permission": {"x:y"}}} {
		if resultOf(t, post(r.as(theAdmin), "/admin/rbac/_grant", vals)) != "bad-input" {
			t.Errorf("%v not bad-input", vals)
		}
	}
	mustStatus(t, rpc(r.as(theAdmin), "/admin/rbac/_grant", map[string]any{"role": 7, "permission": "x:y"}), http.StatusBadRequest)
	mustStatus(t, rpc(r.as(theAdmin), "/admin/rbac/_grant", map[string]any{"role": "editor", "permission": "posts:write", "note": map[string]any{"x": 1}}), http.StatusBadRequest)
	if canAs(r.policy, "editor", "posts:write") {
		t.Error("refused post granted permission")
	}
}

func TestGrantStrictTypoIsRefused(t *testing.T) {
	r := newRBACEnv(t, Config{})
	r.policy.StrictCapabilities()
	r.policy.Register("teams:admin")
	mustContain(t, mustStatus(t, rpc(r.as(theAdmin), "/admin/rbac/_grant", map[string]any{"role": "editor", "permission": "temas:admin"}), http.StatusBadRequest), "not one the app declares")
}

func TestGrantUnderWildcardRevokeIsRefused(t *testing.T) {
	r := newRBACEnv(t, Config{})
	r.policy.Register("teams:read", "teams:write")
	mustNoErr(t, r.store.Revoke(context.Background(), "editor", "teams:*"))
	mustContain(t, mustStatus(t, rpc(r.as(theAdmin), "/admin/rbac/_grant", map[string]any{"role": "editor", "permission": "teams:read"}), http.StatusConflict), "wildcard revocation")
	if canAs(r.policy, "editor", "teams:read") {
		t.Fatal("refused grant reached policy")
	}
	vals := url.Values{"role": {"editor"}, "permission": {"posts:read", "teams:read"}, "grant": {"0:1"}}
	if resultOf(t, post(r.as(theAdmin), "/admin/rbac/_permissions", vals)) != "revoked-by-wildcard" || !canAs(r.policy, "editor", "posts:read") || len(r.auditOps("access")) != 0 {
		t.Fatal("wildcard revoke grid refusal mismatch")
	}
}

func TestGrantRevokeRequireCallerTier(t *testing.T) {
	r := newRBACEnv(t, Config{AdminRole: "support"})
	support := roleUser{id: "sup-1", roles: []string{"support"}}
	mustStatus(t, rpc(r.as(support), "/admin/rbac/_grant", map[string]any{"role": "support", "permission": "queue:read"}), http.StatusNoContent)
	for _, perm := range []string{string(access.Wildcard), "users:delete"} {
		mustStatus(t, rpc(r.as(support), "/admin/rbac/_grant", map[string]any{"role": "support", "permission": perm}), http.StatusForbidden)
	}
	if slices.Contains(r.policy.PermissionsOf("support"), access.Wildcard) {
		t.Fatal("SECURITY: support holds Wildcard")
	}
	mustStatus(t, rpc(r.as(support), "/admin/rbac/_permissions", map[string]any{"role": "editor", "permission": "posts:read"}), http.StatusForbidden)
	if !canAs(r.policy, "editor", "posts:read") {
		t.Error("SECURITY: revoked outside tier")
	}
	mustStatus(t, rpc(r.as(support), "/admin/rbac/_permissions", map[string]any{"role": "editor", "permission": []any{"queue:read", "users:delete"}, "grant": []any{"0:0", "0:1"}}), http.StatusForbidden)
	if canAs(r.policy, "editor", "queue:read") {
		t.Error("SECURITY: partial grid save applied")
	}
	refused := 0
	for _, op := range r.auditOps("access") {
		if strings.HasSuffix(op, "-refused") {
			refused++
		}
	}
	if refused != 4 {
		t.Errorf("audited %d refusals, want 4", refused)
	}
}

func TestTierIgnoresContextRoles(t *testing.T) {
	r := newRBACEnv(t, Config{AdminRole: "support"})
	inner := r.as(roleUser{id: "sup-1", roles: []string{"support"}})
	h := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		inner.ServeHTTP(w, req.WithContext(access.WithRoles(req.Context(), []string{"admin"})))
	})
	mustStatus(t, rpc(h, "/admin/rbac/_grant", map[string]any{"role": "support", "permission": string(access.Wildcard)}), http.StatusForbidden)
	fresh, err := r.mgr.UserStore().CreateUser(context.Background(), "ctx@example.com", "$2a$10$hash", nil)
	mustNoErr(t, err)
	mustStatus(t, rpc(h, "/admin/rbac/_assign", map[string]any{"user_id": fresh.GetID(), "roles": "user,admin"}), http.StatusForbidden)
	if slices.Contains(r.policy.PermissionsOf("support"), access.Wildcard) || slices.Contains(r.rolesOf(fresh.GetID()), "admin") {
		t.Fatal("SECURITY: refused change written")
	}
}

func TestUsersPageListsRoles(t *testing.T) {
	var asked []string
	r := newRBACEnv(t, Config{EffectiveRoles: func(_ context.Context, id string) []access.RoleWithOrigin {
		asked = append(asked, id)
		return []access.RoleWithOrigin{{Role: "org-admin", Origin: "resolved"}}
	}})
	body := get(r.as(theAdmin), "/admin/rbac/users").Body.String()
	mustContain(t, body, "editor@example.com", "editor (direct)", "org-admin (resolved)", `action="/admin/rbac/_assign"`)
	if len(asked) == 0 || !regexp.MustCompile(`<details[^>]*id="admin-roles-edit-[^"]+"[^>]*>\s*<summary[^>]*>[\s\S]*?Edit roles[\s\S]*?action="/admin/rbac/_assign"`).MatchString(body) {
		t.Error("users page roles/edit dropdown mismatch")
	}
	mustNotContain(t, get(newRBACEnv(t, Config{}).as(theAdmin), "/admin/rbac/users").Body.String(), "(direct)")
}

func TestAssignSetsRoles(t *testing.T) {
	r := newRBACEnv(t, Config{})
	id := r.editor.GetID()
	if resultOf(t, post(r.as(theAdmin), "/admin/rbac/_assign", url.Values{"user_id": {id}, "selected_roles": {"editor"}, "roles": {"support,editor"}})) != "roles-saved" || !slices.Equal(r.rolesOf(id), []string{"editor", "support"}) {
		t.Fatal("assign failed")
	}
	if resultOf(t, post(r.as(theAdmin), "/admin/rbac/_assign", url.Values{"user_id": {id}})) != "roles-saved" || len(r.rolesOf(id)) != 0 || !slices.Equal(r.auditOps("access"), []string{"assign-roles", "assign-roles"}) {
		t.Fatal("clear failed")
	}
	if resultOf(t, post(r.as(theAdmin), "/admin/rbac/_assign", url.Values{"roles": {"editor"}})) != "bad-input" {
		t.Fatal("no user_id not bad-input")
	}
}

func TestAssignKeepsCommaInRoleCheckbox(t *testing.T) {
	r := newRBACEnv(t, Config{})
	const role = "billing,read"
	u, err := r.mgr.UserStore().CreateUser(context.Background(), "billing@example.com", "$2a$10$hash", []string{role})
	mustNoErr(t, err)
	h := r.as(theAdmin)
	checkbox := regexp.MustCompile(`<input[^>]*value="billing,read"[^>]*>`).FindString(get(h, "/admin/rbac/users").Body.String())
	field := regexp.MustCompile(`\bname="([^"]+)"`).FindStringSubmatch(checkbox)
	if field == nil || !strings.Contains(checkbox, `type="checkbox"`) || !strings.Contains(checkbox, " checked") {
		t.Fatal("missing checked checkbox")
	}
	if resultOf(t, post(h, "/admin/rbac/_assign", url.Values{"user_id": {u.GetID()}, field[1]: {role}})) != "roles-saved" || !slices.Equal(r.rolesOf(u.GetID()), []string{role}) {
		t.Fatal("comma role save failed")
	}
}

func TestAssignAndGrantChangesHonorDeciderDeny(t *testing.T) {
	for _, c := range []struct {
		name, path string
		data       map[string]any
		before     []string
	}{
		{"assign", "_assign", map[string]any{"roles": "editor"}, nil},
		{"remove", "_assign", map[string]any{"roles": ""}, []string{"editor"}},
		{"grant", "_grant", map[string]any{"role": "support", "permission": "posts:read"}, nil},
		{"revoke", "_permissions", map[string]any{"role": "editor", "permission": "posts:read"}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRBACEnv(t, Config{})
			id := r.editor.GetID()
			mustNoErr(t, r.mgr.SetUserRoles(context.Background(), id, c.before))
			h := r.asAdminDeciding(func(p access.Permission) access.Decision {
				if p == "posts:read" {
					return access.DecisionDeny
				}
				return access.DecisionAbstain
			})
			c.data["user_id"] = id
			mustStatus(t, rpc(h, "/admin/rbac/"+c.path, c.data), http.StatusForbidden)
			if !slices.Equal(r.rolesOf(id), c.before) || canAs(r.policy, "support", "posts:read") || !canAs(r.policy, "editor", "posts:read") {
				t.Error("denied change mutated RBAC state")
			}
		})
	}
}

func (r *rbacEnv) asAdminDeciding(decide func(access.Permission) access.Decision) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		ctx := access.WithDecider(req.Context(), func(_ context.Context, _ []string, p access.Permission, _ access.Ref) access.Decision { return decide(p) })
		r.as(theAdmin).ServeHTTP(w, req.WithContext(ctx))
	})
}

func voteOnWildcard(vote access.Decision) func(access.Permission) access.Decision {
	return func(p access.Permission) access.Decision {
		switch p {
		case access.Wildcard:
			return vote
		case "posts:read":
			return access.DecisionDeny
		default:
			return access.DecisionAbstain
		}
	}
}

var wildcardVotes = []struct {
	name string
	vote access.Decision
	want int
}{
	{"abstain", access.DecisionAbstain, http.StatusForbidden},
	{"deny", access.DecisionDeny, http.StatusForbidden},
	{"allow", access.DecisionAllow, http.StatusNoContent},
}

func TestWildcardRoleChangesRequireDeciderAllow(t *testing.T) {
	const wildcardRole = "platform"
	for _, change := range []struct {
		name          string
		before, after []string
	}{{"assign", nil, []string{wildcardRole}}, {"remove", []string{wildcardRole}, nil}} {
		for _, decision := range wildcardVotes {
			t.Run(change.name+"/"+decision.name, func(t *testing.T) {
				r := newRBACEnv(t, Config{})
				mustNoErr(t, r.policy.Grant(wildcardRole, access.Wildcard))
				id := r.editor.GetID()
				mustNoErr(t, r.mgr.SetUserRoles(t.Context(), id, change.before))
				mustStatus(t, rpc(r.asAdminDeciding(voteOnWildcard(decision.vote)), "/admin/rbac/_assign", map[string]any{"user_id": id, "roles": strings.Join(change.after, ",")}), decision.want)
				want := change.before
				if decision.vote == access.DecisionAllow {
					want = change.after
				}
				if !slices.Equal(r.rolesOf(id), want) {
					t.Errorf("roles = %v, want %v", r.rolesOf(id), want)
				}
			})
		}
	}
}

func TestWildcardGrantRequiresDeciderAllow(t *testing.T) {
	for _, route := range []struct {
		path   string
		fields map[string]any
	}{
		{"/admin/rbac/_grant", map[string]any{"role": "editor", "permission": "*"}},
		{"/admin/rbac/_permissions", map[string]any{"role": "editor", "permission": []any{"posts:read", "*"}, "grant": []any{"0:0", "0:1"}}},
	} {
		for _, decision := range wildcardVotes {
			t.Run(route.path+"/"+decision.name, func(t *testing.T) {
				r := newRBACEnv(t, Config{})
				mustStatus(t, rpc(r.asAdminDeciding(voteOnWildcard(decision.vote)), route.path, route.fields), decision.want)
				if slices.Contains(r.policy.PermissionsOf("editor"), access.Wildcard) != (decision.vote == access.DecisionAllow) {
					t.Errorf("wildcard grant mismatch for %s", decision.name)
				}
			})
		}
	}
}

func TestRoleAssignmentConflictsWithInterveningRevocation(t *testing.T) {
	r := newRBACEnv(t, Config{AdminRole: "support"})
	targetID := r.editor.GetID()
	mustNoErr(t, r.mgr.SetUserRoles(t.Context(), targetID, []string{"admin"}))
	support, operator := roleUser{id: "support-1", roles: []string{"support"}}, roleUser{id: theAdmin.id, roles: []string{"admin", "support"}}
	revoked := false
	h := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		ctx := access.WithDecider(req.Context(), func(_ context.Context, _ []string, p access.Permission, _ access.Ref) access.Decision {
			if p == "queue:read" && !revoked {
				mustStatus(t, rpc(r.as(operator), "/admin/rbac/_assign", map[string]any{"user_id": targetID, "roles": ""}), http.StatusNoContent)
				revoked = true
			}
			return access.DecisionAbstain
		})
		r.as(support).ServeHTTP(w, req.WithContext(ctx))
	})
	mustStatus(t, rpc(h, "/admin/rbac/_assign", map[string]any{"user_id": targetID, "roles": "admin,support"}), http.StatusConflict)
	if !revoked || len(r.rolesOf(targetID)) != 0 || !slices.Equal(r.auditOps("access"), []string{"assign-roles"}) {
		t.Fatal("intervening revocation conflict mismatch")
	}
}

func TestAssignKeepsPaddedUserID(t *testing.T) {
	r := newRBACEnv(t, Config{})
	id := r.editor.GetID()
	before := r.rolesOf(id)
	post(r.as(theAdmin), "/admin/rbac/_assign", url.Values{"user_id": {" " + id + " "}, "roles": {"support"}})
	if !slices.Equal(r.rolesOf(id), before) || resultOf(t, post(r.as(theAdmin), "/admin/rbac/_assign", url.Values{"user_id": {"  "}, "roles": {"editor"}})) != "bad-input" {
		t.Fatal("padded/blank user_id check failed")
	}
}

func TestAssignRequiresCallerTier(t *testing.T) {
	r := newRBACEnv(t, Config{AdminRole: "support"})
	support := roleUser{id: "sup-1", roles: []string{"support"}}
	fresh, err := r.mgr.UserStore().CreateUser(context.Background(), "fresh@example.com", "$2a$10$hash", nil)
	mustNoErr(t, err)
	id := fresh.GetID()
	mustStatus(t, rpc(r.as(support), "/admin/rbac/_assign", map[string]any{"user_id": id, "roles": "user,support"}), http.StatusNoContent)
	for _, roles := range []any{"user,support,admin", []any{"user", "support", "editor"}} {
		mustStatus(t, rpc(r.as(support), "/admin/rbac/_assign", map[string]any{"user_id": id, "roles": roles}), http.StatusForbidden)
	}
	if !slices.Equal(r.rolesOf(id), []string{"user", "support"}) || !slices.Equal(r.auditOps("access"), []string{"assign-roles", "assign-roles-refused", "assign-roles-refused"}) {
		t.Fatal("tier check mismatch")
	}
}

var wildSupport = roleUser{id: "top-1", roles: []string{"support", "admin"}}

func TestAssignRefusesStrippingHigherRoles(t *testing.T) {
	r := newRBACEnv(t, Config{AdminRole: "support"})
	support := roleUser{id: "sup-1", roles: []string{"support"}}
	top, _, err := r.mgr.UserStore().FindByEmail(context.Background(), "admin@example.com")
	mustNoErr(t, err)
	for _, c := range []struct {
		id, roles string
		want      []string
	}{{r.editor.GetID(), "", []string{"editor"}}, {top.GetID(), "support", []string{"admin"}}} {
		mustStatus(t, rpc(r.as(support), "/admin/rbac/_assign", map[string]any{"user_id": c.id, "roles": c.roles}), http.StatusForbidden)
		if !slices.Equal(r.rolesOf(c.id), c.want) {
			t.Errorf("SECURITY: roles of %s mutated", c.id)
		}
	}
	mustStatus(t, rpc(r.as(wildSupport), "/admin/rbac/_assign", map[string]any{"user_id": r.editor.GetID(), "roles": ""}), http.StatusNoContent)
	mustStatus(t, rpc(r.as(wildSupport), "/admin/rbac/_assign", map[string]any{"user_id": "nobody", "roles": "support"}), http.StatusBadRequest)
}

func TestAssignRefusesPermissionlessRole(t *testing.T) {
	r := newRBACEnv(t, Config{AdminRole: "support"})
	support := roleUser{id: "sup-1", roles: []string{"support"}}
	_ = r.policy.Grant("auditor")
	fresh, err := r.mgr.UserStore().CreateUser(context.Background(), "fresh@example.com", "$2a$10$hash", []string{"support"})
	mustNoErr(t, err)
	for _, role := range []string{"billing-admin", "auditor"} {
		mustStatus(t, rpc(r.as(support), "/admin/rbac/_assign", map[string]any{"user_id": fresh.GetID(), "roles": "support," + role}), http.StatusForbidden)
	}
	if !slices.Equal(r.rolesOf(fresh.GetID()), []string{"support"}) {
		t.Fatal("SECURITY: roles mutated")
	}
	mustStatus(t, rpc(r.as(wildSupport), "/admin/rbac/_assign", map[string]any{"user_id": fresh.GetID(), "roles": "support,billing-admin"}), http.StatusNoContent)
}

func TestRBACUnwiredHasNoPages(t *testing.T) {
	h := setup(t, nil, Config{}, nil).as(theAdmin)
	for _, p := range []string{"/admin/rbac/roles", "/admin/rbac/users"} {
		mustStatus(t, get(h, p), http.StatusNotFound)
	}
	for _, p := range []string{"/admin/rbac/_grant", "/admin/rbac/_permissions", "/admin/rbac/_assign"} {
		if rr := post(h, p, url.Values{"role": {"a"}}); rr.Code == http.StatusSeeOther || rr.Code == http.StatusNoContent {
			t.Errorf("unwired %s = %d", p, rr.Code)
		}
	}
}

func TestWildcardHolderMayRevokeAnyPermission(t *testing.T) {
	p := access.NewRolePolicy()
	_ = p.Grant("admin", access.Wildcard, "posts:write")
	if c, lost := (&Battery{cfg: Config{Policy: p}}).ownPermissionLost(handler.SetUser(context.Background(), theAdmin), []grantChange{{role: "admin", perm: "posts:write"}}); lost {
		t.Errorf("Wildcard holder refused revoking %s", c.perm)
	}
}

func TestIDlessAdminIsAuditedAsUnknown(t *testing.T) {
	if got := adminActorID(handler.SetUser(context.Background(), "a user with no id")); got != "unknown" {
		t.Errorf("adminActorID = %q", got)
	}
}

func TestPermissionCheckAsksDecider(t *testing.T) {
	p := access.NewRolePolicy()
	_ = p.Grant("admin", access.Wildcard)
	b := &Battery{cfg: Config{Policy: p}}
	ctx := access.WithDecider(handler.SetUser(context.Background(), theAdmin), func(_ context.Context, _ []string, c access.Permission, _ access.Ref) access.Decision {
		if c == modulesManage {
			return access.DecisionDeny
		}
		return access.DecisionAbstain
	})
	if b.callerHoldsPermission(ctx, modulesManage) || !b.callerHoldsPermission(ctx, "posts:write") {
		t.Error("Decider deny/abstain mismatch")
	}
	allow := func(context.Context, []string, access.Permission, access.Ref) access.Decision { return access.DecisionAllow }
	if (&Battery{cfg: Config{Policy: access.NewRolePolicy()}}).callerHoldsPermission(access.WithDecider(handler.SetUser(context.Background(), theAdmin), allow), modulesManage) {
		t.Error("Decider allow bypassed empty policy")
	}
}

func TestAssignRefusesOwnAdminRemoval(t *testing.T) {
	r := newRBACEnv(t, Config{})
	stored, _, err := r.mgr.UserStore().FindByEmail(context.Background(), "admin@example.com")
	mustNoErr(t, err)
	self := roleUser{id: stored.GetID(), roles: []string{"admin"}}
	if resultOf(t, post(r.as(self), "/admin/rbac/_assign", url.Values{"user_id": {self.id}, "roles": {"editor"}})) != "own-admin-refused" || !slices.Equal(r.rolesOf(self.id), []string{"admin"}) || !slices.Equal(r.auditOps("access"), []string{"assign-roles-refused"}) {
		t.Fatal("self-demotion refusal failed")
	}
	if resultOf(t, post(r.as(self), "/admin/rbac/_assign", url.Values{"user_id": {self.id}, "roles": {"admin,editor"}})) != "roles-saved" {
		t.Fatal("self-assign keeping admin failed")
	}
	if resultOf(t, post(r.as(roleUser{id: "admin-2", roles: []string{"admin"}}), "/admin/rbac/_assign", url.Values{"user_id": {self.id}, "roles": {"editor"}})) != "roles-saved" {
		t.Fatal("other admin removal failed")
	}
}

func TestRevokeRefusesOwnLastPermission(t *testing.T) {
	r := newRBACEnv(t, Config{})
	ctx := context.Background()
	r.policy.Revoke("admin", access.Wildcard)
	_ = r.policy.Grant("admin", "posts:read", "queue:read")
	mustNoErr(t, r.store.LoadInto(ctx, r.policy))
	stored, _, err := r.mgr.UserStore().FindByEmail(ctx, "admin@example.com")
	mustNoErr(t, err)
	self := roleUser{id: stored.GetID(), roles: []string{"admin"}}
	grid := url.Values{"role": {"admin"}, "permission": {"posts:read", "queue:read"}, "grant": {"0:0"}}
	if resultOf(t, post(r.as(self), "/admin/rbac/_permissions", grid)) != "own-permission-refused" || !canAs(r.policy, "admin", "queue:read") {
		t.Fatal("own last permission revoke refusal failed")
	}
	mustNoErr(t, r.store.LoadInto(ctx, r.policy))
	if !canAs(r.policy, "admin", "queue:read") || !slices.Equal(r.auditOps("access"), []string{"revoke-refused"}) {
		t.Fatal("refused revoke left tombstone or bad audit")
	}
	_ = r.policy.Grant("support", "queue:read")
	if resultOf(t, post(r.as(roleUser{id: self.id, roles: []string{"admin", "support"}}), "/admin/rbac/_permissions", grid)) != "permissions-saved" {
		t.Fatal("covered revoke failed")
	}
}

func TestRBACRefusesUnstorableNames(t *testing.T) {
	for _, op := range []string{"_grant", "_permissions"} {
		for _, field := range []string{"role", "permission"} {
			for _, invalid := range []string{"prefix\x00suffix", "invalid\xff", "truncated\xc3"} {
				t.Run(op+"/"+field+"/"+url.QueryEscape(invalid), func(t *testing.T) { checkRBACUnstorable(t, op, field, invalid) })
			}
		}
	}
	w := newRBACEnv(t, Config{})
	rr := rpc(w.as(theAdmin), "/admin/rbac/_grant", map[string]any{"role": "new\x00role", "permission": "posts:read"})
	mustStatus(t, rr, http.StatusBadRequest)
	var refusal struct{ Fields map[string]string `json:"fields"` }
	if err := json.Unmarshal(rr.Body.Bytes(), &refusal); err != nil || refusal.Fields["role"] == "" {
		t.Errorf("RPC missing keyed role refusal")
	}
	for _, invalid := range []string{"role\x00suffix", "bad\xff", "short\xc3"} {
		before := w.rolesOf(w.editor.GetID())
		if resultOf(t, post(w.as(theAdmin), "/admin/rbac/_assign", url.Values{"user_id": {w.editor.GetID()}, "roles": {"support", invalid}})) != "bad-input" || !reflect.DeepEqual(before, w.rolesOf(w.editor.GetID())) {
			t.Errorf("accepted unstorable role %q", invalid)
		}
	}
}

func checkRBACUnstorable(t *testing.T, op, field, invalid string) {
	w := newRBACEnv(t, Config{})
	before := w.policy.Snapshot()
	vals := url.Values{"role": {"editor"}, "permission": {"posts:read"}}
	if op == "_permissions" {
		vals["role"], vals["permission"] = []string{"editor", "support"}, []string{"posts:read", "queue:read"}
	}
	vals[field][len(vals[field])-1] = invalid
	if resultOf(t, post(w.as(theAdmin), "/admin/rbac/"+op, vals)) != "bad-input" || !reflect.DeepEqual(before, w.policy.Snapshot()) || len(w.auditOps("access")) != 0 {
		t.Errorf("accepted unstorable %s", field)
	}
}

type assignLookupStore struct {
	auth.UserStore
	lookups int
}

func (s *assignLookupStore) FindByID(ctx context.Context, id string) (auth.User, error) {
	s.lookups++
	if !textsafe.Storable(id) {
		return nil, errors.New("unstorable identifier reached storage")
	}
	return s.UserStore.FindByID(ctx, id)
}

func TestAssignRefusesUnstorableID(t *testing.T) {
	w := newRBACEnv(t, Config{})
	store := &assignLookupStore{UserStore: w.mgr.UserStore()}
	w.mgr.SetUserStore(store)
	before := w.rolesOf(w.editor.GetID())
	for _, invalid := range []string{"id\x00tail", "id\xff", "id\xe2\x82"} {
		lookups := store.lookups
		if resultOf(t, post(w.as(theAdmin), "/admin/rbac/_assign", url.Values{"user_id": {invalid}, "roles": {"support"}})) != "bad-input" {
			t.Errorf("id %q not bad-input", invalid)
		}
		if invalid == "id\x00tail" {
			rr := rpc(w.as(theAdmin), "/admin/rbac/_assign", map[string]any{"user_id": invalid, "roles": "support"})
			var refusal struct{ Fields map[string]string `json:"fields"` }
			if err := json.Unmarshal(rr.Body.Bytes(), &refusal); err != nil || rr.Code != http.StatusBadRequest || refusal.Fields["user_id"] == "" {
				t.Errorf("RPC user_id 400 mismatch")
			}
		}
		if store.lookups != lookups {
			t.Error("unstorable id reached FindByID")
		}
	}
	if !reflect.DeepEqual(before, w.rolesOf(w.editor.GetID())) || len(w.auditOps("access")) != 0 {
		t.Error("invalid id mutated roles/audit")
	}
}

var userRowRe = regexp.MustCompile(`<tr id="[^"]+" role="row"><td data-label="User" role="cell">([^<]+)</td>`)

func usersShown(body string) []string {
	var out []string
	for _, m := range userRowRe.FindAllStringSubmatch(body, -1) {
		out = append(out, m[1])
	}
	return out
}

func TestUsersHugePageOffsetStays(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/admin/rbac/users?limit=500&p=9223372036854775807", nil)
	if opts, _ := listUsersOpts(r.URL.Query()); opts.Offset < 0 {
		t.Errorf("negative offset %d", opts.Offset)
	}
}

func TestUsersPageClampsLimit(t *testing.T) {
	opts, page := listUsersOpts(httptest.NewRequest(http.MethodGet, "/admin/rbac/users?limit=501&p=2", nil).URL.Query())
	if opts.Limit != 500 || opts.Offset != 500 || page != 2 {
		t.Errorf("paging = %+v page=%d", opts, page)
	}
}

func TestUsersPagePagesAccounts(t *testing.T) {
	r := newRBACEnv(t, Config{})
	lister := r.mgr.UserStore().(interface {
		CreateUser(context.Context, string, string, []string) (auth.User, error)
	})
	for _, email := range []string{"c@example.com", "d@example.com", "e@example.com"} {
		_, err := lister.CreateUser(context.Background(), email, "$2a$10$hash", nil)
		mustNoErr(t, err)
	}
	var seen []string
	for _, c := range []struct {
		query string
		n     int
	}{{"limit=2", 2}, {"limit=2&p=2", 2}, {"limit=2&p=3", 1}} {
		got := usersShown(get(r.as(theAdmin), "/admin/rbac/users?"+c.query).Body.String())
		if len(got) != c.n {
			t.Errorf("%s shows %v", c.query, got)
		}
		seen = append(seen, got...)
	}
	slices.Sort(seen)
	if !slices.Equal(seen, []string{"admin@example.com", "c@example.com", "d@example.com", "e@example.com", "editor@example.com"}) {
		t.Errorf("seen = %v", seen)
	}
	last := usersShown(get(r.as(theAdmin), "/admin/rbac/users?limit=2&p=3").Body.String())
	for _, p := range []string{"99", "9223372036854775807"} {
		if !slices.Equal(usersShown(get(r.as(theAdmin), "/admin/rbac/users?limit=2&p="+p).Body.String()), last) {
			t.Errorf("page %s mismatch", p)
		}
	}
	link := regexp.MustCompile(`<a[^>]*href="([^"]*)"[^>]*>3</a>`).FindStringSubmatch(get(r.as(theAdmin), "/admin/rbac/users?limit=2").Body.String())
	if link == nil {
		t.Fatal("missing page 3 link")
	}
	mustContain(t, html.UnescapeString(link[1]), "limit=2", "p=3")
}

func TestUsersLimitIsBounded(t *testing.T) {
	for raw, want := range map[string]int{"": usersPageSize, "0": usersPageSize, "501": 500, "500": 500, "7": 7} {
		if opts, _ := listUsersOpts(url.Values{"limit": {raw}}); opts.Limit != want {
			t.Errorf("?limit=%s = %d, want %d", raw, opts.Limit, want)
		}
	}
}
