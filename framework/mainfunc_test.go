package framework

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

// countingBuild returns a build func that counts its calls and builds app,
// or fails with err, or panics with v.
func countingBuild(calls *int, app *App, err error, v any) func() (*App, string, error) {
	return func() (*App, string, error) {
		*calls++
		if v != nil {
			panic(v)
		}
		return app, "127.0.0.1:0", err
	}
}

// Help and a malformed command line are answered before the app is built,
// so they never touch the database a build would open.
func TestMainFuncAnswersBeforeBuilding(t *testing.T) {
	cases := []struct {
		argv []string
		code int
	}{
		{[]string{"app", "migrate", "--help"}, 0},
		{[]string{"app", "migrate", "-h"}, 0},
		{[]string{"app", "migrate", "help"}, 0},
		{[]string{"app", "migrate", "down"}, 2},
		{[]string{"app", "-v", "migrate"}, 2},
	}
	for _, tc := range cases {
		calls := 0
		var stdout, stderr bytes.Buffer
		code := runMainFunc(countingBuild(&calls, nil, nil, nil), tc.argv, &stdout, &stderr)
		if code != tc.code || calls != 0 {
			t.Errorf("%v: exit %d, built %d times; want exit %d, no build", tc.argv, code, calls, tc.code)
		}
	}
}

// A build that fails or panics exits 1 with a first line naming the cause,
// for serve and migrate alike, and a panic adds the stack of the line that
// panicked.
func TestMainFuncReportsABuildFailure(t *testing.T) {
	for _, argv := range [][]string{{"/srv/shop"}, {"/srv/shop", "migrate"}} {
		for _, tc := range []struct {
			err error
			v   any
		}{{err: errors.New("dial tcp: refused")}, {v: "EnsureAuditTable: dial tcp: refused"}} {
			calls := 0
			var stdout, stderr bytes.Buffer
			code := runMainFunc(countingBuild(&calls, nil, tc.err, tc.v), argv, &stdout, &stderr)
			first, rest, _ := strings.Cut(stderr.String(), "\n")
			if code != 1 || calls != 1 || !strings.HasPrefix(first, "shop: ") || !strings.Contains(first, "dial tcp: refused") {
				t.Errorf("%v %v: exit %d, %d builds, stderr %q", argv, tc, code, calls, stderr.String())
			}
			if panicked := tc.v != nil; panicked != strings.Contains(rest, "mainfunc_test.go") {
				t.Errorf("%v %v: the panic's stack is missing or an error printed one:\n%s", argv, tc, stderr.String())
			}
		}
	}
}

// An App returned together with an error is neither migrated nor served.
func TestMainFuncDropsAnAppReturnedWithAnError(t *testing.T) {
	db := openTestDB(t, DialectSQLite)
	hooked := false
	calls := 0
	var stdout, stderr bytes.Buffer
	code := runMainFunc(countingBuild(&calls, migrateTestApp(db, &hooked), errors.New("half built"), nil), []string{"app", "migrate"}, &stdout, &stderr)
	if code != 1 || migratedTable(t, db, "widgets") {
		t.Fatalf("exit %d, stderr %q; want exit 1 and no schema", code, stderr.String())
	}
}

// With "migrate" the built app applies its schema and exits, as Main does.
func TestMainFuncMigratesTheBuiltApp(t *testing.T) {
	db := openTestDB(t, DialectSQLite)
	hooked := false
	calls := 0
	var stdout, stderr bytes.Buffer
	code := runMainFunc(countingBuild(&calls, migrateTestApp(db, &hooked), nil, nil), []string{"app", "migrate"}, &stdout, &stderr)
	if code != 0 || calls != 1 || hooked || !migratedTable(t, db, "widgets") {
		t.Fatalf("exit %d, %d builds, hooked %v, stderr %q", code, calls, hooked, stderr.String())
	}
}

// A build that returns no App and no error exits 1 instead of crashing.
func TestMainFuncRefusesANilApp(t *testing.T) {
	calls := 0
	var stdout, stderr bytes.Buffer
	code := runMainFunc(countingBuild(&calls, nil, nil, nil), []string{"app"}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "no App") {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
}
