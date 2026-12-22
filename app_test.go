package main

import (
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/framework"
)

// person drives the app as one signed-in user, by bearer token.
type person struct {
	t     *testing.T
	ta    *framework.TestApp
	user  auth.User
	token string
}

func (p person) do(method, path string, body any, want int) *framework.TestResponse {
	p.t.Helper()
	req := p.ta.Request(method, path, nil).WithHeader("Authorization", "Bearer "+p.token)
	if body != nil {
		req = req.WithBody(body).WithHeader("Content-Type", "application/json")
	}
	res := req.Execute()
	if res.Status() != want {
		p.t.Fatalf("%s %s as %s = %d, want %d: %s", method, path, p.user.GetEmail(), res.Status(), want, res.Body())
	}
	return res
}

func (p person) create(entity string, body map[string]any) string {
	p.t.Helper()
	var out struct{ Data struct{ ID string } }
	if err := p.do("POST", "/api/"+entity, body, http.StatusCreated).JSON(&out); err != nil || out.Data.ID == "" {
		p.t.Fatalf("create %s returned no id: %v", entity, err)
	}
	return out.Data.ID
}

func newTestApp(t *testing.T) (*framework.TestApp, *company) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("DATABASE_URL", "file:"+filepath.Join(dir, "test.db"))
	t.Setenv("UPLOAD_DIR", dir)
	t.Setenv("SMTP_HOST", "")
	t.Setenv("JWT_SECRET", strings.Repeat("test-only-", 4))
	co, _, err := build()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { co.db.Close() })
	if err := framework.AutoMigrate(co.db, co.app.Registry); err != nil {
		t.Fatal(err)
	}
	return framework.TestHarness(t, co.app), co
}

func signUp(t *testing.T, ta *framework.TestApp, co *company, name string) person {
	t.Helper()
	user, err := co.users.CreateUser(t.Context(), name+"@example.com", "unused", []string{"user"})
	if err != nil {
		t.Fatal(err)
	}
	store, err := auth.NewSQLAPITokenStore(co.db)
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := auth.IssueToken(t.Context(), store, auth.TokenSpec{Name: "test", OwnerKind: "user", OwnerID: user.GetID(), Scopes: []string{"*:*"}})
	if err != nil {
		t.Fatal(err)
	}
	return person{t, ta, user, token}
}

func founder(t *testing.T, ta *framework.TestApp, co *company, name string) person {
	t.Helper()
	p := signUp(t, ta, co, name)
	if err := co.create(t.Context(), p.user, name+" company", name); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRoutesNeedASession(t *testing.T) {
	ta, _ := newTestApp(t)
	for _, path := range []string{"/jobs", "/customers", "/board", "/search", "/team", "/onboarding", "/agents"} {
		ta.Get(path).AssertStatus(t, http.StatusSeeOther)
	}
	for _, path := range []string{"/actions/team/add", "/actions/company", "/actions/tokens", "/actions/tokens/revoke"} {
		if got := ta.Post(path, map[string]any{}).Status(); got != http.StatusUnauthorized && got != http.StatusForbidden {
			t.Errorf("anonymous POST %s = %d, want a refusal", path, got)
		}
	}
	ta.Get("/files/uploads/job_files/file/x.png").AssertStatus(t, http.StatusNotFound)
}

func TestCompaniesAreIsolated(t *testing.T) {
	ta, co := newTestApp(t)
	alpha, beta := founder(t, ta, co, "alpha"), founder(t, ta, co, "beta")
	customer := alpha.create("customers", map[string]any{"name": "Alpha customer"})
	job := alpha.create("jobs", map[string]any{"title": "Alpha job", "customerId": customer})
	for _, path := range []string{"/api/customers/" + customer, "/api/jobs/" + job} {
		alpha.do("GET", path, nil, http.StatusOK)
		beta.do("GET", path, nil, http.StatusNotFound)
		beta.do("DELETE", path, nil, http.StatusNotFound)
	}
	if body := beta.do("GET", "/api/jobs", nil, http.StatusOK).Body(); strings.Contains(body, "Alpha") {
		t.Errorf("beta's list holds alpha's job: %s", body)
	}
	signUp(t, ta, co, "nobody").do("GET", "/api/jobs", nil, http.StatusUnauthorized)
}

func TestTechniciansReachOnlyTheirOwnJobs(t *testing.T) {
	ta, co := newTestApp(t)
	admin, tess := founder(t, ta, co, "admin"), signUp(t, ta, co, "tess")
	var tenantID string
	if err := co.db.QueryRow(`SELECT tenant_id FROM memberships WHERE user_id = $1`, admin.user.GetID()).Scan(&tenantID); err != nil {
		t.Fatal(err)
	}
	ctx := framework.SetTenantID(t.Context(), tenantID)
	if err := co.addMember(ctx, tess.user, "Tess", roleTechnician); err != nil {
		t.Fatal(err)
	}
	tech, err := co.app.MustCrudHandler("technicians").CreateOne(framework.WithServerWrites(ctx), map[string]any{"name": "Tess", "userId": tess.user.GetID()})
	if err != nil {
		t.Fatal(err)
	}
	customer := admin.create("customers", map[string]any{"name": "Customer"})
	mine := admin.create("jobs", map[string]any{"title": "Mine", "customerId": customer, "technicianId": tech["id"]})
	theirs := admin.create("jobs", map[string]any{"title": "Theirs", "customerId": customer})

	tess.do("GET", "/api/jobs/"+mine, nil, http.StatusOK)
	tess.do("PATCH", "/api/jobs/"+mine, map[string]any{"workSummary": "Done"}, http.StatusOK)
	tess.do("DELETE", "/api/jobs/"+mine, nil, http.StatusForbidden)
	tess.do("POST", "/api/customers", map[string]any{"name": "No"}, http.StatusForbidden)
	tess.do("POST", fmt.Sprintf("/api/jobs/%s/transitions/cancel", mine), map[string]any{}, http.StatusForbidden)
	tess.do("GET", "/api/customer_emails", nil, http.StatusForbidden)
	tess.do("GET", "/admin/audit", nil, http.StatusForbidden)
	defer admin.do("DELETE", "/api/jobs/"+mine, nil, http.StatusNoContent)
	for _, step := range []struct {
		method, path string
		body         any
	}{{"GET", "/api/jobs/" + theirs, nil}, {"PATCH", "/api/jobs/" + theirs, map[string]any{"workSummary": "No"}}, {"POST", fmt.Sprintf("/api/jobs/%s/transitions/start", theirs), map[string]any{}}} {
		tess.do(step.method, step.path, step.body, http.StatusNotFound)
	}
}
