package admin

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/framework/access"
)

// rbacEnv is an admin with a policy (admin holds Wildcard, editor
// posts:read), a grant store, and two users.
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
		if err := r.store.EnsureSchema(ctx); err != nil {
			t.Fatal(err)
		}
		users := auth.NewEntityUserStore(x.db, "users")
		if err := users.EnsureSchema(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := users.CreateUser(ctx, "admin@example.com", "$2a$10$hash", []string{"admin"}); err != nil {
			t.Fatal(err)
		}
		ed, err := users.CreateUser(ctx, "editor@example.com", "$2a$10$hash", []string{"editor"})
		if err != nil {
			t.Fatal(err)
		}
		r.editor = ed
		r.mgr = auth.New(auth.AuthConfig{JWTSecret: "test-secret", UserStore: users})
		c.Policy, c.GrantStore, c.Auth = r.policy, r.store, r.mgr
	})
	return r
}

func (r *rbacEnv) rolesOf(id string) []string {
	r.t.Helper()
	u, err := r.mgr.UserStore().FindByID(context.Background(), id)
	if err != nil {
		r.t.Fatal(err)
	}
	return u.GetRoles()
}

func canAs(p *access.RolePolicy, role string, perm access.Permission) bool {
	return access.Can(access.WithRoles(access.WithPolicy(context.Background(), p), []string{role}), perm)
}

func TestRolesPageListsGrants(t *testing.T) {
	r := newRBACEnv(t, Config{})
	body := get(r.as(theAdmin), "/admin/rbac/roles").Body.String()
	for _, want := range []string{"editor", "posts:read", `action="/admin/rbac/_grant"`, `action="/admin/rbac/_permissions"`} {
		if !strings.Contains(body, want) {
			t.Errorf("roles page lacks %q", want)
		}
	}
}

// The grid is a box per role and permission: checked where the role
// holds it, Wildcard's column checked and locked and never posted.
func TestRolesGridMarksHeldPermissions(t *testing.T) {
	r := newRBACEnv(t, Config{})
	body := get(r.as(theAdmin), "/admin/rbac/roles").Body.String()
	input := func(id string) string {
		m := regexp.MustCompile(`<input[^>]*id="` + id + `"[^>]*>`).FindString(body)
		if m == "" {
			t.Fatalf("no box %s", id)
		}
		return m
	}
	// Roles sort admin, editor, support; rows posts:read, queue:read.
	if in := input("admin-grant-0-0"); !strings.Contains(in, "checked") || !strings.Contains(in, "disabled") || strings.Contains(in, "value=") {
		t.Errorf("a Wildcard box is not checked, locked and unposted: %s", in)
	}
	if in := input("admin-grant-1-0"); !strings.Contains(in, "checked") || strings.Contains(in, "disabled") || !strings.Contains(in, `value="0:0"`) {
		t.Errorf("editor's posts:read box = %s", in)
	}
	if in := input("admin-grant-1-1"); strings.Contains(in, "checked") || !strings.Contains(in, `value="0:1"`) {
		t.Errorf("editor's queue:read box = %s", in)
	}
	if !strings.Contains(body, `aria-label="editor holds posts:read"`) && !strings.Contains(body, ">editor holds posts:read<") {
		t.Error("a box does not say whose permission it is")
	}
	for _, hidden := range []string{`name="role" type="hidden" value="editor"`, `name="role" type="hidden" value="support"`, `name="permission" type="hidden" value="queue:read"`} {
		if !strings.Contains(body, hidden) {
			t.Errorf("the grid does not post %s", hidden)
		}
	}
	if strings.Contains(body, `name="role" type="hidden" value="admin"`) {
		t.Error("the grid posts the Wildcard role")
	}
}

// Without a GrantStore the grid is read-only: every box locked, no save.
func TestRolesGridReadOnlyWithoutStore(t *testing.T) {
	r := newRBACEnv(t, Config{})
	r.b.cfg.GrantStore = nil
	body := get(r.as(theAdmin), "/admin/rbac/roles").Body.String()
	if strings.Contains(body, "/rbac/_permissions") || strings.Contains(body, "/rbac/_grant") {
		t.Error("a read-only grid offers a save")
	}
	for _, in := range regexp.MustCompile(`<input[^>]*name="grant"[^>]*>`).FindAllString(body, -1) {
		if !strings.Contains(in, "disabled") {
			t.Errorf("a read-only box is live: %s", in)
		}
	}
}

func TestRolesPageOffersDeclaredCapabilities(t *testing.T) {
	r := newRBACEnv(t, Config{})
	free := get(r.as(theAdmin), "/admin/rbac/roles").Body.String()
	if !strings.Contains(free, `name="permission"`) || strings.Contains(free, `<select`) {
		t.Fatal("with no declared capabilities the grant field is not free text")
	}
	r.policy.Register("posts:read", "posts:write")
	_ = r.store.Grant(context.Background(), "editor", "legacy:dead")
	body := get(r.as(theAdmin), "/admin/rbac/roles").Body.String()
	if !strings.Contains(body, `<select`) || !strings.Contains(body, `value="posts:write"`) {
		t.Error("declared capabilities are not offered as a choice")
	}
	if !strings.Contains(body, "legacy:dead") || !strings.Contains(body, "Not declared") {
		t.Error("an undeclared grant is not flagged")
	}
}

func TestGrantUpdatesPolicyAndAudits(t *testing.T) {
	r := newRBACEnv(t, Config{})
	if got := resultOf(t, post(r.as(theAdmin), "/admin/rbac/_grant", url.Values{"role": {"editor"}, "permission": {"posts:write"}})); got != "granted" {
		t.Fatalf("result = %q", got)
	}
	if !canAs(r.policy, "editor", "posts:write") {
		t.Fatal("the grant did not reach the live policy")
	}
	var actor, record string
	if err := r.db.QueryRow(`SELECT actor_id, record_id FROM audit_log WHERE entity = 'access' AND op = 'grant'`).Scan(&actor, &record); err != nil {
		t.Fatalf("no grant audit row: %v", err)
	}
	if actor != theAdmin.id || record != "editor" {
		t.Fatalf("audit = %s/%s", actor, record)
	}
}

// A grid save grants and revokes the shown boxes that changed and
// leaves the rest: a Wildcard role, an unshown permission, an unchanged
// box.
func TestPermissionsSaveAppliesChangedBoxes(t *testing.T) {
	r := newRBACEnv(t, Config{})
	// A Wildcard role's exact grants stay too, though its boxes posted
	// unchecked.
	_ = r.policy.Grant("admin", "posts:write")
	vals := url.Values{
		"role":       {"editor", "admin"},
		"permission": {"posts:read", "posts:write"},
		"grant":      {"0:1"},
	}
	if got := resultOf(t, post(r.as(theAdmin), "/admin/rbac/_permissions", vals)); got != "permissions-saved" {
		t.Fatalf("result = %q", got)
	}
	if canAs(r.policy, "editor", "posts:read") || !canAs(r.policy, "editor", "posts:write") {
		t.Fatalf("editor = %v, want [posts:write]", r.policy.PermissionsOf("editor"))
	}
	if got := r.policy.PermissionsOf("admin"); !slices.Equal(got, []access.Permission{access.Wildcard, "posts:write"}) {
		t.Errorf("the Wildcard role changed: %v", got)
	}
	if !canAs(r.policy, "support", "queue:read") {
		t.Error("an unshown role lost its grant")
	}
	if ops := r.auditOps("access"); !slices.Equal(ops, []string{"revoke", "grant"}) {
		t.Fatalf("audit ops = %v", ops)
	}
	// The same boxes again change nothing and audit nothing.
	if got := resultOf(t, post(r.as(theAdmin), "/admin/rbac/_permissions", vals)); got != "permissions-saved" {
		t.Fatalf("repeat result = %q", got)
	}
	if ops := r.auditOps("access"); len(ops) != 2 {
		t.Errorf("an unchanged save audited %v", ops)
	}
}

func TestPermissionsSaveRefusesBadInput(t *testing.T) {
	r := newRBACEnv(t, Config{})
	for _, vals := range []url.Values{
		{"permission": {"posts:read"}},
		{"role": {"editor"}},
		{"role": {"editor", "editor"}, "permission": {"posts:read"}},
		{"role": {"editor", " "}, "permission": {"posts:read"}},
		{"role": {"editor"}, "permission": {"posts:read"}, "grant": {"1:0"}},
		{"role": {"editor"}, "permission": {"posts:read"}, "grant": {"0:-1"}},
		{"role": {"editor"}, "permission": {"posts:read"}, "grant": {"0"}},
		{"role": {"editor"}, "permission": {"posts:read"}, "grant": {"a:b"}},
	} {
		if got := resultOf(t, post(r.as(theAdmin), "/admin/rbac/_permissions", vals)); got != "bad-input" {
			t.Errorf("%v: result = %q, want bad-input", vals, got)
		}
	}
	// 100 roles by 101 permissions passes the cell cap in a small body.
	many := url.Values{}
	for i := range 100 {
		many.Add("role", "r"+strconv.Itoa(i))
	}
	for i := range maxGridCells/100 + 1 {
		many.Add("permission", "p:"+strconv.Itoa(i))
	}
	if got := resultOf(t, post(r.as(theAdmin), "/admin/rbac/_permissions", many)); got != "bad-input" {
		t.Errorf("a grid past the cell cap = %q", got)
	}
	if !canAs(r.policy, "editor", "posts:read") {
		t.Error("a refused save revoked a permission")
	}
}

func TestGrantRefusesBadInput(t *testing.T) {
	r := newRBACEnv(t, Config{})
	for _, vals := range []url.Values{{"role": {"editor"}}, {"permission": {"x:y"}}, {"role": {" "}, "permission": {"x:y"}}} {
		if got := resultOf(t, post(r.as(theAdmin), "/admin/rbac/_grant", vals)); got != "bad-input" {
			t.Errorf("%v: result = %q, want bad-input", vals, got)
		}
	}
	if rr := rpc(r.as(theAdmin), "/admin/rbac/_grant", map[string]any{"role": 7, "permission": "x:y"}); rr.Code != http.StatusBadRequest {
		t.Errorf("a non-string RPC field = %d, want 400", rr.Code)
	}
	// Any non-string value refuses the post, not only one the op reads.
	extra := map[string]any{"role": "editor", "permission": "posts:write", "note": map[string]any{"x": 1}}
	if rr := rpc(r.as(theAdmin), "/admin/rbac/_grant", extra); rr.Code != http.StatusBadRequest {
		t.Errorf("an object-valued RPC field = %d, want 400", rr.Code)
	}
	if canAs(r.policy, "editor", "posts:write") {
		t.Error("a refused post granted the permission")
	}
}

func TestGrantStrictTypoIsRefused(t *testing.T) {
	r := newRBACEnv(t, Config{})
	r.policy.StrictCapabilities()
	r.policy.Register("teams:admin")
	rr := rpc(r.as(theAdmin), "/admin/rbac/_grant", map[string]any{"role": "editor", "permission": "temas:admin"})
	if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "not one the app declares") {
		t.Fatalf("strict typo = %d %s", rr.Code, rr.Body.String())
	}
}

// A grant inside a wildcard revocation is a refusal the page names, not
// a server failure (2026-10-27 D22).
func TestGrantUnderWildcardRevokeIsRefused(t *testing.T) {
	r := newRBACEnv(t, Config{})
	r.policy.Register("teams:read", "teams:write")
	if err := r.store.Revoke(context.Background(), "editor", "teams:*"); err != nil {
		t.Fatal(err)
	}
	rr := rpc(r.as(theAdmin), "/admin/rbac/_grant", map[string]any{"role": "editor", "permission": "teams:read"})
	if rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), "wildcard revocation") {
		t.Fatalf("grant under teams:* revoke = %d %s", rr.Code, rr.Body.String())
	}
	if canAs(r.policy, "editor", "teams:read") {
		t.Fatal("the refused grant reached the live policy")
	}
	// A grid save holding the same grant is refused whole: the revoke
	// shown before it is not applied either.
	vals := url.Values{"role": {"editor"}, "permission": {"posts:read", "teams:read"}, "grant": {"0:1"}}
	if got := resultOf(t, post(r.as(theAdmin), "/admin/rbac/_permissions", vals)); got != "revoked-by-wildcard" {
		t.Fatalf("grid save result = %q", got)
	}
	if !canAs(r.policy, "editor", "posts:read") {
		t.Fatal("the refused grid save applied its revoke")
	}
	if ops := r.auditOps("access"); len(ops) != 0 {
		t.Fatalf("the refused save audited %v", ops)
	}
}

// A caller may grant or revoke only a permission its own roles hold, and
// a refusal is audited with the permission it asked for.
func TestGrantRevokeRequireCallerTier(t *testing.T) {
	r := newRBACEnv(t, Config{AdminRole: "support"})
	support := roleUser{id: "sup-1", roles: []string{"support"}}
	grant := func(path, perm string) *http.Response {
		return rpc(r.as(support), "/admin/rbac/"+path, map[string]any{"role": "support", "permission": perm}).Result()
	}
	if c := grant("_grant", "queue:read").StatusCode; c != http.StatusNoContent {
		t.Fatalf("granting a held permission = %d", c)
	}
	for _, perm := range []string{string(access.Wildcard), "users:delete"} {
		if c := grant("_grant", perm).StatusCode; c != http.StatusForbidden {
			t.Errorf("SECURITY: support granted %q: %d", perm, c)
		}
	}
	if slices.Contains(r.policy.PermissionsOf("support"), access.Wildcard) {
		t.Fatal("SECURITY: support holds Wildcard")
	}
	revoke := rpc(r.as(support), "/admin/rbac/_permissions", map[string]any{"role": "editor", "permission": "posts:read"}).Result()
	if revoke.StatusCode != http.StatusForbidden || !canAs(r.policy, "editor", "posts:read") {
		t.Errorf("SECURITY: support revoked a permission outside its tier: %d", revoke.StatusCode)
	}
	// One box outside the tier refuses the whole save, before any write.
	mixed := rpc(r.as(support), "/admin/rbac/_permissions", map[string]any{
		"role": "editor", "permission": []any{"queue:read", "users:delete"}, "grant": []any{"0:0", "0:1"}}).Result()
	if mixed.StatusCode != http.StatusForbidden || canAs(r.policy, "editor", "queue:read") {
		t.Errorf("SECURITY: a save with one refused box wrote the others: %d", mixed.StatusCode)
	}
	refused := 0
	for _, op := range r.auditOps("access") {
		if strings.HasSuffix(op, "-refused") {
			refused++
		}
	}
	if refused != 4 {
		t.Errorf("audited %d refusals, want 4: %v", refused, r.auditOps("access"))
	}
}

func TestTierIgnoresContextRoles(t *testing.T) {
	r := newRBACEnv(t, Config{AdminRole: "support"})
	support := roleUser{id: "sup-1", roles: []string{"support"}}
	inner := r.as(support)
	h := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		inner.ServeHTTP(w, req.WithContext(access.WithRoles(req.Context(), []string{"admin"})))
	})
	if c := rpc(h, "/admin/rbac/_grant", map[string]any{"role": "support", "permission": string(access.Wildcard)}).Code; c != http.StatusForbidden {
		t.Errorf("SECURITY: context roles let support grant Wildcard: %d", c)
	}
	fresh, err := r.mgr.UserStore().CreateUser(context.Background(), "ctx@example.com", "$2a$10$hash", nil)
	if err != nil {
		t.Fatal(err)
	}
	if c := rpc(h, "/admin/rbac/_assign", map[string]any{"user_id": fresh.GetID(), "roles": "user,admin"}).Code; c != http.StatusForbidden {
		t.Errorf("SECURITY: context roles let support assign admin: %d", c)
	}
	if slices.Contains(r.policy.PermissionsOf("support"), access.Wildcard) || slices.Contains(r.rolesOf(fresh.GetID()), "admin") {
		t.Fatal("SECURITY: a refused change was written")
	}
}

func TestUsersPageListsRoles(t *testing.T) {
	var asked []string
	r := newRBACEnv(t, Config{EffectiveRoles: func(_ context.Context, id string) []access.RoleWithOrigin {
		asked = append(asked, id)
		return []access.RoleWithOrigin{{Role: "org-admin", Origin: "resolved"}}
	}})
	body := get(r.as(theAdmin), "/admin/rbac/users").Body.String()
	for _, want := range []string{"editor@example.com", "editor (direct)", "org-admin (resolved)", `action="/admin/rbac/_assign"`} {
		if !strings.Contains(body, want) {
			t.Errorf("users page lacks %q", want)
		}
	}
	if len(asked) == 0 {
		t.Error("EffectiveRoles was never asked")
	}
	// The form sits behind the row's Edit roles dropdown, so the held
	// roles show once.
	edit := regexp.MustCompile(`<details[^>]*id="admin-roles-edit-[^"]+"[^>]*>\s*<summary[^>]*>[\s\S]*?Edit roles[\s\S]*?action="/admin/rbac/_assign"`)
	if !edit.MatchString(body) {
		t.Error("the roles form is not inside an Edit roles dropdown")
	}
	plain := newRBACEnv(t, Config{})
	if body := get(plain.as(theAdmin), "/admin/rbac/users").Body.String(); strings.Contains(body, "(direct)") {
		t.Error("roles carry an origin without EffectiveRoles")
	}
}

func TestAssignSetsRoles(t *testing.T) {
	r := newRBACEnv(t, Config{})
	id := r.editor.GetID()
	// The multi-select sends one value per role; text sends a comma list.
	vals := url.Values{"user_id": {id}, "selected_roles": {"editor"}, "roles": {"support,editor"}}
	if got := resultOf(t, post(r.as(theAdmin), "/admin/rbac/_assign", vals)); got != "roles-saved" {
		t.Fatalf("result = %q", got)
	}
	if got := r.rolesOf(id); !slices.Equal(got, []string{"editor", "support"}) {
		t.Fatalf("roles = %v", got)
	}
	if got := resultOf(t, post(r.as(theAdmin), "/admin/rbac/_assign", url.Values{"user_id": {id}})); got != "roles-saved" {
		t.Fatalf("clear result = %q", got)
	}
	if got := r.rolesOf(id); len(got) != 0 {
		t.Fatalf("roles after clear = %v", got)
	}
	if ops := r.auditOps("access"); !slices.Equal(ops, []string{"assign-roles", "assign-roles"}) {
		t.Fatalf("audit ops = %v", ops)
	}
	if got := resultOf(t, post(r.as(theAdmin), "/admin/rbac/_assign", url.Values{"roles": {"editor"}})); got != "bad-input" {
		t.Fatalf("no user_id result = %q", got)
	}
}

func TestAssignKeepsCommaInRoleCheckbox(t *testing.T) {
	r := newRBACEnv(t, Config{})
	const role = "billing,read"
	u, err := r.mgr.UserStore().CreateUser(context.Background(), "billing@example.com", "$2a$10$hash", []string{role})
	if err != nil {
		t.Fatal(err)
	}
	h := r.as(theAdmin)
	body := get(h, "/admin/rbac/users").Body.String()
	checkbox := regexp.MustCompile(`<input[^>]*value="billing,read"[^>]*>`).FindString(body)
	field := regexp.MustCompile(`\bname="([^"]+)"`).FindStringSubmatch(checkbox)
	if field == nil || !strings.Contains(checkbox, `type="checkbox"`) || !strings.Contains(checkbox, " checked") {
		t.Fatal("the stored role has no checked checkbox")
	}
	vals := url.Values{"user_id": {u.GetID()}, field[1]: {role}}
	if got := resultOf(t, post(h, "/admin/rbac/_assign", vals)); got != "roles-saved" {
		t.Fatalf("save checked role = %q", got)
	}
	if got := r.rolesOf(u.GetID()); !slices.Equal(got, []string{role}) {
		t.Errorf("saved roles = %q, want one role %q", got, role)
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
			if err := r.mgr.SetUserRoles(context.Background(), id, c.before); err != nil {
				t.Fatal(err)
			}
			h := r.asAdminDeciding(func(p access.Permission) access.Decision {
				if p == "posts:read" {
					return access.DecisionDeny
				}
				return access.DecisionAbstain
			})
			c.data["user_id"] = id
			if rr := rpc(h, "/admin/rbac/"+c.path, c.data); rr.Code != http.StatusForbidden {
				t.Errorf("%s with denied permission = %d, want 403", c.name, rr.Code)
			}
			if got := r.rolesOf(id); !slices.Equal(got, c.before) {
				t.Errorf("roles changed from %v to %v", c.before, got)
			}
			if canAs(r.policy, "support", "posts:read") || !canAs(r.policy, "editor", "posts:read") {
				t.Error("the denied permission change reached the policy")
			}
		})
	}
}

// asAdminDeciding serves the admin as theAdmin with decide as the
// request's access.Decider.
func (r *rbacEnv) asAdminDeciding(decide func(access.Permission) access.Decision) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		ctx := access.WithDecider(req.Context(), func(_ context.Context, _ []string, p access.Permission, _ access.Ref) access.Decision {
			return decide(p)
		})
		r.as(theAdmin).ServeHTTP(w, req.WithContext(ctx))
	})
}

// voteOnWildcard casts vote on "*", denies posts:read and abstains on
// everything else.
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

// wildcardVotes are the Decider's votes on "*" and the status a change
// that moves "*" answers under each.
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
		name   string
		before []string
		after  []string
	}{
		{name: "assign", before: nil, after: []string{wildcardRole}},
		{name: "remove", before: []string{wildcardRole}, after: nil},
	} {
		for _, decision := range wildcardVotes {
			t.Run(change.name+"/"+decision.name, func(t *testing.T) {
				r := newRBACEnv(t, Config{})
				if err := r.policy.Grant(wildcardRole, access.Wildcard); err != nil {
					t.Fatal(err)
				}
				id := r.editor.GetID()
				if err := r.mgr.SetUserRoles(t.Context(), id, change.before); err != nil {
					t.Fatal(err)
				}
				h := r.asAdminDeciding(voteOnWildcard(decision.vote))
				rr := rpc(h, "/admin/rbac/_assign", map[string]any{"user_id": id, "roles": strings.Join(change.after, ",")})
				if rr.Code != decision.want {
					t.Errorf("status = %d, want %d, body = %s", rr.Code, decision.want, rr.Body)
				}
				want := change.before
				if decision.vote == access.DecisionAllow {
					want = change.after
				}
				if got := r.rolesOf(id); !slices.Equal(got, want) {
					t.Errorf("roles = %v, want %v", got, want)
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
		{"/admin/rbac/_grant", map[string]any{"role": "support", "permission": "*"}},
		{"/admin/rbac/_permissions", map[string]any{"role": "support", "permission": []any{"queue:read", "*"}, "grant": []any{"0:0", "0:1"}}},
	} {
		for _, decision := range wildcardVotes {
			t.Run(route.path+"/"+decision.name, func(t *testing.T) {
				r := newRBACEnv(t, Config{})
				h := r.asAdminDeciding(voteOnWildcard(decision.vote))
				rr := rpc(h, route.path, route.fields)
				if rr.Code != decision.want {
					t.Errorf("status = %d, want %d, body = %s", rr.Code, decision.want, rr.Body)
				}
				granted := slices.Contains(r.policy.PermissionsOf("support"), access.Wildcard)
				if granted != (decision.vote == access.DecisionAllow) {
					t.Errorf("support holds * = %v after a %s vote", granted, decision.name)
				}
			})
		}
	}
}

func TestRoleAssignmentConflictsWithInterveningRevocation(t *testing.T) {
	r := newRBACEnv(t, Config{AdminRole: "support"})
	targetID := r.editor.GetID()
	if err := r.mgr.SetUserRoles(t.Context(), targetID, []string{"admin"}); err != nil {
		t.Fatal(err)
	}
	support := roleUser{id: "support-1", roles: []string{"support"}}
	operator := roleUser{id: theAdmin.id, roles: []string{"admin", "support"}}
	revoked := false
	h := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		ctx := access.WithDecider(req.Context(), func(_ context.Context, _ []string, p access.Permission, _ access.Ref) access.Decision {
			if p == "queue:read" && !revoked {
				rr := rpc(r.as(operator), "/admin/rbac/_assign", map[string]any{"user_id": targetID, "roles": ""})
				if rr.Code != http.StatusNoContent {
					t.Fatalf("intervening revocation = %d, %s", rr.Code, rr.Body)
				}
				revoked = true
			}
			return access.DecisionAbstain
		})
		r.as(support).ServeHTTP(w, req.WithContext(ctx))
	})
	rr := rpc(h, "/admin/rbac/_assign", map[string]any{"user_id": targetID, "roles": "admin,support"})
	if !revoked {
		t.Fatal("revocation never ran")
	}
	if rr.Code != http.StatusConflict {
		t.Errorf("stale assignment = %d, want 409, body = %s", rr.Code, rr.Body)
	}
	if got := r.rolesOf(targetID); len(got) != 0 {
		t.Errorf("stale assignment left roles %v, want none", got)
	}
	if got := r.auditOps("access"); !slices.Equal(got, []string{"assign-roles"}) {
		t.Errorf("audit ops = %v, want one successful revocation", got)
	}
}

// The submitted id is a key, used exactly: " u1 " names a different
// account from "u1" (2026-10-27 A42).
func TestAssignKeepsPaddedUserID(t *testing.T) {
	r := newRBACEnv(t, Config{})
	id := r.editor.GetID()
	before := r.rolesOf(id)
	post(r.as(theAdmin), "/admin/rbac/_assign", url.Values{"user_id": {" " + id + " "}, "roles": {"support"}})
	if got := r.rolesOf(id); !slices.Equal(got, before) {
		t.Fatalf("roles of %q changed from %v to %v by a padded id", id, before, got)
	}
	if got := resultOf(t, post(r.as(theAdmin), "/admin/rbac/_assign", url.Values{"user_id": {"  "}, "roles": {"editor"}})); got != "bad-input" {
		t.Fatalf("blank user_id result = %q", got)
	}
}

// A caller may assign only roles its tier covers: a sub-admin cannot
// write the top role onto any account, its own included.
func TestAssignRequiresCallerTier(t *testing.T) {
	r := newRBACEnv(t, Config{AdminRole: "support"})
	support := roleUser{id: "sup-1", roles: []string{"support"}}
	fresh, err := r.mgr.UserStore().CreateUser(context.Background(), "fresh@example.com", "$2a$10$hash", nil)
	if err != nil {
		t.Fatal(err)
	}
	id := fresh.GetID()
	// A new account holds the default "user" role, which it keeps.
	if rr := rpc(r.as(support), "/admin/rbac/_assign", map[string]any{"user_id": id, "roles": "user,support"}); rr.Code != http.StatusNoContent {
		t.Fatalf("a held role = %d", rr.Code)
	}
	for _, roles := range []any{"user,support,admin", []any{"user", "support", "editor"}} {
		if rr := rpc(r.as(support), "/admin/rbac/_assign", map[string]any{"user_id": id, "roles": roles}); rr.Code != http.StatusForbidden {
			t.Errorf("SECURITY: support assigned %v: %d", roles, rr.Code)
		}
	}
	if got := r.rolesOf(id); !slices.Equal(got, []string{"user", "support"}) {
		t.Fatalf("SECURITY: roles = %v, want [user support]", got)
	}
	if ops := r.auditOps("access"); !slices.Equal(ops, []string{"assign-roles", "assign-roles-refused", "assign-roles-refused"}) {
		t.Fatalf("audit ops = %v", ops)
	}
}

// wildSupport passes a support-role gate and holds the wildcard.
var wildSupport = roleUser{id: "top-1", roles: []string{"support", "admin"}}

// A lower tier cannot take away a role it could not grant: stripping the
// editor's role, or demoting the top admin to its own tier, is refused
// and changes nothing (2026-10-27 A4).
func TestAssignRefusesStrippingHigherRoles(t *testing.T) {
	r := newRBACEnv(t, Config{AdminRole: "support"})
	support := roleUser{id: "sup-1", roles: []string{"support"}}
	top, _, err := r.mgr.UserStore().FindByEmail(context.Background(), "admin@example.com")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		id, roles string
		want      []string
	}{{r.editor.GetID(), "", []string{"editor"}}, {top.GetID(), "support", []string{"admin"}}} {
		if rr := rpc(r.as(support), "/admin/rbac/_assign", map[string]any{"user_id": c.id, "roles": c.roles}); rr.Code != http.StatusForbidden {
			t.Errorf("SECURITY: support set %s to %q: %d", c.id, c.roles, rr.Code)
		}
		if got := r.rolesOf(c.id); !slices.Equal(got, c.want) {
			t.Errorf("SECURITY: roles of %s = %v, want %v", c.id, got, c.want)
		}
	}
	if rr := rpc(r.as(wildSupport), "/admin/rbac/_assign", map[string]any{"user_id": r.editor.GetID(), "roles": ""}); rr.Code != http.StatusNoContent {
		t.Errorf("the top admin clearing the editor's roles = %d", rr.Code)
	}
	if rr := rpc(r.as(wildSupport), "/admin/rbac/_assign", map[string]any{"user_id": "nobody", "roles": "support"}); rr.Code != http.StatusBadRequest {
		t.Errorf("an unknown account = %d, want 400", rr.Code)
	}
}

// A role the policy grants nothing, or does not know, is checked by name
// (auth.RequireRole), so only a caller holding it or the wildcard may
// assign it (2026-10-27 A21).
func TestAssignRefusesPermissionlessRole(t *testing.T) {
	r := newRBACEnv(t, Config{AdminRole: "support"})
	support := roleUser{id: "sup-1", roles: []string{"support"}}
	_ = r.policy.Grant("auditor")
	fresh, err := r.mgr.UserStore().CreateUser(context.Background(), "fresh@example.com", "$2a$10$hash", []string{"support"})
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"billing-admin", "auditor"} {
		if rr := rpc(r.as(support), "/admin/rbac/_assign", map[string]any{"user_id": fresh.GetID(), "roles": "support," + role}); rr.Code != http.StatusForbidden {
			t.Errorf("SECURITY: support assigned %q: %d", role, rr.Code)
		}
	}
	if got := r.rolesOf(fresh.GetID()); !slices.Equal(got, []string{"support"}) {
		t.Errorf("SECURITY: roles = %v, want [support]", got)
	}
	if rr := rpc(r.as(wildSupport), "/admin/rbac/_assign", map[string]any{"user_id": fresh.GetID(), "roles": "support,billing-admin"}); rr.Code != http.StatusNoContent {
		t.Errorf("the wildcard admin assigning a by-name role = %d", rr.Code)
	}
}

func TestRBACUnwiredHasNoPages(t *testing.T) {
	x := setup(t, nil, Config{}, nil)
	for _, p := range []string{"/admin/rbac/roles", "/admin/rbac/users"} {
		if rr := get(x.as(theAdmin), p); rr.Code != http.StatusNotFound {
			t.Errorf("unwired %s = %d, want 404", p, rr.Code)
		}
	}
	for _, p := range []string{"/admin/rbac/_grant", "/admin/rbac/_permissions", "/admin/rbac/_assign"} {
		if rr := post(x.as(theAdmin), p, url.Values{"role": {"a"}}); rr.Code == http.StatusSeeOther || rr.Code == http.StatusNoContent {
			t.Errorf("unwired %s answered %d", p, rr.Code)
		}
	}
}

func TestWildcardHolderMayRevokeAnyPermission(t *testing.T) {
	p := access.NewRolePolicy()
	_ = p.Grant("admin", access.Wildcard, "posts:write")
	b := &Battery{cfg: Config{Policy: p}}
	ctx := handler.SetUser(context.Background(), theAdmin)
	if c, lost := b.ownPermissionLost(ctx, []grantChange{{role: "admin", perm: "posts:write"}}); lost {
		t.Errorf("a caller holding Wildcard was refused revoking %s from its own role", c.perm)
	}
}

func TestIDlessAdminIsAuditedAsUnknown(t *testing.T) {
	if got := adminActorID(handler.SetUser(context.Background(), "a user with no id")); got != "unknown" {
		t.Errorf("adminActorID for a user with no id = %q, want unknown", got)
	}
}

// A sub-admin must not turn a permissionless by-name role into an
// assignable one by granting a permission it already holds onto it first,
// then assigning that role to itself via _assign.
func TestSubAdminCannotEscalatePermissionlessRoleViaGrantThenAssign(t *testing.T) {
	r := newRBACEnv(t, Config{AdminRole: "support"})
	supUser, err := r.mgr.UserStore().CreateUser(context.Background(), "sup@example.com", "$2a$10$hash", []string{"support"})
	if err != nil {
		t.Fatal(err)
	}
	support := roleUser{id: supUser.GetID(), roles: []string{"support"}}
	if rr := rpc(r.as(support), "/admin/rbac/_grant", map[string]any{"role": "billing-admin", "permission": "queue:read"}); rr.Code != http.StatusForbidden {
		t.Fatalf("SECURITY: support granted held permission onto permissionless role billing-admin: %d %s", rr.Code, rr.Body.String())
	}
	if len(r.policy.PermissionsOf("billing-admin")) != 0 {
		t.Fatalf("SECURITY: billing-admin gained permissions: %v", r.policy.PermissionsOf("billing-admin"))
	}
	if rr := rpc(r.as(support), "/admin/rbac/_assign", map[string]any{"user_id": supUser.GetID(), "roles": "support,billing-admin"}); rr.Code != http.StatusForbidden {
		t.Fatalf("SECURITY: support self-assigned billing-admin: %d %s", rr.Code, rr.Body.String())
	}
	if slices.Contains(r.rolesOf(supUser.GetID()), "billing-admin") {
		t.Fatal("SECURITY: support acquired billing-admin role")
	}
	var diff string
	if err := r.db.QueryRow(`SELECT diff FROM audit_log WHERE entity = 'access' AND op = 'grant-refused' AND record_id = 'billing-admin'`).Scan(&diff); err != nil {
		t.Fatalf("missing grant-refused audit row for billing-admin: %v", err)
	}
	if !strings.Contains(diff, "refused_role") {
		t.Errorf("grant-refused audit diff = %q, want refused_role", diff)
	}
}

// A sub-admin sharing one permission with a higher-tier role must not
// mutate that higher-tier role via _grant or _permissions.
func TestSubAdminCannotMutateHigherTierRoleWithSharedPermission(t *testing.T) {
	r := newRBACEnv(t, Config{AdminRole: "support"})
	if err := r.policy.Grant("support", "queue:write"); err != nil {
		t.Fatal(err)
	}
	if err := r.policy.Grant("ops-lead", "queue:read", "users:delete"); err != nil {
		t.Fatal(err)
	}
	support := roleUser{id: "sup-1", roles: []string{"support"}}

	if rr := rpc(r.as(support), "/admin/rbac/_grant", map[string]any{"role": "ops-lead", "permission": "queue:write"}); rr.Code != http.StatusForbidden {
		t.Fatalf("SECURITY: support granted permission onto higher-tier role ops-lead: %d %s", rr.Code, rr.Body.String())
	}
	if rr := rpc(r.as(support), "/admin/rbac/_permissions", map[string]any{"role": "ops-lead", "permission": "queue:read"}); rr.Code != http.StatusForbidden {
		t.Fatalf("SECURITY: support revoked shared permission from higher-tier role ops-lead: %d %s", rr.Code, rr.Body.String())
	}
	if !canAs(r.policy, "ops-lead", "queue:read") || canAs(r.policy, "ops-lead", "queue:write") {
		t.Fatalf("SECURITY: higher-tier role ops-lead was mutated: %v", r.policy.PermissionsOf("ops-lead"))
	}
	if ops := r.auditOps("access"); !slices.Equal(ops, []string{"grant-refused", "revoke-refused"}) {
		t.Errorf("audit ops = %v, want [grant-refused revoke-refused]", ops)
	}
}
