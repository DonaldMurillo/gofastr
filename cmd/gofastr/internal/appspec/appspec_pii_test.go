package appspec

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	_ "github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
	fwentity "github.com/DonaldMurillo/gofastr/framework/entity"
)

func piiEntity(name string, fields ...string) framework.EntityDeclaration {
	decl := framework.EntityDeclaration{
		Name: name, Scope: &framework.ScopeDeclaration{}, Exposure: &framework.ExposureDeclaration{},
	}
	for _, f := range fields {
		decl.Fields = append(decl.Fields, framework.FieldDeclaration{Name: f, Type: "string"})
	}
	return decl
}

func assertPIIFindingCount(t *testing.T, bp AppSpec, want int) []piiFinding {
	t.Helper()
	got := LintUnscopedPII(bp)
	if len(got) != want {
		t.Fatalf("want %d PII finding(s), got %d: %+v", want, len(got), got)
	}
	return got
}

func TestPIIUnscopedFlagged(t *testing.T) {
	got := assertPIIFindingCount(t, AppSpec{Entities: []framework.EntityDeclaration{piiEntity("patients", "name", "email", "ssn")}}, 1)
	msg := got[0].Message()
	for _, want := range []string{"patients", "email", "ssn", "owner_field", "access"} {
		assertContains(t, msg, want)
	}
	for _, banned := range []string{"multi_tenant", "auth", `"name"`} {
		if strings.Contains(msg, banned) {
			t.Fatalf("message %q must not mention %q", msg, banned)
		}
	}
}

func TestPIIOwnerFieldPasses(t *testing.T) {
	decl := piiEntity("patients", "email", "user_id")
	decl.Scope.OwnerField = "user_id"
	assertPIIFindingCount(t, AppSpec{Entities: []framework.EntityDeclaration{decl}}, 0)
}

func TestPIIMultiTenantPasses(t *testing.T) {
	decl := piiEntity("patients", "email")
	decl.Scope.MultiTenant = true
	assertPIIFindingCount(t, AppSpec{Entities: []framework.EntityDeclaration{decl}}, 0)
}

func TestPIIAccessPasses(t *testing.T) {
	decl := piiEntity("patients", "email")
	decl.Exposure.Access = &fwentity.AccessDeclaration{Read: "patients:read"}
	assertPIIFindingCount(t, AppSpec{Entities: []framework.EntityDeclaration{decl}}, 0)
}

func TestPIIEmptyAccessStillFlagged(t *testing.T) {
	decl := piiEntity("patients", "email")
	decl.Exposure.Access = &fwentity.AccessDeclaration{}
	assertPIIFindingCount(t, AppSpec{Entities: []framework.EntityDeclaration{decl}}, 1)
}

func TestPIIAnyoneAccessStillFlagged(t *testing.T) {
	decl := piiEntity("subscribers", "email")
	decl.Exposure.Access = &fwentity.AccessDeclaration{Create: fwentity.Anyone}
	assertPIIFindingCount(t, AppSpec{Entities: []framework.EntityDeclaration{decl}}, 1)
}

func TestPIIAuthAloneStillFlagged(t *testing.T) {
	bp := AppSpec{App: AppSpecApp{Auth: AppSpecAuth{Enabled: true}}, Entities: []framework.EntityDeclaration{piiEntity("users", "email")}}
	got := assertPIIFindingCount(t, bp, 1)
	if msg := got[0].Message(); strings.Contains(msg, "auth") {
		t.Fatalf("message must not suggest auth: %q", msg)
	}
}

func TestPIICrudOffPasses(t *testing.T) {
	decl := piiEntity("patients", "email")
	off := false
	decl.Exposure.CRUD = &off
	assertPIIFindingCount(t, AppSpec{Entities: []framework.EntityDeclaration{decl}}, 0)
}

func TestPIIMcpOnlyFlagged(t *testing.T) {
	decl := piiEntity("patients", "email")
	off := false
	decl.Exposure.CRUD = &off
	decl.Exposure.MCP = true
	assertPIIFindingCount(t, AppSpec{Entities: []framework.EntityDeclaration{decl}}, 1)
}

func TestPIICamelCaseFieldFlagged(t *testing.T) {
	got := assertPIIFindingCount(t, AppSpec{Entities: []framework.EntityDeclaration{piiEntity("users", "userEmail", "creditCard")}}, 1)
	if len(got[0].Fields) != 2 {
		t.Fatalf("want both camelCase fields flagged: %+v", got)
	}
}

func TestPIIRelationFieldNotFlagged(t *testing.T) {
	decl := framework.EntityDeclaration{Name: "orders", Fields: []framework.FieldDeclaration{
		{Name: "address_id", Type: "relation", To: "addresses"},
		{Name: "total", Type: "float"},
	}}
	assertPIIFindingCount(t, AppSpec{Entities: []framework.EntityDeclaration{decl}}, 0)
}

func TestPIINoPIIFieldsPasses(t *testing.T) {
	assertPIIFindingCount(t, AppSpec{Entities: []framework.EntityDeclaration{piiEntity("posts", "title", "body")}}, 0)
}

type piiContractCase struct {
	name, field, permission, goAccess string
	write, want                       bool
}

func runPermissionsContractFields(t *testing.T, field, goAccess string) []string {
	t.Helper()
	dir := t.TempDir()
	src := fmt.Sprintf("package app\nimport (\n\tfw \"github.com/DonaldMurillo/gofastr/framework\"\n\t\"github.com/DonaldMurillo/gofastr/core/schema\"\n)\nfunc wire(app *fw.App) {\n\tapp.Entity(\"people\", fw.EntityConfig{\n\t\tFields: []schema.Field{{Name: %q, Type: schema.String}},\n\t\tExposure: &fw.ExposureConfig{Access: fw.AccessControl{%s}},\n\t})\n}\n", field, goAccess)
	if err := os.WriteFile(filepath.Join(dir, "people.go"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	pass, err := contracts.NewPass(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	report, err := contracts.Run(pass, contracts.RunOptions{Capabilities: []contracts.Capability{contracts.CapPermissions}})
	if err != nil {
		t.Fatal(err)
	}
	var fields []string
	for _, d := range report.Diagnostics {
		if d.RuleID == contracts.RuleUnscopedPII {
			fields = append(fields, d.Evidence["fields"])
		}
	}
	return fields
}

func checkPIIContractCase(t *testing.T, tc piiContractCase) {
	t.Helper()
	decl := piiEntity("people", tc.field)
	if tc.write {
		decl.Exposure.Access = &fwentity.AccessDeclaration{Create: tc.permission}
	} else {
		decl.Exposure.Access = &fwentity.AccessDeclaration{Read: tc.permission}
	}
	got := LintUnscopedPII(AppSpec{Entities: []framework.EntityDeclaration{decl}})
	wantLen := 0
	if tc.want {
		wantLen = 1
	}
	if len(got) != wantLen || (tc.want && (len(got[0].Fields) != 1 || got[0].Fields[0] != tc.field)) {
		t.Errorf("app-spec lint want=%v field=%s, got %+v", tc.want, tc.field, got)
	}
	fields := runPermissionsContractFields(t, tc.field, tc.goAccess)
	if len(fields) != wantLen || (tc.want && fields[0] != tc.field) {
		t.Errorf("verify permissions want=%v field=%s, got %v", tc.want, tc.field, fields)
	}
}

func TestPIIAgreesWithPermissionsContract(t *testing.T) {
	for _, tc := range []piiContractCase{
		{"leading acronym", "SSNBackup", "", `Read: ""`, false, true},
		{"anyone literal", "email", "anyone", `Read: "anyone"`, false, true},
		{"anyone constant", "SSNBackup", "anyone", "Read: fw.Anyone", false, true},
		{"permission gate", "SSNBackup", "people:read", `Read: "people:read"`, false, false},
		{"write-only gate", "email", "people:create", `Create: "people:create"`, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) { checkPIIContractCase(t, tc) })
	}
}
