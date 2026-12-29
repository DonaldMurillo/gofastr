package codeaudit

import (
	"go/parser"
	"testing"
)

func TestMatchProtectedRoutePrefixHandlesRoot(t *testing.T) {
	for _, pat := range []string{"/", "/orders", "/admin/users"} {
		pref, ok := matchProtectedRoutePrefix(pat, []string{"/"})
		if !ok || pref != "/" {
			t.Errorf("matchProtectedRoutePrefix(%q, [/]) = (%q, %v), want (/, true)", pat, pref, ok)
		}
	}
	if _, ok := matchProtectedRoutePrefix("/orders", []string{"/admin"}); ok {
		t.Error("expected /orders not to match /admin")
	}
	if _, ok := matchProtectedRoutePrefix("/orders", []string{"", "   "}); ok {
		t.Error("expected empty/whitespace protected_route_prefixes entries to be ignored")
	}
}

func TestAppendUniqueAuditFindingsPreservesDistinctLinesInSameFile(t *testing.T) {
	g := &CodeGraph{}
	appendUniqueAuditFindings(g, []CodeFinding{
		{RuleID: "code.s1.raw_sql_interpolation", File: "repo.go", Line: 12},
		{RuleID: "code.s1.raw_sql_interpolation", File: "repo.go", Line: 48},
		{RuleID: "code.s1.raw_sql_interpolation", File: "repo.go", Line: 12},
	})
	if len(g.AuditFindings) != 2 {
		t.Fatalf("got %d findings, want 2 distinct lines: %+v", len(g.AuditFindings), g.AuditFindings)
	}
}

func TestIsInterpolatedSQLHandlesThreePartConcatAndIgnoresConstantConcat(t *testing.T) {
	threePart, err := parser.ParseExpr(`"SELECT * FROM users WHERE name = '" + name + "'"`)
	if err != nil {
		t.Fatal(err)
	}
	if !isInterpolatedSQL(threePart, "") {
		t.Fatal("expected three-part SQL string concatenation with variable to be flagged")
	}
	constOnly, err := parser.ParseExpr(`"SELECT * FROM users " + "WHERE active = 1"`)
	if err != nil {
		t.Fatal(err)
	}
	if isInterpolatedSQL(constOnly, "") {
		t.Fatal("expected pure string-literal SQL concatenation not to be flagged")
	}
}
