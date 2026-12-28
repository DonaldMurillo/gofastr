package analyzers_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

func auditHas(t *testing.T, name, body, rule string) {
	t.Helper()
	assertHas(t, fixture1(t, name, body+"\n"), rule)
}

func auditNot(t *testing.T, name, body, rule string) {
	t.Helper()
	assertNot(t, fixture1(t, name, body+"\n"), rule, "unexpected finding")
}

func TestSQLWaiverAppliesOnlyToItsStatement(t *testing.T) {
	cases := []struct {
		name, statements string
		want             []int
	}{
		{"inline", "db.Query(\"SELECT \" + userInput) // safe-sql: checked column\ndb.Query(\"SELECT \" + userInput)", []int{4}},
		{"preceding", "// safe-sql: checked column\ndb.Query(\"SELECT \" + userInput)\ndb.Query(\"SELECT \" + userInput)", []int{5}},
		{"multiline", "db.Query(\"SELECT \" +\nuserInput) // safe-sql: checked column\ndb.Query(`SELECT ` + userInput)", []int{5}},
		{"multiline first line", "db.Query(\"SELECT \" + // safe-sql: checked column\nuserInput)\ndb.Query(\"SELECT \" + userInput)", []int{5}},
		{"multiline argument line", "db.Query(\n\"SELECT \" + userInput, // safe-sql: checked column\n1)\ndb.Query(\"SELECT \" + userInput)", []int{6}},
		{"if init trailing", "if _, err := db.Exec(\"SELECT \" + userInput); err != nil { // safe-sql: checked column\ndb.Query(\"SELECT \" + userInput)\n}", []int{4}},
		{"if init preceding", "// safe-sql: checked column\nif _, err := db.Exec(\"SELECT \" + userInput); err != nil {\ndb.Query(\"SELECT \" + userInput)\n}", []int{5}},
		{"switch init", "switch _, err := db.Exec(\"SELECT \" + userInput); { // safe-sql: checked column\ncase err != nil: db.Query(\"SELECT \" + userInput)\n}", []int{4}},
		{"switch tag", "switch db.QueryRow(\"SELECT \" + userInput).Err() { // safe-sql: checked column\ndefault: db.Query(\"SELECT \" + userInput)\n}", []int{4}},
		{"range trailing", "for _, id := range ids(db.Query(\"SELECT \" + userInput)) { // safe-sql: checked column\ndb.Query(\"SELECT \" + userInput)\n}", []int{4}},
		{"range preceding", "// safe-sql: checked column\nfor _, id := range ids(db.Query(\"SELECT \" + userInput)) {\ndb.Query(\"SELECT \" + userInput)\n}", []int{5}},
		{"if body trailing", "if ok { db.Query(\"SELECT \" + userInput) // safe-sql: checked column\ndb.Query(\"SELECT \" + userInput)\n}", []int{4}},
		{"empty reason", "db.Query(\"SELECT \" + userInput) // safe-sql: \ndb.Query(\"SELECT \" + userInput)", []int{3, 4}},
		{"string", "db.Query(\"SELECT safe-sql: checked column \" + userInput)\ndb.Query(\"SELECT \" + userInput)", []int{3, 4}},
		{"same line request first", "db.Query(\"SELECT \" + userInput); db.Query(\"SELECT \" + checkedColumn) // safe-sql: checked column", []int{3}},
		{"same line request last", "db.Query(\"SELECT \" + checkedColumn); db.Query(\"SELECT \" + userInput) // safe-sql: checked column", nil},
	}
	opts := contracts.RunOptions{Analyzers: []string{"security"}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			src := "package app\nfunc query(userInput string) {\n" + tc.statements + "\n}\n"
			if got := ruleLinesNamed(t, contracts.RuleSQLStringConcat, "app.go", src, opts); !slices.Equal(got, tc.want) {
				t.Errorf("want lines %v, got %v", tc.want, got)
			}
		})
	}
}

func TestAuditRuleCases(t *testing.T) {
	cases := []struct {
		name, file, source, rule string
		want                     int
	}{
		{"raw SQL", "app.go", "package app\nfunc query(userInput string) { db.Query(`SELECT ` + userInput) }", contracts.RuleSQLStringConcat, 1},
		{"split SQL", "app.go", "package app\nfunc query(userInput string) { db.Query(\"SELECT \" +\n userInput) }", contracts.RuleSQLStringConcat, 1},
		{"CSRF inside literal comment", "app.go", "package app\nconst page = `<form method=\"POST\"></form> /* name=\"_csrf\" */`", contracts.RuleFormWithoutCSRF, 1},
		{"formatted HTML", "app.go", "package app\nimport \"fmt\"\nimport \"github.com/DonaldMurillo/gofastr/core/render\"\nfunc view(input string) { render.HTML(fmt.Sprintf(\"<p>%s</p>\", input)) }", contracts.RuleHTMLConcat, 1},
		{"discarded Exec", "app.go", "package app\nfunc cleanup() { db.Exec(\"DELETE FROM sessions\") }", contracts.RuleIgnoredExec, 1},
		{"annotated Exec", "app.go", "package app\nfunc cleanup() { db.Exec(\"DELETE FROM sessions\") } // ignore the error: shutdown cleanup", contracts.RuleIgnoredExec, 0},
		{"lane phrase outside arguments", "app_test.go", "package app\nimport \"testing\"\nfunc TestDebt(t *testing.T) {\n\tt.Skip(\"temporarily disabled\") // Postgres unavailable in another lane\n}\nfunc TestLane(t *testing.T) {\n\tt.Skip(\n\t\t\"Postgres unavailable\")\n}", contracts.RuleDisabledTest, 1},
	}
	opts := contracts.RunOptions{Analyzers: []string{"security", "data", "testing"}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ruleLinesNamed(t, tc.rule, tc.file, tc.source, opts); len(got) != tc.want {
				t.Fatalf("want %d finding(s), got lines %v", tc.want, got)
			}
		})
	}
}

func TestAuditRuleIgnoredExecFlaggedWithoutAnnotation(t *testing.T) {
	auditHas(t, "input.go", `package x; func f() { _, _ = db.ExecContext(ctx, "INSERT INTO t VALUES (1)") }`, contracts.RuleIgnoredExec)
}
func TestAuditRuleIgnoredExecAllowedWithInlineAnnotation(t *testing.T) {
	auditNot(t, "input.go", "package x\nfunc f() { _, _ = db.ExecContext(ctx, \"INSERT INTO t VALUES (1)\") // best-effort: telemetry can fail\n}", contracts.RuleIgnoredExec)
}
func TestAuditRuleIgnoredExecLiteralIsNotAnAnnotation(t *testing.T) {
	auditHas(t, "input.go", `package x; func f() { db.Exec("UPDATE jobs SET mode = 'best-effort'") }`, contracts.RuleIgnoredExec)
}
func TestAuditRuleIgnoredExecAllowedWithPriorLineAnnotation(t *testing.T) {
	auditNot(t, "input.go", "package x\nfunc f() {\n// best-effort: stats write, drop on failure\n_, _ = db.Exec(\"INSERT INTO stats VALUES (1)\")\n}", contracts.RuleIgnoredExec)
}
func TestAuditRuleFormPOSTWithoutCSRFFlagged(t *testing.T) {
	auditHas(t, "input.go", "package x\nconst tmpl = `<form method=\"POST\" action=\"/save\"><input name=\"x\"></form>`", contracts.RuleFormWithoutCSRF)
}
func TestAuditRuleFormPOSTWithCSRFInFileAllowed(t *testing.T) {
	auditNot(t, "input.go", "package x\nfunc render() { _ = CSRFInputFromCtx(nil) }\nconst tmpl = `<form method=\"POST\" action=\"/save\"></form>`", contracts.RuleFormWithoutCSRF)
}
func TestAuditRuleFormPOSTWithRawCSRFFieldAllowed(t *testing.T) {
	auditNot(t, "input.go", "package x\nconst tmpl = `<form method=\"POST\"><input type=\"hidden\" name=\"_csrf\" value=\"token\"></form>`", contracts.RuleFormWithoutCSRF)
}
func TestAuditRuleFormPOSTWithDocumentedExemptionAllowed(t *testing.T) {
	auditNot(t, "input.go", "package x\n// csrf-exempt: handler rejects cross-origin form posts before mutation.\nconst tmpl = `<form method=\"POST\"></form>`", contracts.RuleFormWithoutCSRF)
}
func TestAuditRuleFormPOSTCountsNotFileGrep(t *testing.T) {
	ds := fixture1(t, "input.go", "package x\nconst tmpl = `<form method=\"POST\" action=\"/a\"></form>\n<form method=\"POST\" action=\"/b\"></form>`\nfunc render() { _ = CSRFInputFromCtx(nil) }\n")
	if len(countRule(t, ds, contracts.RuleFormWithoutCSRF)) == 0 {
		t.Fatal("expected at least one form-without-csrf finding; file-level grep silently passes")
	}
}
func TestAuditRuleFormPOSTCSRFInCommentDoesNotCount(t *testing.T) {
	auditHas(t, "input.go", "package x\n// TODO: wire CSRFInputFromCtx into this form before shipping\nconst tmpl = `<form method=\"POST\" action=\"/save\"></form>`", contracts.RuleFormWithoutCSRF)
}
func TestAuditRuleRenderHTMLConcatFlagged(t *testing.T) {
	auditHas(t, "input.go", `package x; func render(u string) any { return render.HTML("<p>"+u+"</p>") }`, contracts.RuleHTMLConcat)
}
func TestAuditRuleRenderHTMLConcatAnnotationAllowed(t *testing.T) {
	auditNot(t, "input.go", "package x\nfunc render(u string) any { return render.HTML(\"<p>\"+u+\"</p>\") // safe-html: u is a known constant\n}", contracts.RuleHTMLConcat)
}
func TestAuditRuleRenderHTMLConcatLiteralIsNotAnAnnotation(t *testing.T) {
	for _, tc := range []struct{ name, input string }{
		{"concatenated", `package x; func view(userInput string) any { return render.HTML("<p>safe-html: " + userInput + "</p>") }`},
		{"formatted", "package x\nimport \"fmt\"\nimport \"github.com/DonaldMurillo/gofastr/core/render\"\nfunc view(userInput string) any { return render.HTML(fmt.Sprintf(\"<p>// safe-html: %s</p>\", userInput)) }"},
	} {
		t.Run(tc.name, func(t *testing.T) { auditHas(t, "input.go", tc.input, contracts.RuleHTMLConcat) })
	}
}
func TestAuditRuleRenderHTMLConcatAllowedWithPriorLineAnnotation(t *testing.T) {
	auditNot(t, "input.go", "package x\nfunc view(u string) any {\n/* safe-html: u is a known constant */\nreturn render.HTML(\"<p>\" + u + \"</p>\")\n}", contracts.RuleHTMLConcat)
}
func TestAuditRuleSQLConcatFlagged(t *testing.T) {
	auditHas(t, "input.go", `package x; func q(userInput string) { db.Query("SELECT * FROM users WHERE name='"+userInput+"'") }`, contracts.RuleSQLStringConcat)
}
func TestAuditRuleSQLConcatIgnoredInTestFixtures(t *testing.T) {
	auditNot(t, "query_test.go", `package x; func q(userInput string) { db.Query("SELECT * FROM users WHERE name='"+userInput+"'") }`, contracts.RuleSQLStringConcat)
}
func TestAuditRuleSQLConcatDoesNotFlagURLOrDOMIdentifiers(t *testing.T) {
	auditNot(t, "input.go", "package x\nfunc links(id string) { _ = \"opt-delete-\" + id; _ = \"/items/delete?id=\" + id }", contracts.RuleSQLStringConcat)
}
func TestAuditRuleTSkipFlaggedInTestFile(t *testing.T) {
	auditHas(t, "smoke_test.go", "package x\nimport \"testing\"\nfunc TestX(t *testing.T) { t.Skip(\"not yet\") }", contracts.RuleDisabledTest)
}
func TestAuditRuleTSkipAllowedWithAnnotation(t *testing.T) {
	auditNot(t, "smoke_test.go", "package x\nimport \"testing\"\nfunc TestX(t *testing.T) {\n// allow-skip: requires GPU, not available in CI\nt.Skip(\"no gpu\")\n}", contracts.RuleDisabledTest)
}
func TestAuditRuleTSkipAllowedInsideTestingShortGuard(t *testing.T) {
	auditNot(t, "smoke_test.go", "package x\nimport \"testing\"\nfunc TestX(t *testing.T) { if testing.Short() { t.Skip(\"browser e2e: -short\") } }", contracts.RuleDisabledTest)
}
func TestAuditRuleTSkipAllowedForUnavailableEnvironment(t *testing.T) {
	auditNot(t, "smoke_test.go", "package x\nimport \"testing\"\nfunc TestX(t *testing.T) { t.Skip(\"Postgres unavailable: connection refused\") }", contracts.RuleDisabledTest)
}
func TestAuditRuleSQLSprintfFlagged(t *testing.T) {
	auditHas(t, "input.go", "package x\nimport \"fmt\"\nfunc q(userInput string) { db.Query(fmt.Sprintf(\"SELECT * FROM users WHERE name=%s\", userInput)) }", contracts.RuleSQLStringConcat)
}
func TestAuditRuleQueryBuilderWhereConcatFlagged(t *testing.T) {
	auditHas(t, "input.go", `package x; func q(userInput string) { qb.Where("user_id = " + userInput) }`, contracts.RuleSQLStringConcat)
}
func TestAuditRuleSkipsGeneratedFiles(t *testing.T) {
	auditNot(t, "gen.go", "// Code generated by foo. DO NOT EDIT.\npackage x\nfunc q(name string) { db.Query(\"SELECT * FROM users WHERE name='\"+name+\"'\") }", contracts.RuleSQLStringConcat)
}
func TestAuditRuleSkipsDistDirectory(t *testing.T) {
	ds := fixture(t, map[string]string{
		"main.go":      "package x\n",
		"dist/leak.go": "package x\nfunc q(name string) { db.Query(\"SELECT * FROM users WHERE name='\"+name+\"'\") }\n",
	})
	for _, f := range ds {
		if strings.Contains(f.File, "dist/") {
			t.Fatalf("dist/ file was linted: %+v", f)
		}
	}
}
func TestAuditRuleTSkipNotFlaggedInProdFile(t *testing.T) {
	auditNot(t, "main.go", "package x\nfunc f(t any) { _ = t }\n// t.Skip(\"looks like one but isn't a test file\")", contracts.RuleDisabledTest)
}
func TestAuditRuleSQLSprintfInsertOrIgnoreFlagged(t *testing.T) {
	auditHas(t, "input.go", "package x\nfunc q(userInput string) { _ = fmt.Sprintf(\"INSERT OR IGNORE INTO notes (body) VALUES (%s)\", userInput) }", contracts.RuleSQLStringConcat)
}
func TestAuditRuleSQLQuotedConcatFlagsOrdinaryNames(t *testing.T) {
	auditHas(t, "input.go", `package x; func q(name string) { db.Query("SELECT * FROM users WHERE name='" + name + "'") }`, contracts.RuleSQLStringConcat)
}
func TestAuditRuleSQLQuotedSprintfFlagsOrdinaryNames(t *testing.T) {
	auditHas(t, "input.go", `package x; func q(id string) { _ = fmt.Sprintf("DELETE FROM sessions WHERE id='%s'", id) }`, contracts.RuleSQLStringConcat)
}
func TestAuditRuleFormPOSTRawCSRFInCommentDoesNotCount(t *testing.T) {
	auditHas(t, "input.go", "package x\n// TODO: add name=\"_csrf\" once wired.\nconst tmpl = `<form method=\"POST\"><button>Save</button></form>`", contracts.RuleFormWithoutCSRF)
}
func TestAuditSQLAnnotationSurvivesCommentFiltering(t *testing.T) {
	auditNot(t, "input.go", `package app; func query(userInput string) { db.Query("SELECT " + userInput) } // safe-sql: allowlisted column identifier`, contracts.RuleSQLStringConcat)
	auditHas(t, "input.go", `package app; func query(userInput string) { db.Query("SELECT " + userInput) }`, contracts.RuleSQLStringConcat)
}
func TestAuditBlockCommentKeepsSQLLine(t *testing.T) {
	d := assertOne(t, fixture1(t, "input.go", "package app\n/*\none\ntwo\n*/\nfunc query(userInput string) {\n db.Query(\"SELECT \" + userInput)\n}\n"), contracts.RuleSQLStringConcat)
	if d.Line != 7 {
		t.Fatalf("SQL location shifted: %+v", d)
	}
}
func TestAuditCRLFCommentsDoNotLeakSQL(t *testing.T) {
	for _, comment := range []string{
		"/*\r\n" + strings.Repeat("license\r\n", 80) + "db.Query(\"SELECT \" + userInput)\r\n*/\r\n",
		"// " + strings.Repeat("license\r", 80) + "db.Query(\"SELECT \" + userInput)\r\n",
	} {
		body := comment + "package app\r\n"
		auditNot(t, "input.go", body, contracts.RuleSQLStringConcat)
		d := assertOne(t, fixture1(t, "input.go", body+"func query(userInput string) { db.Query(\"SELECT \" + userInput) }\r\n"), contracts.RuleSQLStringConcat)
		if d.Line != strings.Count(body, "\n")+1 {
			t.Errorf("comment leaked or source location shifted: %+v", d)
		}
	}
}
func TestAuditBareExecResults(t *testing.T) {
	for _, prefix := range []string{"", "defer ", "go "} {
		t.Run(prefix, func(t *testing.T) {
			auditHas(t, "input.go", "package app\nfunc cleanup() { "+prefix+"db.Exec(\"DELETE FROM sessions\") }", contracts.RuleIgnoredExec)
			auditNot(t, "input.go", "package app\nfunc cleanup() { "+prefix+"db.Exec(\"DELETE FROM sessions\") } // best-effort: cleanup after failure", contracts.RuleIgnoredExec)
		})
	}
}
func TestAuditRuleFlagsSkipAndSkipf(t *testing.T) {
	for _, call := range []string{`t.Skip("flaky on arm64")`, `t.Skipf("flaky: %s", "arm64")`} {
		auditHas(t, "skip_test.go", "package app\nimport \"testing\"\nfunc TestSkip(t *testing.T) { "+call+" }", contracts.RuleDisabledTest)
	}
}
