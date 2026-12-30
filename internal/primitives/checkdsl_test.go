package primitives

import (
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

func TestParseCheckSpec(t *testing.T) {
	valid := []struct {
		raw  string
		op   string
		fn   string
		in   []string
		excl []string
	}{
		{"forbid_call(os.OpenFile, os.Create) in pkg/a/ func=Append exclude=pkg/a/skip.go", CheckForbidCall, "Append", []string{"pkg/a/"}, []string{"pkg/a/skip.go"}},
		{"require_call(subtle.ConstantTimeCompare) func=requireAuth", CheckRequireCall, "requireAuth", nil, nil},
		{"forbid_type_assert(Client) in pkg/a/", CheckForbidTypeAssert, "", []string{"pkg/a/"}, nil},
		{"call_order(issueToken < net.Listen) func=startHTTP", CheckCallOrder, "startHTTP", nil, nil},
		{"lock_order(aMu < bMu, cMu) in pkg/a/", CheckLockOrder, "", []string{"pkg/a/"}, nil},
		{"no_call_under_lock(mu -> sink.Emit, net.*) in pkg/a/", CheckNoCallUnderLock, "", []string{"pkg/a/"}, nil},
		{"symbol_pin(var: Version, Commit) in pkg/a/ver.go", CheckSymbolPin, "", []string{"pkg/a/ver.go"}, nil},
		{`forbid_pattern("style\\s*=") in pkg/a/ exclude=pkg/a/ok.go`, CheckForbidPattern, "", []string{"pkg/a/"}, []string{"pkg/a/ok.go"}},
		{"file_parity(a/x.md == b/x.md)", CheckFileParity, "", nil, nil},
	}
	for _, tc := range valid {
		spec, err := ParseCheckSpec(tc.raw)
		if err != nil {
			t.Fatalf("ParseCheckSpec(%q) error = %v", tc.raw, err)
		}
		if spec.Op != tc.op || spec.Func != tc.fn {
			t.Fatalf("ParseCheckSpec(%q) = %+v", tc.raw, spec)
		}
		if strings.Join(spec.In, ",") != strings.Join(tc.in, ",") || strings.Join(spec.Exclude, ",") != strings.Join(tc.excl, ",") {
			t.Fatalf("ParseCheckSpec(%q) clauses = in:%v excl:%v", tc.raw, spec.In, spec.Exclude)
		}
	}

	invalid := []string{
		"",
		"not_a_call",
		"unknown_op(foo)",
		"forbid_call()",
		"call_order(a, b)",
		"call_order(a < b, c)",
		"lock_order(a)",
		"no_call_under_lock(mu)",
		"symbol_pin(method: Foo)",
		"symbol_pin(var:)",
		"symbol_pin(var Foo)",
		`forbid_pattern("[unclosed")`,
		"file_parity(a.md)",
		"forbid_call(os.Open) bogus=1",
		"forbid_call(os.Open) func=",
	}
	for _, raw := range invalid {
		if _, err := ParseCheckSpec(raw); err == nil {
			t.Errorf("ParseCheckSpec(%q) succeeded, want error", raw)
		}
	}
}

func evalSpecOnMap(t *testing.T, files map[string]string, expr string, scope []string) []string {
	t.Helper()
	fsys := fstest.MapFS{}
	for name, body := range files {
		fsys[name] = &fstest.MapFile{Data: []byte(body)}
	}
	spec, err := ParseCheckSpec(expr)
	if err != nil {
		t.Fatalf("ParseCheckSpec(%q): %v", expr, err)
	}
	return EvaluateCheck(fsys, spec, scope)
}

func TestCheckForbidCallAndAdversarialBypasses(t *testing.T) {
	scope := []string{"pkg/a/"}
	clean := map[string]string{
		"pkg/a/a.go": `package a
import "os"
func Safe() {
	if false {
		_, _ = os.OpenFile("dead", 0, 0)
	}
}
func Other() { _, _ = os.OpenFile("ok", 0, 0) }
`,
		"pkg/a/skip.go": `package a
import "os"
func Skipped() { _, _ = os.OpenFile("skip", 0, 0) }
`,
	}
	if got := evalSpecOnMap(t, clean, "forbid_call(os.OpenFile) func=Safe", scope); len(got) != 0 {
		t.Fatalf("clean func=Safe got violations: %v", got)
	}
	if got := evalSpecOnMap(t, clean, "forbid_call(os.OpenFile) in pkg/a/a.go func=Safe", scope); len(got) != 0 {
		t.Fatalf("clean single-file got violations: %v", got)
	}
	if got := evalSpecOnMap(t, map[string]string{
		"pkg/a/a.go":    "package a\nfunc Clean() {}\n",
		"pkg/a/skip.go": clean["pkg/a/skip.go"],
	}, "forbid_call(os.OpenFile) exclude=pkg/a/skip.go", scope); len(got) != 0 {
		t.Fatalf("exclude= got violations: %v", got)
	}

	bypasses := []struct {
		name string
		expr string
		src  string
	}{
		{"direct", "forbid_call(os.OpenFile) func=Target", `package a
import "os"
func Target() { _, _ = os.OpenFile("x", 0, 0) }`},
		{"import-alias", "forbid_call(os.OpenFile) func=Target", `package a
import myos "os"
func Target() { _, _ = myos.OpenFile("x", 0, 0) }`},
		{"dot-import", "forbid_call(os.OpenFile) func=Target", `package a
import . "os"
func Target() { _, _ = OpenFile("x", 0, 0) }`},
		{"wildcard-pkg", "forbid_call(os.*) func=Target", `package a
import myos "os"
func Target() { _, _ = myos.Create("x") }`},
		{"method-selector", "forbid_call(.Close) func=Target", `package a
type c struct{}
func (c) Close() {}
func Target(x c) { x.Close() }`},
		{"transitive-helper", "forbid_call(os.OpenFile) func=Target", `package a
import "os"
func Target() { helper() }
func helper() { _, _ = os.OpenFile("x", 0, 0) }`},
		{"method-helper", "forbid_call(os.OpenFile) func=Target", `package a
import "os"
type s struct{}
func Target(x s) { x.open() }
func (s) open() { _, _ = os.OpenFile("x", 0, 0) }`},
		{"local-func-value", "forbid_call(os.OpenFile) func=Target", `package a
import "os"
func Target() { fn := os.OpenFile; _, _ = fn("x", 0, 0) }`},
		{"callback-func-value", "forbid_call(os.OpenFile) func=Target", `package a
import "os"
func run(f any) {}
func Target() { run(os.OpenFile) }`},
		{"dot-import-func-value", "forbid_call(os.OpenFile) func=Target", `package a
import . "os"
func Target() { fn := OpenFile; _, _ = fn("x", 0, 0) }`},
		{"pkg-var-alias", "forbid_call(os.OpenFile) func=Target", `package a
import "os"
var opener = os.OpenFile
func Target() { _, _ = opener("x", 0, 0) }`},
		{"pkg-var-closure", "forbid_call(os.OpenFile) func=Target", `package a
import "os"
var opener = func() { _, _ = os.OpenFile("x", 0, 0) }
func Target() { opener() }`},
	}
	for _, tc := range bypasses {
		t.Run(tc.name, func(t *testing.T) {
			got := evalSpecOnMap(t, map[string]string{"pkg/a/a.go": tc.src}, tc.expr, scope)
			if len(got) == 0 {
				t.Fatalf("bypass %q escaped %q", tc.name, tc.expr)
			}
		})
	}
}

func TestCheckRequireCall(t *testing.T) {
	scope := []string{"pkg/a/"}
	pass := map[string]string{
		"pkg/a/auth.go": `package a
import "crypto/subtle"
func Check(a, b []byte) bool { return compare(a, b) }
func compare(a, b []byte) bool { return subtle.ConstantTimeCompare(a, b) == 1 }
`,
	}
	if got := evalSpecOnMap(t, pass, "require_call(subtle.ConstantTimeCompare) func=Check", scope); len(got) != 0 {
		t.Fatalf("transitive require_call failed: %v", got)
	}
	deadOnly := map[string]string{
		"pkg/a/auth.go": `package a
import "crypto/subtle"
func Check(a, b []byte) bool {
	if false {
		_ = subtle.ConstantTimeCompare(a, b)
	}
	return string(a) == string(b)
}
`,
	}
	if got := evalSpecOnMap(t, deadOnly, "require_call(subtle.ConstantTimeCompare) func=Check", scope); len(got) == 0 {
		t.Fatalf("dead if-false branch falsely satisfied require_call")
	}
}

func TestCheckForbidTypeAssertAndAdversarialBypasses(t *testing.T) {
	scope := []string{"pkg/a/"}
	clean := map[string]string{
		"pkg/a/eng.go": `package a
type Client interface{ Do() }
func Run(c Client, x any) {
	c.Do()
	_ = x.(string)
}
`,
	}
	if got := evalSpecOnMap(t, clean, "forbid_type_assert(Client)", scope); len(got) != 0 {
		t.Fatalf("clean code flagged: %v", got)
	}
	if got := evalSpecOnMap(t, clean, "forbid_type_assert(*)", scope); len(got) == 0 {
		t.Fatalf("wildcard forbid_type_assert(*) missed x.(string)")
	}

	bypasses := []struct {
		name string
		expr string
		src  string
	}{
		{"direct", "forbid_type_assert(Client)", `package a
type Client interface{}
func Run(c Client) { _ = c.(int) }`},
		{"short-alias", "forbid_type_assert(Client)", `package a
type Client interface{}
func Run(c Client) { v := c; _ = v.(int) }`},
		{"var-any", "forbid_type_assert(Client)", `package a
type Client interface{}
func Run(c Client) { var v any = c; _ = v.(int) }`},
		{"var-empty-iface", "forbid_type_assert(Client)", `package a
type Client interface{}
func Run(c Client) { var v interface{} = c; _ = v.(int) }`},
		{"paren", "forbid_type_assert(Client)", `package a
type Client interface{}
func Run(c Client) { _ = (c).(int) }`},
		{"indexed", "forbid_type_assert(Client)", `package a
type Client interface{}
func Run(cs []Client) { _ = cs[0].(int) }`},
		{"selector", "forbid_type_assert(Client)", `package a
type h struct{ client any }
func Run(x h) { _ = x.client.(int) }`},
		{"any-conv", "forbid_type_assert(Client)", `package a
type Client interface{}
func Run(c Client) { _ = any(c).(int) }`},
		{"type-switch", "forbid_type_assert(Client)", `package a
type Client interface{}
func Run(c Client) { switch c.(type) { case int: } }`},
		{"transitive-helper", "forbid_type_assert(Client) func=Run", `package a
type Client interface{}
func Run(c Client) { unwrap(c) }
func unwrap(c Client) { _ = c.(int) }`},
	}
	for _, tc := range bypasses {
		t.Run(tc.name, func(t *testing.T) {
			got := evalSpecOnMap(t, map[string]string{"pkg/a/eng.go": tc.src}, tc.expr, scope)
			if len(got) == 0 {
				t.Fatalf("bypass %q escaped %q", tc.name, tc.expr)
			}
		})
	}
}

func TestCheckCallOrderAndAdversarialBypasses(t *testing.T) {
	scope := []string{"pkg/a/"}
	expr := "call_order(issueToken < net.Listen) func=Start"
	good := []struct {
		name string
		src  string
	}{
		{"direct", `package a
import "net"
func issueToken() {}
func Start() { issueToken(); _, _ = net.Listen("tcp", ":0") }`},
		{"via-helpers", `package a
import "net"
func issueToken() {}
func mint() { issueToken() }
func bind() { _, _ = net.Listen("tcp", ":0") }
func Start() { mint(); bind() }`},
		{"iife", `package a
import "net"
func issueToken() {}
func Start() { func() { issueToken() }(); _, _ = net.Listen("tcp", ":0") }`},
	}
	for _, tc := range good {
		if got := evalSpecOnMap(t, map[string]string{"pkg/a/a.go": tc.src}, expr, scope); len(got) != 0 {
			t.Fatalf("%s failed: %v", tc.name, got)
		}
	}

	bad := []struct {
		name string
		src  string
	}{
		{"reversed", `package a
import "net"
func issueToken() {}
func Start() { _, _ = net.Listen("tcp", ":0"); issueToken() }`},
		{"defer-bypass", `package a
import "net"
func issueToken() {}
func Start() { defer issueToken(); _, _ = net.Listen("tcp", ":0") }`},
		{"go-bypass", `package a
import "net"
func issueToken() {}
func Start() { go issueToken(); _, _ = net.Listen("tcp", ":0") }`},
		{"uninvoked-closure", `package a
import "net"
func issueToken() {}
func Start() { f := func() { issueToken() }; _ = f; _, _ = net.Listen("tcp", ":0") }`},
		{"dead-false-branch", `package a
import "net"
func issueToken() {}
func Start() { if false { issueToken() }; _, _ = net.Listen("tcp", ":0") }`},
	}
	for _, tc := range bad {
		if got := evalSpecOnMap(t, map[string]string{"pkg/a/a.go": tc.src}, expr, scope); len(got) == 0 {
			t.Fatalf("bypass %q escaped %q", tc.name, expr)
		}
	}
}

func TestCheckLockOrderAndNoCallUnderLock(t *testing.T) {
	scope := []string{"pkg/a/"}
	lockOrderClean := `package a
import "sync"
type S struct{ aMu, bMu sync.Mutex }
func (s *S) OK(cond bool) {
	s.aMu.Lock()
	s.bMu.Lock()
	s.bMu.Unlock()
	s.aMu.Unlock()
	s.bMu.Lock()
	if cond { s.bMu.Unlock() } else { s.bMu.Unlock() }
	s.aMu.Lock()
	s.aMu.Unlock()
	s.bMu.Lock()
	if cond { return } else { s.bMu.Unlock() }
	s.aMu.Lock()
	s.aMu.Unlock()
}
`
	if got := evalSpecOnMap(t, map[string]string{"pkg/a/s.go": lockOrderClean}, "lock_order(aMu < bMu)", scope); len(got) != 0 {
		t.Fatalf("clean lock_order failed: %v", got)
	}

	lockOrderBad := []struct {
		name string
		src  string
	}{
		{"direct", `package a
import "sync"
type S struct{ aMu, bMu sync.Mutex }
func (s *S) Bad() { s.bMu.Lock(); s.aMu.Lock() }`},
		{"rlock", `package a
import "sync"
type S struct{ aMu sync.Mutex; bMu sync.RWMutex }
func (s *S) Bad() { s.bMu.RLock(); s.aMu.Lock() }`},
		{"helper", `package a
import "sync"
type S struct{ aMu, bMu sync.Mutex }
func (s *S) Bad() { s.bMu.Lock(); s.takeA() }
func (s *S) takeA() { s.aMu.Lock(); s.aMu.Unlock() }`},
		{"if-defer-escape", `package a
import "sync"
type S struct{ aMu, bMu sync.Mutex }
func (s *S) Bad(cond bool) { if cond { s.bMu.Lock(); defer s.bMu.Unlock() }; s.aMu.Lock() }`},
		{"if-nondefer-escape", `package a
import "sync"
type S struct{ aMu, bMu sync.Mutex }
func (s *S) Bad(cond bool) { if cond { s.bMu.Lock() }; s.aMu.Lock() }`},
		{"for-defer-escape", `package a
import "sync"
type S struct{ aMu, bMu sync.Mutex }
func (s *S) Bad(xs []int) { for range xs { s.bMu.Lock(); defer s.bMu.Unlock() }; s.aMu.Lock() }`},
		{"closure", `package a
import "sync"
type S struct{ aMu, bMu sync.Mutex }
func (s *S) Bad() { s.bMu.Lock(); func() { s.aMu.Lock() }() }`},
		{"select", `package a
import "sync"
type S struct{ aMu, bMu sync.Mutex }
func (s *S) Bad(ch chan int) { select { case <-ch: s.bMu.Lock(); s.aMu.Lock() } }`},
		{"type-switch", `package a
import "sync"
type S struct{ aMu, bMu sync.Mutex }
func (s *S) Bad(x any) { switch x.(type) { case int: s.bMu.Lock(); s.aMu.Lock() } }`},
		{"goroutine-body", `package a
import "sync"
type S struct{ aMu, bMu sync.Mutex }
func (s *S) Bad() { go func() { s.bMu.Lock(); s.aMu.Lock() }() }`},
	}
	for _, tc := range lockOrderBad {
		if got := evalSpecOnMap(t, map[string]string{"pkg/a/s.go": tc.src}, "lock_order(aMu < bMu)", scope); len(got) == 0 {
			t.Fatalf("lock_order bypass %q escaped", tc.name)
		}
	}

	noCallClean := `package a
import "sync"
type S struct{ mu sync.Mutex }
func emit() {}
func (s *S) OK() {
	s.mu.Lock()
	go emit()
	s.mu.Unlock()
	emit()
}
`
	if got := evalSpecOnMap(t, map[string]string{"pkg/a/s.go": noCallClean}, "no_call_under_lock(mu -> emit)", scope); len(got) != 0 {
		t.Fatalf("clean no_call_under_lock failed: %v", got)
	}
	noCallBad := `package a
import "sync"
type S struct{ mu sync.Mutex }
func emit() {}
func (s *S) Bad() {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer emit()
}
`
	if got := evalSpecOnMap(t, map[string]string{"pkg/a/s.go": noCallBad}, "no_call_under_lock(mu -> emit)", scope); len(got) == 0 {
		t.Fatalf("LIFO defer emit() while holding mu escaped no_call_under_lock")
	}
	pkgVsFieldOK := `package a
import "sync"
var mu sync.Mutex
type E struct{ mu sync.Mutex }
func ok(e *E) { mu.Lock(); e.mu.Lock(); e.mu.Unlock(); mu.Unlock() }
`
	if got := evalSpecOnMap(t, map[string]string{"pkg/a/s.go": pkgVsFieldOK}, "lock_order(mu < e.mu)", scope); len(got) != 0 {
		t.Fatalf("valid lock_order(mu < e.mu) failed: %v", got)
	}
	pkgVsFieldBad := `package a
import "sync"
var mu sync.Mutex
type E struct{ mu sync.Mutex }
func bad(e *E) { e.mu.Lock(); mu.Lock(); mu.Unlock(); e.mu.Unlock() }
`
	if got := evalSpecOnMap(t, map[string]string{"pkg/a/s.go": pkgVsFieldBad}, "lock_order(mu < e.mu)", scope); len(got) == 0 {
		t.Fatalf("reversed lock_order(mu < e.mu) escaped")
	}
}

func TestCheckSymbolPinForbidPatternAndFileParity(t *testing.T) {
	files := map[string]string{
		"pkg/a/a.go": `package a
var BuildVersion = "dev"
const BuildKind = "x"
type Runner struct{}
func (Runner) Top() {}
func Exported() {
	// bad_token in line comment
	/* bad_token in block comment */
	_ = "ok" // bad_token trailing comment
}
`,
		"pkg/a/web.js":   "const x = 'ok';\n",
		"pkg/a/copy.txt": "same\n",
		"pkg/b/copy.txt": "same\n",
	}
	scope := []string{"pkg/a/"}
	for _, okExpr := range []string{
		"symbol_pin(var: BuildVersion)",
		"symbol_pin(const: BuildKind)",
		"symbol_pin(type: Runner)",
		"symbol_pin(func: Exported)",
		`forbid_pattern("bad_token")`,
		"file_parity(pkg/a/copy.txt == pkg/b/copy.txt)",
	} {
		if got := evalSpecOnMap(t, files, okExpr, scope); len(got) != 0 {
			t.Fatalf("%q failed unexpectedly: %v", okExpr, got)
		}
	}
	for _, failExpr := range []string{
		"symbol_pin(func: Top)",
		"symbol_pin(var: BuildKind)",
		"symbol_pin(var: Missing)",
		`forbid_pattern("// bad_token")`,
		`forbid_pattern("const x =")`,
	} {
		if got := evalSpecOnMap(t, files, failExpr, scope); len(got) == 0 {
			t.Fatalf("%q passed unexpectedly", failExpr)
		}
	}
	files["pkg/b/copy.txt"] = "different\n"
	if got := evalSpecOnMap(t, files, "file_parity(pkg/a/copy.txt == pkg/b/copy.txt)", scope); len(got) == 0 {
		t.Fatalf("file_parity missed content mismatch")
	}

	reFiles := map[string]string{
		"pkg/a/ok.js":  "const x = medieval(1);\n",
		"pkg/a/bad.js": "const x = eval(1);\n",
	}
	for _, expr := range []string{`forbid_pattern("\beval\(")`, "forbid_pattern(`\\beval\\(`)"} {
		if got := evalSpecOnMap(t, reFiles, expr, []string{"pkg/a/ok.js"}); len(got) != 0 {
			t.Fatalf("%s falsely matched medieval(: %v", expr, got)
		}
		if got := evalSpecOnMap(t, reFiles, expr, []string{"pkg/a/bad.js"}); len(got) == 0 {
			t.Fatalf("%s failed to match real eval(", expr)
		}
	}
}

func TestCheckWave2GenericParenAndClosureLocks(t *testing.T) {
	scope := []string{"pkg/a/"}

	callCases := []struct {
		name     string
		expr     string
		src      string
		wantFail bool
	}{
		{
			name:     "forbid-parenthesized-callee",
			expr:     "forbid_call(os.OpenFile) func=Target",
			src:      "package a\nimport \"os\"\nfunc Target() { _, _ = (os.OpenFile)(\"x\", 0, 0) }",
			wantFail: true,
		},
		{
			name:     "forbid-generic-callee",
			expr:     "forbid_call(slices.Sort) func=Target",
			src:      "package a\nimport \"slices\"\nfunc Target(xs []int) { slices.Sort[[]int](xs) }",
			wantFail: true,
		},
		{
			name:     "require-generic-callee",
			expr:     "require_call(slices.Equal) func=Target",
			src:      "package a\nimport \"slices\"\nfunc Target(a, b []int) bool { return slices.Equal[[]int, int](a, b) }",
			wantFail: false,
		},
		{
			name:     "lock-order-parenthesized-lock",
			expr:     "lock_order(aMu < bMu)",
			src:      "package a\nimport \"sync\"\ntype S struct{ aMu, bMu sync.Mutex }\nfunc (s *S) Bad() { (s.bMu).Lock(); (s.aMu).Lock() }",
			wantFail: true,
		},
		{
			name: "lock-order-prebound-closure-under-lock",
			expr: "lock_order(aMu < bMu)",
			src: `package a
import "sync"
type S struct{ aMu, bMu sync.Mutex }
func (s *S) Bad() {
	cb := func() { s.aMu.Lock(); s.aMu.Unlock() }
	s.bMu.Lock()
	cb()
	s.bMu.Unlock()
}`,
			wantFail: true,
		},
		{
			name: "no-call-under-lock-prebound-closure",
			expr: "no_call_under_lock(mu -> emit)",
			src: `package a
import "sync"
type S struct{ mu sync.Mutex }
func emit() {}
func (s *S) Bad() {
	cb := func() { emit() }
	s.mu.Lock()
	cb()
	s.mu.Unlock()
}`,
			wantFail: true,
		},
		{
			name: "closure-defined-under-lock-called-after-unlock-ok",
			expr: "no_call_under_lock(mu -> emit)",
			src: `package a
import "sync"
type S struct{ mu sync.Mutex }
func emit() {}
func (s *S) OK() {
	s.mu.Lock()
	cb := func() { emit() }
	s.mu.Unlock()
	cb()
}`,
			wantFail: false,
		},
		{
			name: "lock-order-closure-defined-under-lock-called-after-unlock-ok",
			expr: "lock_order(aMu < bMu)",
			src: `package a
import "sync"
type S struct{ aMu, bMu sync.Mutex }
func (s *S) OK() {
	s.bMu.Lock()
	cb := func() { s.aMu.Lock(); s.aMu.Unlock() }
	s.bMu.Unlock()
	cb()
}`,
			wantFail: false,
		},
		{
			name: "call-order-chained-field-selector-exact",
			expr: "call_order(toggleMu.Lock < .write) func=Do",
			src: `package a
import "sync"
type S struct{ mu, toggleMu sync.Mutex }
func (s *S) write() { s.mu.Lock(); s.mu.Unlock() }
func (s *S) Do() { s.mu.Lock(); s.mu.Unlock(); s.write() }`,
			wantFail: true,
		},
		{
			name: "call-order-first-only-inside-second-fails",
			expr: "call_order(.Lock < .write) func=Do",
			src: `package a
import "sync"
type S struct{ mu sync.Mutex }
func (s *S) write() { s.mu.Lock(); s.mu.Unlock() }
func (s *S) Do() { s.write(); s.mu.Lock(); s.mu.Unlock() }`,
			wantFail: true,
		},
	}
	for _, tc := range callCases {
		t.Run(tc.name, func(t *testing.T) {
			got := evalSpecOnMap(t, map[string]string{"pkg/a/a.go": tc.src}, tc.expr, scope)
			if tc.wantFail && len(got) == 0 {
				t.Fatalf("%s unexpectedly passed %q", tc.name, tc.expr)
			}
			if !tc.wantFail && len(got) != 0 {
				t.Fatalf("%s unexpectedly failed %q: %v", tc.name, tc.expr, got)
			}
		})
	}
}

func TestCheckDSLAdversarialRound2(t *testing.T) {
	scope := []string{"pkg/a/"}
	cases := []checkDSLCase{
		{
			name: "type-switch-case-pointer-target",
			expr: "forbid_type_assert(Secret)",
			files: map[string]string{"pkg/a/a.go": `package a
type Secret struct{}
func Bad(x any) {
	switch x.(type) {
	case *Secret:
	}
}`},
			wantFail: true,
		},
		{
			name: "type-switch-multi-case-target",
			expr: "forbid_type_assert(Secret)",
			files: map[string]string{"pkg/a/a.go": `package a
type Secret struct{}
func Bad(x any) {
	switch x.(type) {
	case int, *Secret:
	}
}`},
			wantFail: true,
		},
		{
			name: "type-assert-target-type",
			expr: "forbid_type_assert(Secret)",
			files: map[string]string{"pkg/a/a.go": `package a
type Secret struct{}
func Bad(x any) { _ = x.(*Secret) }`},
			wantFail: true,
		},
		{
			name: "call-order-if-else-mutually-exclusive",
			expr: "call_order(first < second) func=Bad",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func Bad(cond bool) {
	if cond {
		first()
	} else {
		second()
	}
}`},
			wantFail: true,
		},
		{
			name: "call-order-early-return-branch-only",
			expr: "call_order(first < second) func=Bad",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func Bad(cond bool) {
	if cond {
		first()
		return
	}
	second()
}`},
			wantFail: true,
		},
		{
			name: "call-order-conditional-without-else",
			expr: "call_order(first < second) func=Bad",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func Bad(cond bool) {
	if cond {
		first()
	}
	second()
}`},
			wantFail: true,
		},
		{
			name: "call-order-loop-only-first",
			expr: "call_order(first < second) func=Bad",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func Bad(cond bool) {
	for cond {
		first()
	}
	second()
}`},
			wantFail: true,
		},
		{
			name: "call-order-clause-matches-before-the-case-that-calls-first",
			expr: "call_order(first < second) func=F",
			files: map[string]string{"pkg/a/a.go": `package a
func first() bool { return true }
func other() bool { return true }
func second() {}
func F(b bool, x int) {
	switch {
	case b:
	case first():
	}
	second()
}`},
			wantFail: true,
		},
		{
			name: "call-order-tagged-clause-matches-before-the-case-that-calls-first",
			expr: "call_order(first < second) func=F",
			files: map[string]string{"pkg/a/a.go": `package a
func first() bool { return true }
func other() bool { return true }
func second() {}
func F(b bool, x int) {
	switch b {
	case x > 1:
	case first():
	}
	second()
}`},
			wantFail: true,
		},
		{
			name: "call-order-break-before-the-case-that-calls-first",
			expr: "call_order(first < second) func=F",
			files: map[string]string{"pkg/a/a.go": `package a
func first() bool { return true }
func other() bool { return true }
func second() {}
func F(b bool, x int) {
	switch {
	case b:
		if x > 1 {
			break
		}
		first()
	case first():
	default:
	}
	second()
}`},
			wantFail: true,
		},
		{
			name: "call-order-clause-before-first-case-returns-ok",
			expr: "call_order(first < second) func=F",
			files: map[string]string{"pkg/a/a.go": `package a
func first() bool { return true }
func other() bool { return true }
func second() {}
func F(b bool, x int) {
	switch {
	case b:
		return
	case first():
	}
	second()
}`},
			wantFail: false,
		},
		{
			name: "call-order-first-case-expression-calls-first-ok",
			expr: "call_order(first < second) func=F",
			files: map[string]string{"pkg/a/a.go": `package a
func first() bool { return true }
func other() bool { return true }
func second() {}
func F(b bool, x int) {
	switch {
	case first():
	case b:
	}
	second()
}`},
			wantFail: false,
		},
		{
			name: "call-order-both-branches-dominate-ok",
			expr: "call_order(first < second) func=Good",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func Good(cond bool) {
	if cond {
		first()
	} else {
		first()
	}
	second()
}`},
			wantFail: false,
		},
		{
			name: "call-order-if-init-dominates-ok",
			expr: "call_order(first < second) func=Good",
			files: map[string]string{"pkg/a/a.go": `package a
func first() error { return nil }
func second() {}
func Good(ready bool) {
	if !ready {
		return
	}
	if err := first(); err != nil {
		return
	}
	second()
}`},
			wantFail: false,
		},
		{
			name: "call-order-early-return-other-branch-ok",
			expr: "call_order(first < second) func=Good",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func Good(cond bool) {
	if cond {
		return
	} else {
		first()
	}
	second()
}`},
			wantFail: false,
		},
		{
			name:     "forbid-pattern-crlf-dollar-anchor",
			expr:     `forbid_pattern("danger;$") in pkg/a/`,
			files:    map[string]string{"pkg/a/app.ts": "const x = danger;\r\n"},
			wantFail: true,
		},
		{
			name:     "forbid-pattern-exclude-all-fails-closed",
			expr:     `forbid_pattern("eval") in pkg/a/ exclude=pkg/a/app.ts`,
			files:    map[string]string{"pkg/a/app.ts": "eval(x)\n"},
			wantFail: true,
		},
		{
			name:     "forbid-pattern-single-quoted-regex",
			expr:     `forbid_pattern('eval\(') in pkg/a/`,
			files:    map[string]string{"pkg/a/app.ts": "eval(x)\n"},
			wantFail: true,
		},
	}
	runCheckDSLCases(t, cases, scope)
}

type checkDSLCase struct {
	name     string
	expr     string
	files    map[string]string
	wantFail bool
}

func runCheckDSLCases(t *testing.T, cases []checkDSLCase, scope []string) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := evalSpecOnMap(t, tc.files, tc.expr, scope)
			if tc.wantFail && len(got) == 0 {
				t.Fatalf("%s unexpectedly passed %q", tc.name, tc.expr)
			}
			if !tc.wantFail && len(got) != 0 {
				t.Fatalf("%s unexpectedly failed %q: %v", tc.name, tc.expr, got)
			}
		})
	}
}

func TestCheckDSLAdversarialReview(t *testing.T) {
	scope := []string{"pkg/a/"}
	cases := []checkDSLCase{
		{
			name: "symbol-pin-ignores-underscore-file-no-panic",
			expr: "symbol_pin(func: Pinned) in pkg/a/",
			files: map[string]string{
				"pkg/a/a.go":        "package a\nfunc Pinned() {}\n",
				"pkg/a/_scratch.go": "package a\nfunc Scratch() {}\n",
			},
			wantFail: false,
		},
		{
			name: "lock-walker-recursive-closure-no-stackoverflow",
			expr: "no_call_under_lock(mu -> ioCall) in pkg/a/",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
type S struct { mu sync.Mutex }
func ioCall() {}
func (s *S) Ok() {
	var rec func(int)
	rec = func(n int) {
		if n > 0 { rec(n - 1) }
	}
	s.mu.Lock()
	rec(1)
	s.mu.Unlock()
}`},
			wantFail: false,
		},
		{
			name: "lock-walker-catches-labeled-and-trylock-and-helper",
			expr: "no_call_under_lock(mu -> ioCall) in pkg/a/",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
type S struct { mu sync.Mutex }
func ioCall() {}
func (s *S) Bad() {
	if s.mu.TryLock() {
		defer s.mu.Unlock()
	L:
		ioCall()
		_ = func() { goto L }
	}
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-catches-helper-acquiring-lock",
			expr: "no_call_under_lock(mu -> ioCall) in pkg/a/",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
type S struct { mu sync.Mutex }
func ioCall() {}
func (s *S) lockHelper() { s.mu.Lock() }
func (s *S) Bad() {
	s.lockHelper()
	defer s.mu.Unlock()
	ioCall()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-arg-iife-acquires-lock-before-outer-call",
			expr: "no_call_under_lock(mu -> ioCall) func=Bad",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
type S struct { mu sync.Mutex }
func ioCall(int) {}
func (s *S) Bad() {
	ioCall(func() int { s.mu.Lock(); return 0 }())
	s.mu.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-conditional-defer-unlock-does-not-clear-caller-lock",
			expr: "no_call_under_lock(mu -> ioCall) func=Bad",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
type S struct { mu sync.Mutex }
func ioCall() {}
func (s *S) maybeRelease(b bool) {
	if b {
		defer s.mu.Unlock()
	}
}
func (s *S) Bad(b bool) {
	s.mu.Lock()
	s.maybeRelease(b)
	ioCall()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-early-return-skips-defer-unlock-keeps-caller-lock",
			expr: "no_call_under_lock(mu -> ioCall) func=Bad",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
type S struct { mu sync.Mutex }
func ioCall() {}
func (s *S) partialRelease(b bool) {
	if b {
		return
	} else {
		defer s.mu.Unlock()
	}
}
func (s *S) Bad(b bool) {
	s.mu.Lock()
	s.partialRelease(b)
	ioCall()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-deferred-helper-unlock-keeps-lock-until-return",
			expr: "no_call_under_lock(mu -> ioCall) func=Bad",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
type S struct { mu sync.Mutex }
func ioCall() {}
func (s *S) release() { s.mu.Unlock() }
func (s *S) Bad() {
	s.mu.Lock()
	defer s.release()
	ioCall()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-deferred-closure-unlock-keeps-lock-until-return",
			expr: "no_call_under_lock(mu -> ioCall) func=Bad",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
type S struct { mu sync.Mutex }
func ioCall() {}
func (s *S) Bad() {
	s.mu.Lock()
	defer func() { s.mu.Unlock() }()
	ioCall()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-short-circuit-rhs-unlock-does-not-clear-lock",
			expr: "no_call_under_lock(mu -> ioCall) func=Bad",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
type S struct { mu sync.Mutex }
func ioCall() {}
func (s *S) release() bool { s.mu.Unlock(); return true }
func (s *S) Bad(b bool) {
	s.mu.Lock()
	_ = b && s.release()
	ioCall()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-helper-early-return-before-unlock-keeps-lock",
			expr: "no_call_under_lock(mu -> ioCall) func=Bad",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
type S struct { mu sync.Mutex }
func ioCall() {}
func (s *S) maybeUnlock(b bool) {
	if b {
		return
	}
	s.mu.Unlock()
}
func (s *S) Bad(b bool) {
	s.mu.Lock()
	s.maybeUnlock(b)
	ioCall()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-helper-unlock-on-every-return-clears-lock",
			expr: "no_call_under_lock(mu -> ioCall) func=Good",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
type S struct { mu sync.Mutex }
func ioCall() {}
func (s *S) alwaysUnlock(b bool) {
	if b {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
}
func (s *S) Good(b bool) {
	s.mu.Lock()
	s.alwaysUnlock(b)
	ioCall()
}`},
			wantFail: false,
		},
		{
			name: "lock-walker-unconditional-if-else-defer-unlock-clears-caller-lock",
			expr: "no_call_under_lock(mu -> ioCall) func=Good",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
type S struct { mu sync.Mutex }
func ioCall() {}
func (s *S) alwaysRelease(b bool) {
	if b {
		defer s.mu.Unlock()
	} else {
		defer s.mu.Unlock()
	}
}
func (s *S) Good(b bool) {
	s.mu.Lock()
	s.alwaysRelease(b)
	ioCall()
}`},
			wantFail: false,
		},
		{
			name: "call-order-rejects-conditional-helper-and-switch-break",
			expr: "call_order(first < second) func=Bad",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func maybeFirst(ok bool) { if ok { first() } }
func Bad(x int) {
	switch x {
	case 1:
		break
	default:
		maybeFirst(false)
	}
	second()
}`},
			wantFail: true,
		},
		{
			name: "call-order-accepts-unconditional-helper",
			expr: "call_order(first < second) func=Good",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func mustFirst() { first() }
func Good() {
	mustFirst()
	second()
}`},
			wantFail: false,
		},
		{
			name: "forbid-call-catches-dead-false-if-init",
			expr: "forbid_call(os.Stat) in pkg/a/",
			files: map[string]string{"pkg/a/a.go": `package a
import "os"
func Bad() {
	if _, err := os.Stat("x"); false {
		_ = err
	}
}`},
			wantFail: true,
		},
		{
			name: "forbid-call-blank-closure-not-counted-for-require",
			expr: "require_call(mustRun) func=Bad",
			files: map[string]string{"pkg/a/a.go": `package a
func mustRun() {}
func Bad() {
	_ = func() { mustRun() }
}`},
			wantFail: true,
		},
		{
			name: "require-call-uninvoked-local-closure-not-counted",
			expr: "require_call(mustRun) func=Bad",
			files: map[string]string{"pkg/a/a.go": `package a
func mustRun() {}
func Bad() {
	f := func() { mustRun() }
	g := f
	_ = g
}`},
			wantFail: true,
		},
		{
			name: "require-call-invoked-local-closure-passes",
			expr: "require_call(mustRun) func=Good",
			files: map[string]string{"pkg/a/a.go": `package a
func mustRun() {}
func Good() {
	f := func() { mustRun() }
	f()
}`},
			wantFail: false,
		},
		{
			name: "lock-walker-loop-carried-lock-caught-on-second-iteration",
			expr: "no_call_under_lock(mu -> ioCall) func=Bad",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
type S struct { mu sync.Mutex }
func ioCall() {}
func (s *S) Bad() {
	for i := 0; i < 2; i++ {
		ioCall()
		if i > 0 {
			s.mu.Unlock()
		}
		s.mu.Lock()
	}
	s.mu.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-range-loop-carried-lock-caught",
			expr: "no_call_under_lock(mu -> ioCall) func=Bad",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
type S struct { mu sync.Mutex }
func ioCall() {}
func (s *S) Bad(xs []int) {
	for range xs {
		ioCall()
		s.mu.Lock()
	}
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-switch-later-case-unlock-does-not-clear-earlier-match",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
type S struct { mu sync.Mutex }
func emit() {}
func (s *S) release() bool { s.mu.Unlock(); return true }
func (s *S) Start(b bool) {
	s.mu.Lock()
	switch {
	case b:
	case s.release():
	}
	emit()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-switch-first-case-unconditional-unlock-passes",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
type S struct { mu sync.Mutex }
func emit() {}
func (s *S) release() bool { s.mu.Unlock(); return true }
func (s *S) Start(b bool) {
	s.mu.Lock()
	switch {
	case s.release():
	case b:
	}
	emit()
}`},
			wantFail: false,
		},
		{
			name: "lock-walker-trylock-negated-guard-early-return-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
type S struct { mu sync.Mutex }
func emit() {}
func (s *S) Start() {
	if !s.mu.TryLock() {
		return
	}
	emit()
	s.mu.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-trylock-negated-guard-failure-branch-safe",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
type S struct { mu sync.Mutex }
func emit() {}
func (s *S) Start() {
	if !s.mu.TryLock() {
		emit()
		return
	}
	s.mu.Unlock()
}`},
			wantFail: false,
		},
		{
			name: "lock-walker-trylock-local-var-negated-guard-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
type S struct { mu sync.Mutex }
func emit() {}
func (s *S) Start() {
	if ok := s.mu.TryLock(); !ok {
		return
	}
	emit()
	s.mu.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-trylock-negated-or-guard-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
type S struct { mu sync.Mutex }
func emit() {}
func (s *S) Start(ready bool) {
	if !ready || !s.mu.TryLock() {
		return
	}
	emit()
	s.mu.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-trylock-tagless-switch-negated-guard-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
type S struct { mu sync.Mutex }
func emit() {}
func (s *S) Start() {
	switch {
	case !s.mu.TryLock():
		return
	}
	emit()
	s.mu.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-loop-conditional-break-preserves-lock-after-loop",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
type S struct { mu sync.Mutex }
func emit() {}
func (s *S) Start(ready bool) {
	for {
		s.mu.Lock()
		if ready {
			break
		}
		s.mu.Unlock()
	}
	emit()
	s.mu.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-loop-break-after-unlock-passes",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
type S struct { mu sync.Mutex }
func emit() {}
func (s *S) Start(ready bool) {
	for {
		s.mu.Lock()
		s.mu.Unlock()
		if ready {
			break
		}
	}
	emit()
}`},
			wantFail: false,
		},
		{
			name: "lock-walker-loop-conditional-continue-carries-lock",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
type S struct { mu sync.Mutex }
func emit() {}
func (s *S) Start(skip bool) {
	for i := 0; i < 2; i++ {
		emit()
		s.mu.Lock()
		if skip {
			continue
		}
		s.mu.Unlock()
	}
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-labeled-break-out-of-switch-preserves-lock",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
type S struct { mu sync.Mutex }
func emit() {}
func (s *S) Start(x int) {
Loop:
	for {
		s.mu.Lock()
		switch x {
		case 1:
			break Loop
		}
		s.mu.Unlock()
	}
	emit()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-helper-mutex-param-propagates-to-caller",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func take(m *sync.Mutex) { m.Lock() }
func Start() {
	take(&mu)
	emit()
	mu.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-helper-mutex-param-release-clears-caller",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func release(m *sync.Mutex) { m.Unlock() }
func Start() {
	mu.Lock()
	release(&mu)
	emit()
}`},
			wantFail: false,
		},
		{
			name: "lock-walker-helper-transitive-mutex-param-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
type S struct { mu sync.Mutex }
func emit() {}
func takeInner(x *sync.Mutex) { x.Lock() }
func takeOuter(m *sync.Mutex) { takeInner(m) }
func (s *S) Start() {
	takeOuter(&s.mu)
	emit()
	s.mu.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-closure-mutex-param-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func Start() {
	take := func(m *sync.Mutex) { m.Lock() }
	take(&mu)
	emit()
	mu.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-go-callee-expr-evaluated-synchronously",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func launch() func() { mu.Lock(); return func() {} }
func Start() {
	go launch()()
	emit()
	mu.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-go-launched-func-body-stays-separate",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func worker() { mu.Lock() }
func Start() {
	go worker()
	emit()
}`},
			wantFail: false,
		},
		{
			name: "lock-walker-switch-fallthrough-propagates-lock-to-next-case",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func Start(n int) {
	switch n {
	case 0:
		mu.Lock()
		fallthrough
	case 1:
		emit()
		if n == 0 {
			mu.Unlock()
		}
	}
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-defer-emit-after-unlock-passes",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func Start() {
	mu.Lock()
	defer emit()
	mu.Unlock()
}`},
			wantFail: false,
		},
		{
			name: "lock-walker-defer-emit-before-lock-caught-at-exit",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func Start() {
	defer emit()
	mu.Lock()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-defer-lifo-unlock-before-emit-passes",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func Start() {
	mu.Lock()
	defer emit()
	defer mu.Unlock()
}`},
			wantFail: false,
		},
		{
			name: "lock-walker-defer-lifo-emit-before-unlock-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func Start() {
	mu.Lock()
	defer mu.Unlock()
	defer emit()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-reassigned-closure-var-clears-stale-unlock",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func noop() {}
func Start() {
	f := func() { mu.Unlock() }
	f = noop
	mu.Lock()
	f()
	emit()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-multireturn-reassignment-clears-stale-closure",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func getNoop() (func(), error) { return func() {}, nil }
func Start() {
	f := func() { mu.Unlock() }
	f, _ = getNoop()
	mu.Lock()
	f()
	emit()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-conditional-reassignment-outer-func-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func noop() {}
func Start(b bool) {
	f := func() { mu.Unlock() }
	if b {
		f = noop
	}
	mu.Lock()
	f()
	emit()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-branch-local-shadowing-preserves-outer",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func noop() {}
func Start(b bool) {
	f := func() { mu.Unlock() }
	if b {
		f := noop
		_ = f
	}
	if b {
		var f func()
		f = noop
		_ = f
	}
	mu.Lock()
	f()
	emit()
}`},
			wantFail: false,
		},
		{
			name: "lock-walker-terminating-branch-reassignment-ignored",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func noop() {}
func Start(b bool) {
	f := func() { mu.Unlock() }
	if b {
		f = noop
		return
	}
	mu.Lock()
	f()
	emit()
}`},
			wantFail: false,
		},
		{
			name: "lock-walker-switch-fallthrough-and-loop-reassignment",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func noop() {}
func Start(n int) {
	f := func() { mu.Unlock() }
	switch n {
	case 1:
		f = noop
		fallthrough
	case 2:
		mu.Lock()
		f()
		emit()
	}
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-loop-reassignment-next-iteration-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func noop() {}
func Start() {
	f := func() { mu.Unlock() }
	for i := 0; i < 2; i++ {
		mu.Lock()
		f()
		emit()
		f = noop
	}
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-transitive-local-func-alias-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func take() { mu.Lock() }
func emit() {}
func Start() {
	f := take
	g := f
	g()
	emit()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-transitive-alias-chain-value-semantics-and-swap",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func take() { mu.Lock() }
func noop() {}
func emit() {}
func Start() {
	f := take
	g := f
	h := g
	f = noop
	f, h = h, f
	f()
	emit()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-transitive-alias-deferred-and-conditional-defer-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func noop() {}
func emit() {}
func helper(b bool) {
	f := func() { mu.Unlock() }
	mu.Lock()
	defer func() { f() }()
	if b {
		f = noop
	}
}
func Start(b bool) {
	helper(b)
	emit()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-deferred-func-arg-captured-at-registration",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func noop() {}
func release() { mu.Unlock() }
func emit() {}
func Start() {
	f := noop
	defer func(g func()) { g(); emit() }(f)
	f = release
	_ = f
	mu.Lock()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-deferred-helper-func-arg-captured-at-registration",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func noop() {}
func release() { mu.Unlock() }
func emit() {}
func run(g func()) {
	g()
	emit()
}
func Start() {
	f := noop
	defer run(f)
	f = release
	_ = f
	mu.Lock()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-deferred-mutex-arg-captured-at-registration",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu, other sync.Mutex
func emit() {}
func helper() {
	m := &other
	defer func(l *sync.Mutex) { l.Unlock() }(m)
	m = &mu
	_ = m
	mu.Lock()
}
func Start() {
	helper()
	emit()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-local-mutex-pointer-alias-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func Start() {
	m := &mu
	m.Lock()
	emit()
	m.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-local-mutex-alias-unlock-clears-lock",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func Start() {
	m := &mu
	m.Lock()
	m.Unlock()
	emit()
}`},
			wantFail: false,
		},
		{
			name: "lock-walker-local-mutex-alias-chain-and-lock-order",
			expr: "lock_order(a < b) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var a, b sync.Mutex
func Start() {
	m := &a
	m2 := m
	b.Lock()
	m2.Lock()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-local-mutex-conditional-alias-reassignment-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu, other sync.Mutex
func emit() {}
func Start(cond bool) {
	m := &mu
	if cond {
		m = &other
	}
	mu.Lock()
	m.Unlock()
	emit()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-local-mutex-method-value-captured-before-reassignment",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu, other sync.Mutex
func emit() {}
func Start() {
	m := &other
	u := m.Unlock
	m = &mu
	_ = m
	mu.Lock()
	u()
	emit()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-select-recv-lhs-not-evaluated-on-default",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
var slot int
func emit() {}
func release() *int {
	mu.Unlock()
	return &slot
}
func Start(ch chan int) {
	mu.Lock()
	select {
	case *release() = <-ch:
	default:
	}
	emit()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-select-recv-lhs-evaluated-when-only-case",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
var slot int
func emit() {}
func release() *int {
	mu.Unlock()
	return &slot
}
func Start(ch chan int) {
	mu.Lock()
	select {
	case *release() = <-ch:
	}
	emit()
}`},
			wantFail: false,
		},
		{
			name: "lock-walker-go-named-helper-body-analyzed-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func worker() {
	mu.Lock()
	emit()
	mu.Unlock()
}
func Start() {
	go worker()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-go-local-func-var-body-analyzed-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func Start() {
	f := func() {
		mu.Lock()
		emit()
		mu.Unlock()
	}
	go f()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-go-helper-lock-does-not-leak-to-caller",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func take() {
	mu.Lock()
}
func Start() {
	go take()
	emit()
}`},
			wantFail: false,
		},
		{
			name: "call-order-helper-early-return-before-first-rejected",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func helper(b bool) {
	if b {
		return
	}
	first()
}
func Start(b bool) {
	helper(b)
	second()
}`},
			wantFail: true,
		},
		{
			name: "call-order-helper-early-return-after-first-accepted",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func helper(b bool) {
	first()
	if b {
		return
	}
}
func Start(b bool) {
	helper(b)
	second()
}`},
			wantFail: false,
		},
		{
			name: "call-order-iife-early-return-before-first-rejected",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func Start(b bool) {
	func() {
		if b {
			return
		}
		first()
	}()
	second()
}`},
			wantFail: true,
		},
		{
			name: "call-order-helper-contains-first-then-second-accepted",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func helper() {
	first()
	second()
}
func Start() {
	helper()
}`},
			wantFail: false,
		},
		{
			name: "call-order-helper-contains-second-before-first-rejected",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func helper() {
	second()
	first()
}
func Start() {
	helper()
}`},
			wantFail: true,
		},
		{
			name: "call-order-helper-conditional-first-before-second-rejected",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func helper(b bool) {
	if b {
		first()
	}
	second()
}
func Start(b bool) {
	helper(b)
}`},
			wantFail: true,
		},
		{
			name: "call-order-local-func-alias-second-before-first-rejected",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func Start() {
	f := second
	f()
	first()
	second()
}`},
			wantFail: true,
		},
		{
			name: "call-order-transitive-func-alias-rejected",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func Start() {
	f := second
	g := f
	g()
	first()
	second()
}`},
			wantFail: true,
		},
		{
			name: "call-order-local-closure-second-after-first-accepted",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func Start() {
	f := func() { second() }
	first()
	f()
}`},
			wantFail: false,
		},
		{
			name: "call-order-local-closure-second-before-first-rejected",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func Start() {
	f := func() { second() }
	f()
	first()
}`},
			wantFail: true,
		},
		{
			name: "call-order-conditional-alias-first-reassigned-rejected",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func noop() {}
func Start(b bool) {
	f := first
	if b {
		f = noop
	}
	f()
	second()
}`},
			wantFail: true,
		},
		{
			name: "call-order-local-alias-first-then-second-accepted",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func Start() {
	f := first
	f()
	second()
}`},
			wantFail: false,
		},
		{
			name: "call-order-helper-func-param-second-before-first-rejected",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func run(g func()) { g() }
func Start() {
	run(second)
	first()
	second()
}`},
			wantFail: true,
		},
		{
			name: "call-order-helper-func-param-after-first-accepted",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func run(g func()) {
	first()
	g()
}
func Start() {
	run(func() { second() })
}`},
			wantFail: false,
		},
		{
			name: "call-order-pkg-var-alias-second-before-first-rejected",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
var triggerSecond = second
func Start() {
	triggerSecond()
	first()
	second()
}`},
			wantFail: true,
		},
		{
			name: "call-order-cross-file-import-alias-param-rejected",
			expr: "call_order(issueToken < net.Listen) func=Start",
			files: map[string]string{
				"pkg/a/a.go": `package a
import n "net"
func issueToken() {}
func Start() {
	run(n.Listen)
	issueToken()
}`,
				"pkg/a/b.go": `package a
func run(g func(string, string) (any, error)) {
	_, _ = g("tcp", ":0")
}`,
			},
			wantFail: true,
		},
		{
			name: "call-order-defer-second-before-first-accepted",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func Start() {
	defer second()
	first()
}`},
			wantFail: false,
		},
		{
			name: "call-order-defer-lifo-second-then-first-accepted",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func Start() {
	defer second()
	defer first()
}`},
			wantFail: false,
		},
		{
			name: "call-order-defer-lifo-first-then-second-rejected",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func Start() {
	defer first()
	defer second()
}`},
			wantFail: true,
		},
		{
			name: "call-order-defer-second-early-return-before-first-rejected",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func Start(b bool) {
	defer second()
	if b {
		return
	}
	first()
}`},
			wantFail: true,
		},
		{
			name: "call-order-defer-alias-captured-at-registration-rejected",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func Start() {
	f := second
	defer f()
	f = first
}`},
			wantFail: true,
		},
		{
			name: "call-order-defer-arg-evaluated-at-registration-rejected",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() int { return 1 }
func noop(int) {}
func Start() {
	defer noop(second())
	first()
}`},
			wantFail: true,
		},
		{
			name: "call-order-conditional-defer-first-before-defer-second-rejected",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func Start(b bool) {
	defer second()
	if b {
		defer first()
	}
}`},
			wantFail: true,
		},
		{
			name: "require-call-method-receiver-A-empty-does-not-credit-B-rejected",
			expr: "require_call(first) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
type A struct{}
func (A) Check() {}
type B struct{}
func (B) Check() { first() }
func Start() {
	a := A{}
	a.Check()
}`},
			wantFail: true,
		},
		{
			name: "require-call-method-receiver-B-calls-first-accepted",
			expr: "require_call(first) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
type A struct{}
func (A) Check() {}
type B struct{}
func (B) Check() { first() }
func Start() {
	b := B{}
	b.Check()
}`},
			wantFail: false,
		},
		{
			name: "require-call-ambiguous-interface-receiver-rejected",
			expr: "require_call(first) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
type Checker interface{ Check() }
type A struct{}
func (A) Check() {}
type B struct{}
func (B) Check() { first() }
func Start(c Checker) {
	c.Check()
}`},
			wantFail: true,
		},
		{
			name: "require-call-ambiguous-interface-receiver-all-call-first-accepted",
			expr: "require_call(first) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
type Checker interface{ Check() }
type A struct{}
func (A) Check() { first() }
type B struct{}
func (B) Check() { first() }
func Start(c Checker) {
	c.Check()
}`},
			wantFail: false,
		},
		{
			name: "require-call-local-func-alias-accepted",
			expr: "require_call(first) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func Start() {
	f := first
	f()
}`},
			wantFail: false,
		},
		{
			name: "require-call-transitive-func-alias-accepted",
			expr: "require_call(first) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func Start() {
	f := first
	g := f
	g()
}`},
			wantFail: false,
		},
		{
			name: "require-call-reassigned-func-alias-rejected",
			expr: "require_call(first) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func noop() {}
func Start() {
	f := first
	f = noop
	f()
}`},
			wantFail: true,
		},
		{
			name: "require-call-helper-func-param-accepted",
			expr: "require_call(first) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func run(g func()) { g() }
func Start() {
	run(first)
}`},
			wantFail: false,
		},
		{
			name: "require-call-bound-method-value-respects-receiver-rejected",
			expr: "require_call(first) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
type A struct{}
func (A) Check() {}
type B struct{}
func (B) Check() { first() }
func run(g func()) { g() }
func Start() {
	a := A{}
	f := a.Check
	run(f)
}`},
			wantFail: true,
		},
		{
			name: "call-order-for-body-first-then-post-second-accepted",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func Start() {
	for i := 0; i < 1; second() {
		first()
		i++
	}
}`},
			wantFail: false,
		},
		{
			name: "call-order-for-continue-before-first-then-post-second-rejected",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func Start(b bool) {
	for i := 0; i < 2; second() {
		if b {
			continue
		}
		first()
	}
}`},
			wantFail: true,
		},
		{
			name: "call-order-for-continue-after-first-then-post-second-accepted",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func Start(b bool) {
	for i := 0; i < 2; second() {
		first()
		if b {
			continue
		}
	}
}`},
			wantFail: false,
		},
		{
			name: "call-order-switch-case-expr-first-then-body-second-accepted",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() bool { return true }
func second() {}
func Start() {
	switch {
	case first():
		second()
	}
}`},
			wantFail: false,
		},
		{
			name: "call-order-switch-multi-case-expr-short-circuit-rejected",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func cond() bool { return true }
func first() bool { return true }
func second() {}
func Start() {
	switch {
	case cond(), first():
		second()
	}
}`},
			wantFail: true,
		},
		{
			name: "call-order-switch-earlier-case-expr-first-dominates-default-accepted",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() bool { return false }
func second() {}
func Start() {
	switch {
	case first():
		return
	default:
		second()
	}
}`},
			wantFail: false,
		},
		{
			name: "call-order-select-chan-operand-first-dominates-body-second-accepted",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() <-chan int { return nil }
func second() {}
func Start() {
	select {
	case <-first():
		second()
	default:
	}
}`},
			wantFail: false,
		},
		{
			name: "call-order-select-chan-operand-first-dominates-post-select-second-accepted",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() <-chan int { return nil }
func second() {}
func Start() {
	select {
	case <-first():
	default:
	}
	second()
}`},
			wantFail: false,
		},
		{
			name: "forbid-call-local-helper-alias-caught",
			expr: "forbid_call(os.WriteFile) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "os"
func write() { _ = os.WriteFile("x", nil, 0600) }
func Start() {
	f := write
	f()
}`},
			wantFail: true,
		},
		{
			name: "forbid-call-transitive-local-helper-alias-and-ref-caught",
			expr: "forbid_call(os.WriteFile) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "os"
func write() { fn := os.WriteFile; _ = fn }
func Start() {
	f := write
	g := f
	g()
}`},
			wantFail: true,
		},
		{
			name: "forbid-call-method-value-alias-caught",
			expr: "forbid_call(os.WriteFile) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "os"
type S struct{}
func (S) write() { _ = os.WriteFile("x", nil, 0600) }
func Start(s S) {
	f := s.write
	f()
}`},
			wantFail: true,
		},
		{
			name: "forbid-call-shadowed-param-does-not-follow-unrelated-helper",
			expr: "forbid_call(os.WriteFile) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "os"
func write() { _ = os.WriteFile("x", nil, 0600) }
func Start(write bool) {
	if write {
		_ = write
	}
}`},
			wantFail: false,
		},
		{
			name: "forbid-type-assert-catches-interface-conv-and-composite",
			expr: "forbid_type_assert(Conn) in pkg/a/",
			files: map[string]string{"pkg/a/a.go": `package a
type Conn struct{}
type BadIface interface{ Close() }
func Bad(c *Conn) {
	items := []any{c}
	_ = items[0].(BadIface)
}`},
			wantFail: true,
		},
		{
			name: "forbid-type-assert-per-func-scope-no-cross-func-leak",
			expr: "forbid_type_assert(Conn) in pkg/a/",
			files: map[string]string{"pkg/a/a.go": `package a
type Conn struct{}
type Other struct{}
type BadIface interface{ Close() }
func F1(c *Conn) { x := any(c); _ = x }
func F2(o *Other) { x := any(o); _ = x.(BadIface) }`},
			wantFail: false,
		},
		{
			name:     "forbid-pattern-func-scoped",
			expr:     `forbid_pattern("danger") in pkg/a/ func=Target`,
			files:    map[string]string{"pkg/a/app.ts": "export function Other() { danger(); }\nexport function Target() { safe(); }\n"},
			wantFail: false,
		},
		{
			name:     "forbid-pattern-func-scoped-catches-inside",
			expr:     `forbid_pattern("danger") in pkg/a/ func=Target`,
			files:    map[string]string{"pkg/a/app.ts": "export function Other() { safe(); }\nexport function Target() { danger(); }\n"},
			wantFail: true,
		},
		{
			name:     "forbid-pattern-url-scheme-ignores-comment",
			expr:     `forbid_pattern("https://bad.example") in pkg/a/`,
			files:    map[string]string{"pkg/a/app.ts": "// https://bad.example\nexport const ok = 1;\n"},
			wantFail: false,
		},
		{
			name: "lock-walker-callback-preserves-lexical-mutex-alias-across-helper",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func run(f func()) { f() }
func Start() {
	m := &mu
	run(func() { m.Lock() })
	emit()
	mu.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-callback-preserves-lexical-alias-across-nested-helpers",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func run2(f func()) { f() }
func run1(f func()) { run2(f) }
func Start() {
	m := &mu
	run1(func() { m.Lock() })
	emit()
	mu.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-callback-lexical-unlock-across-helper-clears-lock",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func run(f func()) { f() }
func Start() {
	mu.Lock()
	m := &mu
	run(func() { m.Unlock() })
	emit()
}`},
			wantFail: false,
		},
		{
			name: "lock-walker-callback-memo-distinguishes-updated-lexical-alias",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu, other sync.Mutex
func emit() {}
func run(f func()) { f() }
func Start() {
	m := &other
	f := func() { m.Lock() }
	run(f)
	m = &mu
	run(f)
	emit()
	mu.Unlock()
	other.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-pkg-var-func-alias-acquires-lock-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func take() { mu.Lock() }
var acquire = take
func Start() {
	acquire()
	emit()
	mu.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-pkg-var-closure-acquires-lock-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
var acquire = func() { mu.Lock() }
func Start() {
	acquire()
	emit()
	mu.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-pkg-var-method-value-acquires-lock-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
var lockMu = mu.Lock
func Start() {
	lockMu()
	emit()
	mu.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-pkg-var-release-clears-lock-passes",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
var release = mu.Unlock
func Start() {
	mu.Lock()
	release()
	emit()
}`},
			wantFail: false,
		},
		{
			name: "lock-walker-pkg-var-forbidden-call-alias-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
var notify = emit
func Start() {
	mu.Lock()
	notify()
	mu.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "call-order-callback-preserves-lexical-alias-across-helper",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func run(f func()) { f() }
func Start() {
	g := second
	run(func() { g() })
	first()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-pkg-var-method-value-ignores-caller-local-shadow",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu, other sync.Mutex
func emit() {}
var lockMu = mu.Lock
func Start() {
	mu := &other
	_ = mu
	lockMu()
	emit()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-pkg-var-cycle-terminates",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
var a func()
var b = a
func init() { a = b }
func Start() {
	mu.Lock()
	mu.Unlock()
	a = b
	b()
	emit()
}`},
			wantFail: false,
		},
		{
			name: "require-call-callback-preserves-lexical-receiver-across-helper",
			expr: "require_call(guard) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func guard() {}
type Good struct{}
func (Good) Check() { guard() }
type Bad struct{}
func (Bad) Check() {}
func run(f func()) { f() }
func Start() {
	c := Good{}
	run(func() { c.Check() })
}`},
			wantFail: false,
		},
		{
			name: "lock-walker-panic-runs-deferred-emit-under-lock-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func Start() {
	defer func() { recover() }()
	mu.Lock()
	defer mu.Unlock()
	defer emit()
	panic("oops")
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-panic-runs-deferred-unlock-before-emit-passes",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func Start() {
	defer func() { recover() }()
	mu.Lock()
	defer emit()
	defer mu.Unlock()
	panic("oops")
}`},
			wantFail: false,
		},
		{
			name: "lock-walker-panic-without-recover-still-checks-defers-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func Start() {
	mu.Lock()
	defer mu.Unlock()
	defer emit()
	panic("fatal")
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-recovered-panic-helper-leaks-lock-to-caller-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func risky() {
	defer func() { recover() }()
	mu.Lock()
	panic("oops")
}
func Start() {
	risky()
	emit()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-unrecovered-panic-guard-does-not-leak-lock-passes",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func guard(bad bool) {
	mu.Lock()
	if bad {
		panic("fatal")
	}
	mu.Unlock()
}
func Start(bad bool) {
	guard(bad)
	emit()
}`},
			wantFail: false,
		},
		{
			name: "call-order-panic-runs-deferred-second-before-first-rejected",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func Start(bad bool) {
	defer second()
	if bad {
		panic("oops")
	}
	first()
}`},
			wantFail: true,
		},
		{
			name: "call-order-switch-explicit-break-after-first-accepted",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func Start(n int) {
	switch n {
	case 0:
		first()
		break
	default:
		first()
	}
	second()
}`},
			wantFail: false,
		},
		{
			name: "call-order-switch-conditional-break-before-first-rejected",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func Start(n int, cond bool) {
	switch n {
	case 0:
		if cond {
			break
		}
		first()
	default:
		first()
	}
	second()
}`},
			wantFail: true,
		},
		{
			name: "call-order-switch-conditional-break-after-first-accepted",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func Start(n int, cond bool) {
	switch n {
	case 0:
		if cond {
			first()
			break
		}
		first()
	default:
		first()
	}
	second()
}`},
			wantFail: false,
		},
		{
			name: "call-order-select-explicit-break-after-first-accepted",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func Start(a, b chan int) {
	select {
	case <-a:
		first()
		break
	case <-b:
		first()
	}
	second()
}`},
			wantFail: false,
		},
		{
			name: "call-order-switch-labeled-break-to-outer-loop-accepted",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func Start(n int) {
outer:
	for {
		switch n {
		case 0:
			break outer
		default:
			first()
		}
		second()
	}
}`},
			wantFail: false,
		},
		{
			name: "lock-walker-helper-callback-reassigns-captured-unlock-to-noop-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func noop() {}
func run(f func()) { f() }
func Start() {
	f := func() { mu.Unlock() }
	run(func() { f = noop })
	mu.Lock()
	f()
	emit()
	mu.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-helper-callback-unconditionally-sets-unlock-passes",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func noop() {}
func run(f func()) { f() }
func Start() {
	f := noop
	run(func() { f = func() { mu.Unlock() } })
	mu.Lock()
	f()
	emit()
}`},
			wantFail: false,
		},
		{
			name: "lock-walker-helper-callback-conditional-reassign-to-noop-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func noop() {}
func maybeRun(cond bool, f func()) {
	if cond {
		f()
	}
}
func Start(cond bool) {
	f := func() { mu.Unlock() }
	maybeRun(cond, func() { f = noop })
	mu.Lock()
	f()
	emit()
	mu.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-nested-helper-callback-reassigns-captured-var-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func noop() {}
func run2(f func()) { f() }
func run1(f func()) { run2(f) }
func Start() {
	f := func() { mu.Unlock() }
	run1(func() { f = noop })
	mu.Lock()
	f()
	emit()
	mu.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-helper-sequential-callbacks-share-captured-write-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu, other sync.Mutex
func emit() {}
func run2(a, b func()) { a(); b() }
func Start() {
	m := &other
	run2(func() { m = &mu }, func() { m.Lock() })
	emit()
	mu.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-helper-early-return-after-callback-write-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func noop() {}
func run(cond bool, f func()) {
	if cond {
		f()
		return
	}
}
func Start(cond bool) {
	f := func() { mu.Unlock() }
	run(cond, func() { f = noop })
	mu.Lock()
	f()
	emit()
	mu.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "call-order-helper-callback-reassigns-captured-var-caught",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func run(f func()) { f() }
func Start() {
	f := first
	run(func() { f = second })
	f()
	first()
}`},
			wantFail: true,
		},
		{
			name: "call-order-loop-back-edge-carries-first-before-second-accepted",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func Start() {
	f := first
	for i := 0; i < 2; i++ {
		f()
		f = second
	}
}`},
			wantFail: false,
		},
		{
			name: "call-order-loop-back-edge-conditional-first-before-second-rejected",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func noop() {}
func Start(cond bool) {
	f := noop
	for i := 0; i < 2; i++ {
		if cond {
			first()
		}
		f()
		f = second
	}
}`},
			wantFail: true,
		},
		{
			name: "call-order-loop-back-edge-continue-before-first-rejected",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func noop() {}
func Start(cond bool) {
	f := noop
	for i := 0; i < 2; i++ {
		f()
		f = second
		if cond {
			continue
		}
		first()
	}
}`},
			wantFail: true,
		},
		{
			name: "call-order-loop-zero-iteration-exit-still-rejects-post-loop-second",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func noop() {}
func Start(n int) {
	f := first
	for i := 0; i < n; i++ {
		f()
		f = noop
	}
	second()
}`},
			wantFail: true,
		},
		{
			name: "call-order-range-back-edge-carries-first-before-second-accepted",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func Start(items []int) {
	f := first
	for range items {
		f()
		f = second
	}
}`},
			wantFail: false,
		},
		{
			name: "lock-walker-for-trylock-body-holds-lock-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func Start() {
	for mu.TryLock() {
		emit()
		mu.Unlock()
	}
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-for-not-trylock-exit-holds-lock-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func Start() {
	for !mu.TryLock() {
	}
	emit()
	mu.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-for-not-trylock-body-does-not-hold-lock-passes",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func Start() {
	for !mu.TryLock() {
		emit()
	}
	mu.Unlock()
}`},
			wantFail: false,
		},
		{
			name: "lock-walker-for-trylock-break-holds-lock-after-loop-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func Start() {
	for mu.TryLock() {
		break
	}
	emit()
	mu.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "call-order-conditional-goto-skips-first-caught",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func Start(b bool) {
	if b {
		goto skip
	}
	first()
skip:
	second()
}`},
			wantFail: true,
		},
		{
			name: "call-order-unconditional-goto-skips-first-caught",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func Start() {
	goto skip
	first()
skip:
	second()
}`},
			wantFail: true,
		},
		{
			name: "call-order-if-else-goto-resumes-at-label-caught",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func Start(b bool) {
	if b {
		goto skip
	} else {
		first()
		return
	}
skip:
	second()
}`},
			wantFail: true,
		},
		{
			name: "call-order-goto-after-first-passes",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func other() {}
func second() {}
func Start(b bool) {
	first()
	if b {
		goto skip
	}
	other()
skip:
	second()
}`},
			wantFail: false,
		},
		{
			name: "call-order-backward-goto-reassigned-var-caught",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func noop() {}
func second() {}
func Start(b bool) {
	f := first
retry:
	f()
	second()
	f = noop
	if b {
		goto retry
	}
}`},
			wantFail: true,
		},
		{
			name: "call-order-goto-skips-defer-first-caught",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() {}
func second() {}
func prep(b bool) {
	if b {
		goto skip
	}
	defer first()
skip:
	return
}
func Start(b bool) {
	prep(b)
	second()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-trylock-and-release-in-if-passes",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func release() bool {
	mu.Unlock()
	return true
}
func Start() {
	if mu.TryLock() && release() {
		emit()
	}
}`},
			wantFail: false,
		},
		{
			name: "lock-walker-trylock-and-keep-in-if-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func keep() bool { return true }
func Start() {
	if mu.TryLock() && keep() {
		emit()
		mu.Unlock()
	}
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-trylock-and-forbidden-rhs-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() bool { return true }
func Start() {
	if mu.TryLock() && emit() {
		mu.Unlock()
	}
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-not-trylock-or-release-passes",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func release() bool {
	mu.Unlock()
	return true
}
func Start() {
	if !mu.TryLock() || release() {
		emit()
	} else {
		emit()
	}
}`},
			wantFail: false,
		},
		{
			name: "lock-walker-for-and-switch-trylock-release-passes",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func release() bool {
	mu.Unlock()
	return true
}
func Start() {
	for mu.TryLock() && release() {
		emit()
		break
	}
	switch {
	case mu.TryLock() && release():
		emit()
	}
	if ok := mu.TryLock(); ok && release() {
		emit()
	}
}`},
			wantFail: false,
		},
		{
			name: "lock-walker-nested-rlock-partial-runlock-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.RWMutex
func emit() {}
func Start() {
	mu.RLock()
	mu.RLock()
	mu.RUnlock()
	emit()
	mu.RUnlock()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-nested-rlock-full-runlock-passes",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.RWMutex
func emit() {}
func Start() {
	mu.RLock()
	mu.RLock()
	mu.RUnlock()
	mu.RUnlock()
	emit()
}`},
			wantFail: false,
		},
		{
			name: "lock-walker-nested-rlock-via-helper-retains-outer-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.RWMutex
func emit() {}
func readHelper() {
	mu.RLock()
	defer mu.RUnlock()
}
func Start() {
	mu.RLock()
	readHelper()
	emit()
	mu.RUnlock()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-nested-rlock-via-helper-after-outer-release-passes",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.RWMutex
func emit() {}
func readHelper() {
	mu.RLock()
	defer mu.RUnlock()
}
func Start() {
	mu.RLock()
	readHelper()
	mu.RUnlock()
	emit()
}`},
			wantFail: false,
		},
		{
			name: "lock-walker-nested-rlock-with-tryrlock-and-rrelease-retains-outer-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.RWMutex
func emit() {}
func rrelease() bool {
	mu.RUnlock()
	return true
}
func Start() {
	mu.RLock()
	if mu.TryRLock() && rrelease() {
		emit()
	}
	mu.RUnlock()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-nested-rlock-lock-order-partial-runlock-caught",
			expr: "lock_order(a < b) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var a, b sync.RWMutex
func Start() {
	b.RLock()
	b.RLock()
	b.RUnlock()
	a.Lock()
	a.Unlock()
	b.RUnlock()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-saturated-rlock-nine-acquires-eight-unlocks-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.RWMutex
func emit() {}
func Start() {
	mu.RLock(); mu.RLock(); mu.RLock(); mu.RLock(); mu.RLock()
	mu.RLock(); mu.RLock(); mu.RLock(); mu.RLock()
	mu.RUnlock(); mu.RUnlock(); mu.RUnlock(); mu.RUnlock()
	mu.RUnlock(); mu.RUnlock(); mu.RUnlock(); mu.RUnlock()
	emit()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-eight-rlocks-eight-unlocks-clean",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.RWMutex
func emit() {}
func Start() {
	mu.RLock(); mu.RLock(); mu.RLock(); mu.RLock()
	mu.RLock(); mu.RLock(); mu.RLock(); mu.RLock()
	mu.RUnlock(); mu.RUnlock(); mu.RUnlock(); mu.RUnlock()
	mu.RUnlock(); mu.RUnlock(); mu.RUnlock(); mu.RUnlock()
	emit()
}`},
			wantFail: false,
		},
		{
			name: "lock-walker-eight-rlocks-seven-unlocks-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.RWMutex
func emit() {}
func Start() {
	mu.RLock(); mu.RLock(); mu.RLock(); mu.RLock()
	mu.RLock(); mu.RLock(); mu.RLock(); mu.RLock()
	mu.RUnlock(); mu.RUnlock(); mu.RUnlock(); mu.RUnlock()
	mu.RUnlock(); mu.RUnlock(); mu.RUnlock()
	emit()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-conditional-goto-skips-unlock-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func Start(b bool) {
	mu.Lock()
	if b {
		goto skip
	}
	mu.Unlock()
skip:
	emit()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-unconditional-goto-skips-unlock-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func Start() {
	mu.Lock()
	goto skip
	mu.Unlock()
skip:
	emit()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-if-else-goto-resumes-at-label-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func Start(b bool) {
	mu.Lock()
	if b {
		goto skip
	} else {
		mu.Unlock()
		return
	}
skip:
	emit()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-goto-after-unlock-passes",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func other() {}
func Start(b bool) {
	mu.Lock()
	mu.Unlock()
	if b {
		goto skip
	}
	other()
skip:
	emit()
}`},
			wantFail: false,
		},
		{
			name: "lock-walker-backward-goto-carries-lock-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func Start(b bool) {
retry:
	emit()
	if b {
		mu.Lock()
		goto retry
	}
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-goto-skips-defer-unlock-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func prep(b bool) {
	mu.Lock()
	if b {
		goto skip
	}
	defer mu.Unlock()
skip:
	return
}
func Start(b bool) {
	prep(b)
	emit()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-goto-skips-nested-runlock-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.RWMutex
func emit() {}
func Start(b bool) {
	mu.RLock()
	mu.RLock()
	if b {
		goto skip
	}
	mu.RUnlock()
skip:
	mu.RUnlock()
	emit()
}`},
			wantFail: true,
		},
		{
			name: "call-order-if-and-rhs-first-then-body-second-passes",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() bool { return true }
func second() {}
func Start(b bool) {
	if b && first() {
		second()
	}
}`},
			wantFail: false,
		},
		{
			name: "call-order-if-and-rhs-first-post-if-second-caught",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() bool { return true }
func second() {}
func Start(b bool) {
	if b && first() {
		return
	}
	second()
}`},
			wantFail: true,
		},
		{
			name: "call-order-if-or-rhs-first-false-branch-second-passes",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() bool { return true }
func second() {}
func Start(b bool) {
	if b || first() {
		return
	}
	second()
}`},
			wantFail: false,
		},
		{
			name: "call-order-if-or-rhs-first-true-branch-second-caught",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() bool { return true }
func second() {}
func Start(b bool) {
	if b || first() {
		second()
	}
}`},
			wantFail: true,
		},
		{
			name: "call-order-if-not-and-rhs-first-post-if-second-passes",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() bool { return true }
func second() {}
func Start(b bool) {
	if !(b && first()) {
		return
	}
	second()
}`},
			wantFail: false,
		},
		{
			name: "call-order-for-and-rhs-first-body-second-passes",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() bool { return true }
func second() {}
func Start(b bool) {
	for b && first() {
		second()
		break
	}
}`},
			wantFail: false,
		},
		{
			name: "call-order-for-and-rhs-first-post-loop-second-caught",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() bool { return true }
func second() {}
func Start(b bool) {
	for b && first() {
	}
	second()
}`},
			wantFail: true,
		},
		{
			name: "call-order-tagless-switch-short-circuit-conditions-pass",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() bool { return true }
func second() {}
func Start(b bool) {
	switch {
	case b && first():
		second()
		return
	case b || first():
		return
	default:
		second()
	}
}`},
			wantFail: false,
		},
		{
			name: "call-order-chained-and-expr-passes-seen-to-rhs",
			expr: "call_order(first < second) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func first() bool { return true }
func second() bool { return true }
func Start(b bool) bool {
	return b && first() && second()
}`},
			wantFail: false,
		},
		{
			name: "require-call-entry-param-shadows-pkg-helper-caught",
			expr: "require_call(authorize) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func authorize() {}
func emit() {}
func helper() { authorize() }
func Start(helper func()) {
	helper()
	emit()
}`},
			wantFail: true,
		},
		{
			name: "call-order-entry-param-shadows-pkg-helper-caught",
			expr: "call_order(authorize < emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func authorize() {}
func emit() {}
func helper() { authorize() }
func Start(helper func()) {
	helper()
	emit()
}`},
			wantFail: true,
		},
		{
			name: "lock-walker-entry-param-shadows-unlock-helper-caught",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func release() { mu.Unlock() }
func Start(release func()) {
	mu.Lock()
	release()
	emit()
}`},
			wantFail: true,
		},
		{
			name: "call-order-entry-unshadowed-pkg-helper-passes",
			expr: "call_order(authorize < emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func authorize() {}
func emit() {}
func helper() { authorize() }
func Start(other func()) {
	other()
	helper()
	emit()
}`},
			wantFail: false,
		},
		{
			name: "call-order-concrete-receiver-selects-matching-method",
			expr: "call_order(authorize < emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func authorize() {}
func emit() {}
type A struct{}
func (A) Check() { authorize() }
type B struct{}
func (B) Check() {}
func Start() {
	a := A{}
	a.Check()
	emit()
}`},
			wantFail: false,
		},
		{
			name: "call-order-concrete-receiver-wrong-type-caught",
			expr: "call_order(authorize < emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func authorize() {}
func emit() {}
type A struct{}
func (A) Check() { authorize() }
type B struct{}
func (B) Check() {}
func Start() {
	b := B{}
	b.Check()
	emit()
}`},
			wantFail: true,
		},
		{
			name: "call-order-concrete-receiver-method-value-passes",
			expr: "call_order(authorize < emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func authorize() {}
func emit() {}
type A struct{}
func (A) Check() { authorize() }
type B struct{}
func (B) Check() {}
func Start(a A) {
	fn := a.Check
	fn()
	emit()
}`},
			wantFail: false,
		},
		{
			name: "call-order-interface-receiver-stays-conservative",
			expr: "call_order(authorize < emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func authorize() {}
func emit() {}
type Checker interface{ Check() }
type A struct{}
func (A) Check() { authorize() }
type B struct{}
func (B) Check() {}
func Start(c Checker) {
	c.Check()
	emit()
}`},
			wantFail: true,
		},
		{
			name: "call-order-concrete-receiver-via-constructor-and-defer",
			expr: "call_order(authorize < emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func authorize() {}
func emit() {}
type A struct{}
func (A) Check() { authorize() }
type B struct{}
func (B) Check() {}
func newA() (*A, error) { return &A{}, nil }
func Start() {
	a, _ := newA()
	a.Check()
	emit()
}`},
			wantFail: false,
		},
		{
			name: "no-call-under-lock-concrete-receiver-ignores-unrelated-type",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
type A struct{}
func (A) Check() {}
type B struct{}
func (B) Check() { emit() }
func Start() {
	a := A{}
	mu.Lock()
	a.Check()
	mu.Unlock()
}`},
			wantFail: false,
		},
		{
			name: "no-call-under-lock-concrete-receiver-catches-matching-type",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
type A struct{}
func (A) Check() {}
type B struct{}
func (B) Check() { emit() }
func Start() {
	b := B{}
	mu.Lock()
	b.Check()
	mu.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "no-call-under-lock-concrete-receiver-method-value-passes",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
type A struct{}
func (A) Check() {}
type B struct{}
func (B) Check() { emit() }
func Start(a A) {
	fn := a.Check
	mu.Lock()
	fn()
	mu.Unlock()
}`},
			wantFail: false,
		},
		{
			name: "no-call-under-lock-interface-receiver-stays-conservative",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
type Checker interface{ Check() }
type A struct{}
func (A) Check() {}
type B struct{}
func (B) Check() { emit() }
func Start(c Checker) {
	mu.Lock()
	c.Check()
	mu.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "lock-order-concrete-receiver-ignores-unrelated-type",
			expr: "lock_order(a < b) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var a, b sync.Mutex
type Safe struct{}
func (Safe) Work() {}
type Bad struct{}
func (Bad) Work() { a.Lock(); a.Unlock() }
func Start() {
	a.Lock()
	a.Unlock()
	s := Safe{}
	b.Lock()
	s.Work()
	b.Unlock()
}`},
			wantFail: false,
		},
		{
			name: "forbid-call-concrete-receiver-ignores-unrelated-type",
			expr: "forbid_call(os.WriteFile) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "os"
type A struct{}
func (A) Check() {}
type B struct{}
func (B) Check() { _ = os.WriteFile("x", nil, 0600) }
func Start() {
	a := A{}
	a.Check()
}`},
			wantFail: false,
		},
		{
			name: "forbid-call-concrete-receiver-catches-matching-type",
			expr: "forbid_call(os.WriteFile) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "os"
type A struct{}
func (A) Check() {}
type B struct{}
func (B) Check() { _ = os.WriteFile("x", nil, 0600) }
func Start() {
	b := B{}
	b.Check()
}`},
			wantFail: true,
		},
		{
			name: "forbid-call-interface-receiver-stays-conservative",
			expr: "forbid_call(os.WriteFile) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "os"
type Checker interface{ Check() }
type A struct{}
func (A) Check() {}
type B struct{}
func (B) Check() { _ = os.WriteFile("x", nil, 0600) }
func Start(c Checker) {
	c.Check()
}`},
			wantFail: true,
		},
		{
			name: "forbid-type-assert-concrete-receiver-ignores-unrelated-type",
			expr: "forbid_type_assert(Conn) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
type Conn struct{}
type BadIface interface{ Close() }
type A struct{}
func (A) Check() {}
type B struct{}
func (B) Check(c *Conn) { _ = any(c).(BadIface) }
func Start() {
	a := A{}
	a.Check()
}`},
			wantFail: false,
		},
	}
	runCheckDSLCases(t, cases, scope)
}

func TestParseCheckSpecAdversarial(t *testing.T) {
	bad := []string{
		"forbid_call(os.Stat()) in pkg/a/",
		"forbid_type_assert(*Conn) in pkg/a/",
		"lock_order(a.Lock < b.Lock) in pkg/a/",
		"forbid_call(os.Stat) func=A func=B",
		"symbol_pin(func: Foo) func=Bar",
	}
	for _, raw := range bad {
		if _, err := ParseCheckSpec(raw); err == nil {
			t.Errorf("ParseCheckSpec(%q) succeeded, want error", raw)
		}
	}
}

func TestForbidCallLocalFunctionAliases(t *testing.T) {
	scope := []string{"pkg/a/"}
	cases := []checkDSLCase{
		{
			name: "forbid-call-local-alias-in-func",
			expr: "forbid_call(emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func emit() {}
func Start() {
	f := emit
	f()
}`},
			wantFail: true,
		},
		{
			name: "forbid-call-self-shadow-alias",
			expr: "forbid_call(emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func emit() {}
func Start() {
	emit := emit
	emit()
}`},
			wantFail: true,
		},
		{
			name: "forbid-call-sibling-block-shadow-does-not-hide-alias",
			expr: "forbid_call(emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func emit() {}
func Start(cond bool) {
	if cond {
		emit := 1
		_ = emit
	}
	f := emit
	f()
}`},
			wantFail: true,
		},
		{
			name: "forbid-call-pkg-var-alias-in-func",
			expr: "forbid_call(emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func emit() {}
var fn = emit
func Start() { fn() }`},
			wantFail: true,
		},
		{
			name: "forbid-call-pkg-var-target-local-alias",
			expr: "forbid_call(emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
var emit = func() {}
func Start() {
	f := emit
	f()
}`},
			wantFail: true,
		},
		{
			name: "forbid-call-callback-arg",
			expr: "forbid_call(emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func emit() {}
func run(fn func()) { fn() }
func Start() { run(emit) }`},
			wantFail: true,
		},
		{
			name: "forbid-call-file-scoped-local-alias",
			expr: "forbid_call(emit) in pkg/a/",
			files: map[string]string{"pkg/a/a.go": `package a
func emit() {}
func Start() {
	f := emit
	f()
}`},
			wantFail: true,
		},
		{
			name: "forbid-call-file-scoped-decl-only-passes",
			expr: "forbid_call(emit) in pkg/a/",
			files: map[string]string{"pkg/a/a.go": `package a
func emit() {}
func Start() {}`},
			wantFail: false,
		},
		{
			name: "forbid-call-shadowed-param-passes",
			expr: "forbid_call(emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func emit() {}
func Start(emit int) { _ = emit }`},
			wantFail: false,
		},
		{
			name: "forbid-call-shadowed-local-passes",
			expr: "forbid_call(emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func emit() {}
func Start() {
	emit := 1
	_ = emit
}`},
			wantFail: false,
		},
		{
			name: "forbid-call-struct-literal-key-passes",
			expr: "forbid_call(emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func emit() {}
type S struct { emit int }
func Start() { _ = S{emit: 1} }`},
			wantFail: false,
		},
		{
			name: "forbid-call-import-alias-same-name-passes",
			expr: "forbid_call(emit) func=Start",
			files: map[string]string{
				"pkg/a/emit.go": `package a
func emit() {}`,
				"pkg/a/a.go": `package a
import emit "fmt"
func Start() { _ = emit.Sprint(1) }`,
			},
			wantFail: false,
		},
		{
			name: "forbid-call-dead-false-branch-alias-passes",
			expr: "forbid_call(emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func emit() {}
func Start() {
	if false {
		f := emit
		f()
	}
}`},
			wantFail: false,
		},
	}
	runCheckDSLCases(t, cases, scope)
}

func TestCheckDSLVersionedImportBindings(t *testing.T) {
	scope := []string{"pkg/a/"}
	cases := []checkDSLCase{
		{
			name: "gopkg-dot-version-forbid-call",
			expr: "forbid_call(gopkg.in/yaml.v3.Unmarshal) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "gopkg.in/yaml.v3"
func Start() { _ = yaml.Unmarshal(nil, nil) }`},
			wantFail: true,
		},
		{
			name: "major-version-suffix-forbid-call",
			expr: "forbid_call(github.com/acme/parser/v2.Parse) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "github.com/acme/parser/v2"
func Start() { _ = parser.Parse(nil) }`},
			wantFail: true,
		},
		{
			name: "go-prefixed-versioned-forbid-call",
			expr: "forbid_call(github.com/redis/go-redis/v9.NewClient) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "github.com/redis/go-redis/v9"
func Start() { _ = redis.NewClient(nil) }`},
			wantFail: true,
		},
		{
			name: "hyphenated-custom-external-import-forbid-call",
			expr: "forbid_call(github.com/acme/custom-codec.Decode) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "github.com/acme/custom-codec"
func Start() { _ = codec.Decode(nil) }`},
			wantFail: true,
		},
		{
			name: "in-repo-custom-pkg-name-forbid-call",
			expr: "forbid_call(github.com/acme/app/pkg/my-util.Run) func=Start",
			files: map[string]string{
				"go.mod":           "module github.com/acme/app\n\ngo 1.24\n",
				"pkg/my-util/u.go": "package myutil\nfunc Run() {}\n",
				"pkg/a/a.go":       "package a\nimport \"github.com/acme/app/pkg/my-util\"\nfunc Start() { myutil.Run() }\n",
			},
			wantFail: true,
		},
		{
			name: "gopkg-dot-version-require-call-passes",
			expr: "require_call(gopkg.in/yaml.v3.Unmarshal) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "gopkg.in/yaml.v3"
func Start() { _ = yaml.Unmarshal(nil, nil) }`},
			wantFail: false,
		},
		{
			name: "gopkg-dot-version-aliased-short-target-forbid-call",
			expr: "forbid_call(yaml.Unmarshal) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import y "gopkg.in/yaml.v3"
func Start() { _ = y.Unmarshal(nil, nil) }`},
			wantFail: true,
		},
		{
			name: "gopkg-dot-version-wildcard-forbid-call",
			expr: "forbid_call(gopkg.in/yaml.v3.*) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "gopkg.in/yaml.v3"
func Start() { _ = yaml.Marshal(nil) }`},
			wantFail: true,
		},
		{
			name: "gopkg-dot-version-does-not-false-positive-same-pkg-func",
			expr: "forbid_call(yaml) func=Start",
			files: map[string]string{
				"pkg/a/yaml.go": `package a
func yaml() {}`,
				"pkg/a/a.go": `package a
import "gopkg.in/yaml.v3"
func Start() { _ = yaml.Unmarshal(nil, nil) }`,
			},
			wantFail: false,
		},
	}
	runCheckDSLCases(t, cases, scope)
}

func TestCheckDSLShadowedImportSelectors(t *testing.T) {
	scope := []string{"pkg/a/"}
	cases := []checkDSLCase{
		{
			name: "require-call-param-shadows-import-fails",
			expr: "require_call(crypto/subtle.ConstantTimeCompare) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "crypto/subtle"
type fake struct{}
func (fake) ConstantTimeCompare(a, b []byte) int { return 1 }
func other() int { return subtle.ConstantTimeCompare(nil, nil) }
func Start(subtle fake) {
	_ = subtle.ConstantTimeCompare(nil, nil)
}`},
			wantFail: true,
		},
		{
			name: "call-order-param-shadows-import-fails",
			expr: "call_order(crypto/subtle.ConstantTimeCompare < emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "crypto/subtle"
type fake struct{}
func (fake) ConstantTimeCompare(a, b []byte) int { return 1 }
func other() int { return subtle.ConstantTimeCompare(nil, nil) }
func emit() {}
func Start(subtle fake) {
	_ = subtle.ConstantTimeCompare(nil, nil)
	emit()
}`},
			wantFail: true,
		},
		{
			name: "require-call-local-var-shadows-import-fails",
			expr: "require_call(crypto/subtle.ConstantTimeCompare) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "crypto/subtle"
type fake struct{}
func (fake) ConstantTimeCompare(a, b []byte) int { return 1 }
func other() int { return subtle.ConstantTimeCompare(nil, nil) }
func Start() {
	subtle := fake{}
	_ = subtle.ConstantTimeCompare(nil, nil)
}`},
			wantFail: true,
		},
		{
			name: "require-call-local-method-alias-of-shadowed-import-fails",
			expr: "require_call(crypto/subtle.ConstantTimeCompare) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "crypto/subtle"
type fake struct{}
func (fake) ConstantTimeCompare(a, b []byte) int { return 1 }
func other() int { return subtle.ConstantTimeCompare(nil, nil) }
func Start(subtle fake) {
	fn := subtle.ConstantTimeCompare
	_ = fn(nil, nil)
}`},
			wantFail: true,
		},
		{
			name: "require-call-alias-before-shadow-passes",
			expr: "require_call(crypto/subtle.ConstantTimeCompare) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "crypto/subtle"
type fake struct{}
func (fake) ConstantTimeCompare(a, b []byte) int { return 1 }
func Start() {
	fn := subtle.ConstantTimeCompare
	subtle := fake{}
	_ = subtle
	_ = fn(nil, nil)
}`},
			wantFail: false,
		},
		{
			name: "require-call-shadowed-receiver-method-calling-real-import-passes",
			expr: "require_call(crypto/subtle.ConstantTimeCompare) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "crypto/subtle"
type wrapper struct{}
func (wrapper) ConstantTimeCompare(a, b []byte) int { return subtle.ConstantTimeCompare(a, b) }
func Start(subtle wrapper) {
	_ = subtle.ConstantTimeCompare(nil, nil)
}`},
			wantFail: false,
		},
		{
			name: "call-order-defer-inside-shadowed-block-fails",
			expr: "call_order(emit < crypto/subtle.ConstantTimeCompare) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "crypto/subtle"
type fake struct{}
func (fake) ConstantTimeCompare(a, b []byte) int { return 1 }
func other() int { return subtle.ConstantTimeCompare(nil, nil) }
func emit() {}
func Start(cond bool) {
	if cond {
		subtle := fake{}
		defer subtle.ConstantTimeCompare(nil, nil)
	}
	emit()
}`},
			wantFail: true,
		},
		{
			name: "no-call-under-lock-shadowed-import-passes",
			expr: "no_call_under_lock(mu -> crypto/subtle.ConstantTimeCompare) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import (
	"crypto/subtle"
	"sync"
)
type fake struct{}
func (fake) ConstantTimeCompare(a, b []byte) int { return 1 }
func other() int { return subtle.ConstantTimeCompare(nil, nil) }
var mu sync.Mutex
func Start(subtle fake) {
	mu.Lock()
	_ = subtle.ConstantTimeCompare(nil, nil)
	mu.Unlock()
}`},
			wantFail: false,
		},
	}
	runCheckDSLCases(t, cases, scope)
}

func TestForbidPatternMultiline(t *testing.T) {
	scope := []string{"web/"}
	nestedPy := map[string]string{
		"web/a.py":    "class Outer:\n    class Inner:\n        def a(self):\n            danger()\n    def b(self):\n        danger()\n",
		"web/safe.py": "def a():\n    pass\nclass Inner:\n    def a(self):\n        pass\nclass Outer:\n    def b(self):\n        pass\n",
	}
	cases := []checkDSLCase{
		{
			name:     "py-nested-method-by-bare-name-fails",
			expr:     `forbid_pattern("danger") in web/ func=a`,
			files:    nestedPy,
			wantFail: true,
		},
		{
			name:     "py-nested-method-by-nearest-class-fails",
			expr:     `forbid_pattern("danger") in web/ func=Inner.a`,
			files:    nestedPy,
			wantFail: true,
		},
		{
			name:     "py-method-after-nested-class-fails",
			expr:     `forbid_pattern("danger") in web/ func=Outer.b`,
			files:    nestedPy,
			wantFail: true,
		},
		{
			name:     "js-eval-across-newline-fails",
			expr:     `forbid_pattern("\beval\s*\(") in web/`,
			files:    map[string]string{"web/a.js": "export function run() {\n  eval\n    (\"1\");\n}\n"},
			wantFail: true,
		},
		{
			name:     "js-eval-across-comment-and-newline-fails",
			expr:     `forbid_pattern("\beval\s*\(") in web/`,
			files:    map[string]string{"web/a.js": "export function run() {\n  eval /* ok */\n  (\"1\");\n}\n"},
			wantFail: true,
		},
		{
			name:     "js-eval-across-newline-in-target-func-fails",
			expr:     `forbid_pattern("\beval\s*\(") in web/ func=run`,
			files:    map[string]string{"web/a.js": "export function safe() {\n  return 1;\n}\nexport function run() {\n  eval\n  (\"1\");\n}\n"},
			wantFail: true,
		},
		{
			name:     "js-eval-across-newline-in-other-func-passes",
			expr:     `forbid_pattern("\beval\s*\(") in web/ func=safe`,
			files:    map[string]string{"web/a.js": "export function safe() {\n  return 1;\n}\nexport function run() {\n  eval\n  (\"1\");\n}\n"},
			wantFail: false,
		},
		{
			name:     "line-anchors-still-work-per-line",
			expr:     `forbid_pattern("^\s*debugger;?$") in web/`,
			files:    map[string]string{"web/a.js": "export function run() {\n  debugger;\n}\n"},
			wantFail: true,
		},
		{
			name:     "crlf-multiline-match-fails",
			expr:     `forbid_pattern("\beval\s*\(") in web/`,
			files:    map[string]string{"web/a.js": "export function run() {\r\n  eval\r\n  (\"1\");\r\n}\r\n"},
			wantFail: true,
		},
	}
	runCheckDSLCases(t, cases, scope)
}

func TestCheckDSLPromotedMethodsExternalTypesAndHelperResults(t *testing.T) {
	scope := []string{"pkg/a/"}
	cases := []checkDSLCase{
		{
			name: "promoted-method-under-lock-fails",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
type Base struct{}
func (Base) Check() { emit() }
type Outer struct { Base }
func Start() {
	v := Outer{}
	mu.Lock()
	v.Check()
	mu.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "multilevel-pointer-embedded-method-forbid-call-fails",
			expr: "forbid_call(emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func emit() {}
type Base struct{}
func (*Base) Check() { emit() }
type Mid struct { *Base }
type Outer struct { Mid }
func Start() {
	v := Outer{}
	v.Check()
}`},
			wantFail: true,
		},
		{
			name: "outer-method-overrides-embedded-method-passes",
			expr: "forbid_call(emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func emit() {}
type Base struct{}
func (Base) Check() { emit() }
type Outer struct { Base }
func (Outer) Check() {}
func Start() {
	v := Outer{}
	v.Check()
}`},
			wantFail: false,
		},
		{
			name: "promoted-struct-field-method-forbid-call-fails",
			expr: "forbid_call(emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func emit() {}
type Base struct{}
func (Base) Check() { emit() }
type Inner struct { b Base }
type Outer struct { Inner }
func Start() {
	v := Outer{}
	v.b.Check()
}`},
			wantFail: true,
		},
		{
			name: "embedded-interface-method-stays-conservative",
			expr: "forbid_call(emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func emit() {}
type Checker interface { Check() }
type Bad struct{}
func (Bad) Check() { emit() }
type Outer struct { Checker }
func Start(v Outer) {
	v.Check()
}`},
			wantFail: true,
		},
		{
			name: "external-receiver-bytes-buffer-does-not-satisfy-require-call",
			expr: "require_call(emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "bytes"
func emit() {}
type Buffer struct{}
func (Buffer) Reset() { emit() }
func Start() {
	b := bytes.Buffer{}
	b.Reset()
}`},
			wantFail: true,
		},
		{
			name: "external-receiver-bytes-buffer-passes-forbid-call",
			expr: "forbid_call(emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "bytes"
func emit() {}
type Buffer struct{}
func (Buffer) Reset() { emit() }
func Start() {
	b := bytes.Buffer{}
	b.Reset()
}`},
			wantFail: false,
		},
		{
			name: "external-receiver-bytes-buffer-passes-no-call-under-lock",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import (
	"bytes"
	"sync"
)
var mu sync.Mutex
func emit() {}
type Buffer struct{}
func (Buffer) Reset() { emit() }
func Start() {
	b := bytes.Buffer{}
	mu.Lock()
	b.Reset()
	mu.Unlock()
}`},
			wantFail: false,
		},
		{
			name: "external-pkg-var-and-embedded-external-type-pass-forbid-call",
			expr: "forbid_call(emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "bytes"
func emit() {}
type Buffer struct{}
func (Buffer) Reset() { emit() }
type Wrap struct { bytes.Buffer }
var shared bytes.Buffer
func Start(p *bytes.Buffer) {
	shared.Reset()
	p.Reset()
	w := Wrap{}
	w.Reset()
	w.Buffer.Reset()
}`},
			wantFail: false,
		},
		{
			name: "local-buffer-still-satisfies-require-call",
			expr: "require_call(emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "bytes"
func emit() {}
type Buffer struct{}
func (Buffer) Reset() { emit() }
func other() { var b bytes.Buffer; b.Reset() }
func Start() {
	b := Buffer{}
	b.Reset()
}`},
			wantFail: false,
		},
		{
			name: "helper-named-result-shadows-fmt-fails-require-call",
			expr: "require_call(fmt.Println) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "fmt"
type fake struct{}
func (fake) Println(...any) {}
func other() { fmt.Println("real") }
func helper() (fmt fake) {
	fmt.Println("fake")
	return
}
func Start() {
	_ = helper()
}`},
			wantFail: true,
		},
		{
			name: "helper-named-result-shadows-fmt-fails-call-order",
			expr: "call_order(fmt.Println < emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "fmt"
type fake struct{}
func (fake) Println(...any) {}
func other() { fmt.Println("real") }
func emit() {}
func helper() (fmt fake) {
	fmt.Println("fake")
	return
}
func Start() {
	_ = helper()
	emit()
}`},
			wantFail: true,
		},
		{
			name: "helper-named-result-shadows-fmt-passes-no-call-under-lock",
			expr: "no_call_under_lock(mu -> fmt.Println) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import (
	"fmt"
	"sync"
)
var mu sync.Mutex
type fake struct{}
func (fake) Println(...any) {}
func other() { fmt.Println("real") }
func helper() (fmt fake) {
	fmt.Println("fake")
	return
}
func Start() {
	mu.Lock()
	_ = helper()
	mu.Unlock()
}`},
			wantFail: false,
		},
		{
			name: "closure-named-result-shadows-fmt-fails-require-call",
			expr: "require_call(fmt.Println) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "fmt"
type fake struct{}
func (fake) Println(...any) {}
func other() { fmt.Println("real") }
func Start() {
	_ = func() (fmt fake) {
		fmt.Println("fake")
		return
	}()
}`},
			wantFail: true,
		},
	}
	runCheckDSLCases(t, cases, scope)
}

func TestCheckDSLScopedReceiverReassignmentAndShadowedFalse(t *testing.T) {
	scope := []string{"pkg/a/"}
	cases := []checkDSLCase{
		{
			name: "call-order-if-reassignment-outer-receiver-fails",
			expr: "call_order(authorize < emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
type Checker interface{ Check() }
type A struct{}
func (A) Check() { authorize() }
type B struct{}
func (B) Check() {}
func authorize() {}
func emit() {}
func Start(flag bool) {
	var v Checker
	v = A{}
	if flag {
		v = B{}
	}
	v.Check()
	emit()
}`},
			wantFail: true,
		},
		{
			name: "require-call-if-reassignment-outer-receiver-fails",
			expr: "require_call(authorize) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
type Checker interface{ Check() }
type A struct{}
func (A) Check() { authorize() }
type B struct{}
func (B) Check() {}
func authorize() {}
func Start(flag bool) {
	var v Checker
	v = A{}
	if flag {
		v = B{}
	}
	v.Check()
}`},
			wantFail: true,
		},
		{
			name: "no-call-under-lock-if-reassignment-outer-receiver-fails",
			expr: "no_call_under_lock(mu -> bad) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
type Checker interface{ Check() }
type A struct{}
func (A) Check() {}
type B struct{}
func (B) Check() { bad() }
func bad() {}
func Start(flag bool) {
	var v Checker
	v = A{}
	if flag {
		v = B{}
	}
	mu.Lock()
	v.Check()
	mu.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "call-order-inner-shadow-preserves-outer-receiver-passes",
			expr: "call_order(authorize < emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
type Checker interface{ Check() }
type A struct{}
func (A) Check() { authorize() }
type B struct{}
func (B) Check() {}
func authorize() {}
func emit() {}
func Start(flag bool) {
	var v Checker
	v = A{}
	if flag {
		v := B{}
		_ = v
	}
	v.Check()
	emit()
}`},
			wantFail: false,
		},
		{
			name: "call-order-early-return-branch-preserves-outer-receiver-passes",
			expr: "call_order(authorize < emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
type Checker interface{ Check() }
type A struct{}
func (A) Check() { authorize() }
type B struct{}
func (B) Check() {}
func authorize() {}
func emit() {}
func Start(flag bool) {
	var v Checker
	v = A{}
	if flag {
		v = B{}
		return
	}
	v.Check()
	emit()
}`},
			wantFail: false,
		},
		{
			name: "call-order-both-branches-assign-same-receiver-passes",
			expr: "call_order(authorize < emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
type Checker interface{ Check() }
type A struct{}
func (A) Check() { authorize() }
type B struct{}
func (B) Check() {}
func authorize() {}
func emit() {}
func Start(flag bool) {
	var v Checker
	if flag {
		v = A{}
	} else {
		v = A{}
	}
	v.Check()
	emit()
}`},
			wantFail: false,
		},
		{
			name: "call-order-loop-reassignment-outer-receiver-fails",
			expr: "call_order(authorize < emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
type Checker interface{ Check() }
type A struct{}
func (A) Check() { authorize() }
type B struct{}
func (B) Check() {}
func authorize() {}
func emit() {}
func Start(n int) {
	var v Checker = A{}
	for i := 0; i < n; i++ {
		v = B{}
	}
	v.Check()
	emit()
}`},
			wantFail: true,
		},
		{
			name: "call-order-switch-reassignment-outer-receiver-fails",
			expr: "call_order(authorize < emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
type Checker interface{ Check() }
type A struct{}
func (A) Check() { authorize() }
type B struct{}
func (B) Check() {}
func authorize() {}
func emit() {}
func Start(x int) {
	var v Checker = A{}
	switch x {
	case 1:
		v = B{}
	}
	v.Check()
	emit()
}`},
			wantFail: true,
		},
		{
			name: "call-order-helper-callback-reassignment-outer-receiver-fails",
			expr: "call_order(authorize < emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
type Checker interface{ Check() }
type A struct{}
func (A) Check() { authorize() }
type B struct{}
func (B) Check() {}
func authorize() {}
func emit() {}
func run(cb func()) { cb() }
func Start() {
	var v Checker = A{}
	run(func() { v = B{} })
	v.Check()
	emit()
}`},
			wantFail: true,
		},
		{
			name: "require-call-closure-reassignment-outer-receiver-fails",
			expr: "require_call(authorize) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
type Checker interface{ Check() }
type A struct{}
func (A) Check() { authorize() }
type B struct{}
func (B) Check() {}
func authorize() {}
func Start() {
	var v Checker = A{}
	cb := func() { v = B{} }
	cb()
	v.Check()
}`},
			wantFail: true,
		},
		{
			name: "forbid-call-local-shadowed-false-fails",
			expr: "forbid_call(emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func emit() {}
func Start() {
	false := true
	if false {
		emit()
	}
}`},
			wantFail: true,
		},
		{
			name: "forbid-call-file-scope-local-shadowed-false-fails",
			expr: "forbid_call(emit)",
			files: map[string]string{"pkg/a/a.go": `package a
func emit() {}
func Start() {
	false := true
	if false {
		emit()
	}
}`},
			wantFail: true,
		},
		{
			name: "forbid-call-param-shadowed-false-fails",
			expr: "forbid_call(emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func emit() {}
func Start(false bool) {
	if false {
		emit()
	}
}`},
			wantFail: true,
		},
		{
			name: "forbid-call-const-shadowed-false-fails",
			expr: "forbid_call(emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func emit() {}
func Start() {
	const false = true
	if false {
		emit()
	}
}`},
			wantFail: true,
		},
		{
			name: "forbid-call-if-init-shadowed-false-fails",
			expr: "forbid_call(emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func emit() {}
func Start() {
	if false := true; false {
		emit()
	}
}`},
			wantFail: true,
		},
		{
			name: "forbid-call-pkg-var-shadowed-false-fails",
			expr: "forbid_call(emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
var false = true
func emit() {}
func Start() {
	if false {
		emit()
	}
}`},
			wantFail: true,
		},
		{
			name: "forbid-call-shadowed-false-value-ref-fails",
			expr: "forbid_call(emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func emit() {}
func Start() {
	false := true
	if false {
		fn := emit
		fn()
	}
}`},
			wantFail: true,
		},
		{
			name: "no-call-under-lock-shadowed-false-fails",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func Start() {
	false := true
	mu.Lock()
	if false {
		emit()
	}
	mu.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "call-order-shadowed-false-fails",
			expr: "call_order(authorize < emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func authorize() {}
func emit() {}
func Start() {
	false := true
	if false {
		emit()
	}
	authorize()
}`},
			wantFail: true,
		},
		{
			name: "require-call-unshadowed-false-still-dead-fails",
			expr: "require_call(authorize) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func authorize() {}
func Start() {
	if false {
		authorize()
	}
}`},
			wantFail: true,
		},
		{
			name: "forbid-call-unshadowed-false-before-later-shadow-passes",
			expr: "forbid_call(emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func emit() {}
func Start() {
	if false {
		emit()
	}
	false := true
	_ = false
}`},
			wantFail: false,
		},
		{
			name: "forbid-call-inner-block-shadow-does-not-leak-passes",
			expr: "forbid_call(emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func emit() {}
func Start(cond bool) {
	if cond {
		false := true
		_ = false
	}
	if false {
		emit()
	}
}`},
			wantFail: false,
		},
	}
	runCheckDSLCases(t, cases, scope)
}

func TestCheckDSLShadowedPanicAndBuiltins(t *testing.T) {
	scope := []string{"pkg/a/"}
	cases := []checkDSLCase{
		{
			name: "no-call-under-lock-local-shadowed-panic-fails",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func Start() {
	panic := func(any) {}
	panic(nil)
	mu.Lock()
	emit()
	mu.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "no-call-under-lock-pkg-shadowed-panic-fails",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func panic(any) {}
func Start() {
	panic(nil)
	mu.Lock()
	emit()
	mu.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "no-call-under-lock-param-shadowed-panic-fails",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func Start(panic func(any)) {
	panic(nil)
	mu.Lock()
	emit()
	mu.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "no-call-under-lock-unshadowed-panic-skips-dead-tail-passes",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func Start() {
	mu.Lock()
	mu.Unlock()
	panic("boom")
	mu.Lock()
	emit()
	mu.Unlock()
}`},
			wantFail: false,
		},
		{
			name: "call-order-local-shadowed-panic-continues-fails",
			expr: "call_order(authorize < emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func authorize() {}
func emit() {}
func Start() {
	panic := func(any) {}
	panic(nil)
	emit()
	authorize()
}`},
			wantFail: true,
		},
		{
			name: "call-order-pkg-shadowed-panic-if-branch-fails",
			expr: "call_order(authorize < emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func authorize() {}
func emit() {}
func panic(any) {}
func Start(flag bool) {
	if flag {
		panic(nil)
	} else {
		authorize()
	}
	emit()
}`},
			wantFail: true,
		},
		{
			name: "require-call-local-shadowed-panic-continues-passes",
			expr: "require_call(authorize) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func authorize() {}
func Start() {
	panic := func(any) {}
	panic(nil)
	authorize()
}`},
			wantFail: false,
		},
		{
			name: "require-call-if-branch-shadowed-panic-does-not-terminate-fails",
			expr: "require_call(authorize) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
type Checker interface{ Check() }
type A struct{}
func (A) Check() { authorize() }
type B struct{}
func (B) Check() {}
func authorize() {}
func Start(flag bool) {
	var v Checker = A{}
	if flag {
		panic := func(any) {}
		v = B{}
		panic(nil)
	}
	v.Check()
}`},
			wantFail: true,
		},
		{
			name: "no-call-under-lock-shadowed-true-in-trylock-compare-fails",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func Start() {
	true := false
	if mu.TryLock() == true {
		return
	}
	emit()
}`},
			wantFail: true,
		},
		{
			name: "call-order-shadowed-new-resolves-to-callee-return-type-fails",
			expr: "call_order(authorize < emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
type A struct{}
func (A) Check() { authorize() }
type B struct{}
func (B) Check() {}
func authorize() {}
func emit() {}
func new(x any) B { return B{} }
func Start() {
	v := new(A{})
	v.Check()
	emit()
}`},
			wantFail: true,
		},
		{
			name: "no-call-under-lock-shadowed-recover-does-not-return-lock-passes",
			expr: "no_call_under_lock(mu -> emit) func=Outer",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func acquireAndPanic() {
	defer func() {
		recover := func() {}
		recover()
	}()
	mu.Lock()
	panic("boom")
}
func Outer() {
	acquireAndPanic()
	emit()
}`},
			wantFail: false,
		},
	}
	runCheckDSLCases(t, cases, scope)
}

func TestCheckDSLRangeOverFuncLockIterators(t *testing.T) {
	scope := []string{"pkg/a/"}
	for _, tc := range []struct {
		name     string
		src      string
		wantFail bool
	}{
		{
			name: "direct-range-iterator-fails",
			src: `package a
import "sync"
var mu sync.Mutex
func emit() {}
func iterator(yield func(int) bool) {
	emit()
	yield(1)
}
func Start() {
	mu.Lock()
	for range iterator {}
	mu.Unlock()
}`,
			wantFail: true,
		},
		{
			name: "iterator-holds-lock-across-yield-fails",
			src: `package a
import "sync"
var mu sync.Mutex
func emit() {}
func iterator(yield func(int) bool) {
	mu.Lock()
	defer mu.Unlock()
	yield(1)
}
func Start() {
	for range iterator {
		emit()
	}
}`,
			wantFail: true,
		},
		{
			name: "inline-funclit-iterator-fails",
			src: `package a
import "sync"
var mu sync.Mutex
func emit() {}
func Start() {
	mu.Lock()
	for range func(yield func(int) bool) { emit(); yield(1) } {}
	mu.Unlock()
}`,
			wantFail: true,
		},
		{
			name: "method-value-iterator-fails",
			src: `package a
import "sync"
var mu sync.Mutex
type Server struct{}
func emit() {}
func (s *Server) Iter(yield func(int) bool) {
	emit()
	yield(1)
}
func Start(s *Server) {
	mu.Lock()
	for range s.Iter {}
	mu.Unlock()
}`,
			wantFail: true,
		},
		{
			name: "factory-returned-iterator-fails",
			src: `package a
import "sync"
var mu sync.Mutex
func emit() {}
func makeIter() func(func(int) bool) {
	return func(yield func(int) bool) {
		emit()
		yield(1)
	}
}
func Start() {
	mu.Lock()
	for range makeIter() {}
	mu.Unlock()
}`,
			wantFail: true,
		},
		{
			name: "local-alias-to-factory-iterator-fails",
			src: `package a
import "sync"
var mu sync.Mutex
func emit() {}
func makeIter() func(func(int) bool) {
	return func(yield func(int) bool) {
		emit()
		yield(1)
	}
}
func Start() {
	it := makeIter()
	mu.Lock()
	for range it {}
	mu.Unlock()
}`,
			wantFail: true,
		},
		{
			name: "pkgvar-iterator-fails",
			src: `package a
import "sync"
var mu sync.Mutex
func emit() {}
var iterFn = func(yield func(int) bool) {
	emit()
	yield(1)
}
func Start() {
	mu.Lock()
	for range iterFn {}
	mu.Unlock()
}`,
			wantFail: true,
		},
		{
			name: "yielded-callback-under-lock-fails",
			src: `package a
import "sync"
var mu sync.Mutex
func emit() {}
func iterCB(yield func(func()) bool) {
	yield(emit)
}
func Start() {
	mu.Lock()
	for cb := range iterCB {
		cb()
	}
	mu.Unlock()
}`,
			wantFail: true,
		},
		{
			name: "defer-in-range-body-stays-function-scoped-fails",
			src: `package a
import "sync"
var mu sync.Mutex
func emit() {}
func simpleIter(yield func(int) bool) {
	yield(1)
}
func Start() {
	for range simpleIter {
		mu.Lock()
		defer mu.Unlock()
	}
	emit()
}`,
			wantFail: true,
		},
		{
			name: "slice-named-like-target-does-not-false-positive-passes",
			src: `package a
import "sync"
var mu sync.Mutex
func Start() {
	emit := []int{1, 2}
	mu.Lock()
	for range emit {}
	mu.Unlock()
}`,
			wantFail: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := evalSpecOnMap(t, map[string]string{"pkg/a/a.go": tc.src}, "no_call_under_lock(mu -> emit) func=Start", scope)
			if tc.wantFail && len(got) == 0 {
				t.Fatalf("%s unexpectedly passed", tc.name)
			}
			if !tc.wantFail && len(got) != 0 {
				t.Fatalf("%s unexpectedly failed: %v", tc.name, got)
			}
		})
	}
}

func TestCheckDSLRangeOverFuncOrderAndRequire(t *testing.T) {
	scope := []string{"pkg/a/"}
	cases := []checkDSLCase{
		{
			name: "call-order-iterator-calls-before-then-yield-passes",
			expr: "call_order(init < run) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func init() {}
func run() {}
func iter(yield func(int) bool) {
	init()
	yield(1)
}
func Start() {
	for range iter {
		run()
	}
}`},
			wantFail: false,
		},
		{
			name: "call-order-iterator-yields-before-init-fails",
			expr: "call_order(init < run) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func init() {}
func run() {}
func iter(yield func(int) bool) {
	yield(1)
	init()
}
func Start() {
	for range iter {
		run()
	}
}`},
			wantFail: true,
		},
		{
			name: "call-order-iterator-calls-after-before-init-fails",
			expr: "call_order(init < run) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func init() {}
func run() {}
func iter(yield func(int) bool) {
	run()
	yield(1)
}
func Start() {
	for range iter {}
}`},
			wantFail: true,
		},
		{
			name: "require-call-satisfied-inside-range-iterator-passes",
			expr: "require_call(audit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func audit() {}
func iter(yield func(int) bool) {
	audit()
	yield(1)
}
func Start() {
	for range iter {}
}`},
			wantFail: false,
		},
	}
	runCheckDSLCases(t, cases, scope)
}

func TestCheckDSLMethodExpressions(t *testing.T) {
	scope := []string{"pkg/a/"}
	for _, tc := range []struct {
		name     string
		expr     string
		src      string
		wantFail bool
	}{
		{
			name: "no-call-under-lock-value-method-expr-fails",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			src: `package a
import "sync"
var mu sync.Mutex
func emit() {}
type A struct{}
func (A) Run(cb func()) { cb() }
func Start(a A) {
	mu.Lock()
	A.Run(a, emit)
	mu.Unlock()
}`,
			wantFail: true,
		},
		{
			name: "no-call-under-lock-pointer-method-expr-fails",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			src: `package a
import "sync"
var mu sync.Mutex
func emit() {}
type A struct{}
func (*A) Run(cb func()) { cb() }
func Start(a A) {
	mu.Lock()
	(*A).Run(&a, emit)
	mu.Unlock()
}`,
			wantFail: true,
		},
		{
			name: "no-call-under-lock-local-alias-method-expr-fails",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			src: `package a
import "sync"
var mu sync.Mutex
func emit() {}
type A struct{}
func (A) Run(cb func()) { cb() }
func Start(a A) {
	fn := A.Run
	mu.Lock()
	fn(a, emit)
	mu.Unlock()
}`,
			wantFail: true,
		},
		{
			name: "no-call-under-lock-local-alias-then-shadowed-type-fails",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			src: `package a
import "sync"
var mu sync.Mutex
func emit() {}
type A struct{}
func (A) Run(cb func()) { cb() }
func Start(a A) {
	fn := A.Run
	A := 1
	_ = A
	mu.Lock()
	fn(a, emit)
	mu.Unlock()
}`,
			wantFail: true,
		},
		{
			name: "no-call-under-lock-method-expr-locks-receiver-mutex-fails",
			expr: "no_call_under_lock(s.mu -> emit) func=Start",
			src: `package a
import "sync"
func emit() {}
type A struct{ mu sync.Mutex }
func (a *A) LockAndRun(cb func()) {
	a.mu.Lock()
	cb()
	a.mu.Unlock()
}
func Start() {
	var s A
	(*A).LockAndRun(&s, emit)
}`,
			wantFail: true,
		},
		{
			name: "no-call-under-lock-pkgvar-method-expr-fails",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			src: `package a
import "sync"
var mu sync.Mutex
func emit() {}
type A struct{}
func (A) Run(cb func()) { cb() }
var runFn = A.Run
func Start(a A) {
	mu.Lock()
	runFn(a, emit)
	mu.Unlock()
}`,
			wantFail: true,
		},
		{
			name: "no-call-under-lock-deferred-method-expr-fails",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			src: `package a
import "sync"
var mu sync.Mutex
func emit() {}
type A struct{}
func (A) Run(cb func()) { cb() }
func Start(a A) {
	defer A.Run(a, emit)
	mu.Lock()
}`,
			wantFail: true,
		},
		{
			name: "no-call-under-lock-generic-method-expr-fails",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			src: `package a
import "sync"
var mu sync.Mutex
func emit() {}
type Box[T any] struct{}
func (Box[T]) Run(cb func()) { cb() }
func Start(b Box[int]) {
	mu.Lock()
	Box[int].Run(b, emit)
	mu.Unlock()
}`,
			wantFail: true,
		},
		{
			name: "no-call-under-lock-sync-mutex-method-expr-fails",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			src: `package a
import "sync"
var mu sync.Mutex
func emit() {}
func Start() {
	(*sync.Mutex).Lock(&mu)
	emit()
	(*sync.Mutex).Unlock(&mu)
}`,
			wantFail: true,
		},
		{
			name: "no-call-under-lock-sync-mutex-method-expr-alias-fails",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			src: `package a
import "sync"
var mu sync.Mutex
func emit() {}
func Start() {
	lockFn := (*sync.Mutex).Lock
	lockFn(&mu)
	emit()
	mu.Unlock()
}`,
			wantFail: true,
		},
		{
			name: "no-call-under-lock-shadowed-type-name-is-value-call-fails",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			src: `package a
import "sync"
var mu sync.Mutex
func emit() {}
type A struct{}
type B struct{}
func (B) Run(cb func()) { cb() }
func Start() {
	A := B{}
	mu.Lock()
	A.Run(emit)
	mu.Unlock()
}`,
			wantFail: true,
		},
		{
			name: "call-order-method-expr-callback-out-of-order-fails",
			expr: "call_order(init < run) func=Start",
			src: `package a
func init() {}
func run() {}
type A struct{}
func (A) Run(cb func()) { cb() }
func Start(a A) {
	A.Run(a, run)
}`,
			wantFail: true,
		},
		{
			name: "call-order-method-expr-alias-in-order-passes",
			expr: "call_order(init < run) func=Start",
			src: `package a
func init() {}
func run() {}
type A struct{}
func (A) Run(cb func()) { cb() }
func Start(a A) {
	fn := A.Run
	fn(a, init)
	run()
}`,
			wantFail: false,
		},
		{
			name: "require-call-method-expr-direct-passes",
			expr: "require_call(audit) func=Start",
			src: `package a
func audit() {}
type A struct{}
func (A) Run(cb func()) { cb() }
func Start(a A) {
	A.Run(a, audit)
}`,
			wantFail: false,
		},
		{
			name: "require-call-method-expr-alias-passes",
			expr: "require_call(audit) func=Start",
			src: `package a
func audit() {}
type A struct{}
func (*A) Run(cb func()) { cb() }
func Start(a A) {
	fn := (*A).Run
	fn(&a, audit)
}`,
			wantFail: false,
		},
	} {
		runCheckDSLCases(t, []checkDSLCase{{
			name:     tc.name,
			expr:     tc.expr,
			files:    map[string]string{"pkg/a/a.go": tc.src},
			wantFail: tc.wantFail,
		}}, scope)
	}
}

func TestCheckDSLSwitchCaseHeaderSnapshots(t *testing.T) {
	scope := []string{"pkg/a/"}
	cases := []checkDSLCase{
		{
			name: "call-order-earlier-case-does-not-see-later-header-mutation-fails",
			expr: "call_order(authorize < emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func authorize() {}
func emit() {}
func noop() {}
func Start(x int) {
	f := noop
	set := func() int { f = authorize; return 2 }
	switch x {
	case 1:
		f()
		emit()
	case set():
	}
}`},
			wantFail: true,
		},
		{
			name: "call-order-later-case-sees-earlier-header-mutation-passes",
			expr: "call_order(authorize < emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func authorize() {}
func emit() {}
func noop() {}
func Start(x int) {
	f := noop
	set := func() int { f = authorize; return 1 }
	switch x {
	case set():
		f()
		emit()
	case 2:
		f()
		emit()
	}
}`},
			wantFail: false,
		},
		{
			name: "call-order-default-before-mutating-case-still-sees-mutation-passes",
			expr: "call_order(authorize < emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func authorize() {}
func emit() {}
func noop() {}
func Start(x int) {
	f := noop
	set := func() int { f = authorize; return 2 }
	switch x {
	default:
		f()
		emit()
	case set():
		f()
		emit()
	}
}`},
			wantFail: false,
		},
		{
			name: "call-order-multi-expr-case-first-match-skips-second-expr-fails",
			expr: "call_order(authorize < emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
func authorize() {}
func emit() {}
func noop() {}
func Start(x int) {
	f := noop
	set := func() int { f = authorize; return 2 }
	switch x {
	case 1, set():
		f()
		emit()
	}
}`},
			wantFail: true,
		},
		{
			name: "no-call-under-lock-earlier-case-does-not-see-later-clear-fails",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func noop() {}
func Start(x int) {
	f := emit
	clear := func() int { f = noop; return 2 }
	mu.Lock()
	switch x {
	case 1:
		f()
	case clear():
	}
	mu.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "no-call-under-lock-later-case-sees-earlier-arm-fails",
			expr: "no_call_under_lock(mu -> emit) func=Start",
			files: map[string]string{"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func emit() {}
func noop() {}
func Start(x int) {
	f := noop
	arm := func() int { f = emit; return 1 }
	mu.Lock()
	switch x {
	case arm():
	case 2:
		f()
	}
	mu.Unlock()
}`},
			wantFail: true,
		},
		{
			name: "forbid-call-later-case-sees-earlier-header-mutation-fails",
			expr: "forbid_call(bad)",
			files: map[string]string{"pkg/a/a.go": `package a
func bad() {}
func noop() {}
func Start(x int) {
	f := noop
	arm := func() int { f = bad; return 1 }
	switch x {
	case arm():
	case 2:
		f()
	}
}`},
			wantFail: true,
		},
	}
	runCheckDSLCases(t, cases, scope)
}

func TestCheckDSLFunctionsWithoutABody(t *testing.T) {
	files := map[string]string{"pkg/a/a.go": `package a

import (
	"os"
	"sync"
)

type S struct{ mu, reg sync.Mutex }

func add(x, y int) int

func (s *S) peek() int

func (s *S) Run() {
	s.mu.Lock()
	s.reg.Lock()
	add(1, s.peek())
	os.Getpid()
	s.reg.Unlock()
	s.mu.Unlock()
}
`}
	for _, target := range []string{"", " func=add", " func=S.peek"} {
		for _, expr := range []string{
			"forbid_call(os.Open)", "require_call(os.Getpid)", "forbid_type_assert(S)",
			"lock_order(mu < reg)", "no_call_under_lock(mu -> os.Open)",
		} {
			got := evalSpecOnMap(t, files, expr+target, []string{"pkg/a/"})
			if target == "" && len(got) != 0 {
				t.Errorf("%s = %v, want clean", expr, got)
			}
		}
	}
	for expr, want := range map[string]int{
		"call_order(add < os.Getpid) func=Run": 0,
		"call_order(add < os.Getpid) func=add": 1,
		"symbol_pin(func: add)":                0,
	} {
		if got := evalSpecOnMap(t, files, expr, []string{"pkg/a/"}); len(got) != want {
			t.Errorf("%s = %v, want %d finding(s)", expr, got, want)
		}
	}
}

func TestCheckDSLReportsALockNobodyTakes(t *testing.T) {
	files := map[string]string{"pkg/a/a.go": `package a

import "sync"

type S struct {
	mu  sync.RWMutex
	reg sync.Mutex
}

func (s *S) helper() { s.reg.Lock(); s.reg.Unlock() }

func (s *S) Run() {
	if s.mu.TryRLock() {
		s.helper()
		s.mu.RUnlock()
	}
}
`}
	for expr, want := range map[string]string{
		"lock_order(mu < reg)":                          "",
		"lock_order(mu < reg) func=Run":                 "",
		"no_call_under_lock(mu -> os.Open) func=Run":    "",
		"lock_order(renamed < reg)":                     "lock renamed is never taken",
		"lock_order(mu < reg, renamed)":                 "lock renamed is never taken",
		"no_call_under_lock(renamed -> os.Open)":        "lock renamed is never taken",
		"no_call_under_lock(reg -> os.Open) func=other": "not found",
	} {
		got := strings.Join(evalSpecOnMap(t, files, expr, []string{"pkg/a/"}), "\n")
		if (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("%s = %q, want %q", expr, got, want)
		}
	}
}

func TestCheckDSLVariadicAndMultiResultArgs(t *testing.T) {
	files := map[string]string{"pkg/a/a.go": `package a

import "sync"

var mu sync.Mutex

func noop() {}
func emit() {}
func auth() {}

func runVariadicIdx(cb ...func()) { cb[1]() }
func runVariadicLoop(cb ...func()) {
	for _, f := range cb {
		f()
	}
}
func runSecond(_ int, cb func()) { cb() }
func pairEmit() (int, func()) { return 1, emit }
func pairSafe() (int, func()) { return 1, noop }
func twoCbs() (func(), func()) { return noop, emit }
func forwardPair(cb func()) (int, func()) { return 1, cb }
func nestedPair() (int, func()) { return pairEmit() }

func BadVariadicIdx() {
	mu.Lock()
	defer mu.Unlock()
	runVariadicIdx(noop, emit)
}

func BadVariadicLoop() {
	mu.Lock()
	defer mu.Unlock()
	runVariadicLoop(noop, emit)
}

func BadMultiResult() {
	mu.Lock()
	defer mu.Unlock()
	runSecond(pairEmit())
}

func BadMultiIntoVariadic() {
	mu.Lock()
	defer mu.Unlock()
	runVariadicIdx(twoCbs())
}

func BadForwardMulti() {
	mu.Lock()
	defer mu.Unlock()
	runSecond(forwardPair(emit))
}

func BadNestedMulti() {
	mu.Lock()
	defer mu.Unlock()
	runSecond(nestedPair())
}

func BadMultiAssign() {
	mu.Lock()
	defer mu.Unlock()
	_, cb := pairEmit()
	cb()
}

func GoodVariadicAndMulti() {
	mu.Lock()
	defer mu.Unlock()
	runVariadicIdx(noop, noop)
	runSecond(pairSafe())
}

func BadOrderMulti() {
	runSecond(pairEmit())
	auth()
}

func GoodOrderMulti() {
	auth()
	runSecond(pairEmit())
}

func GoodRequireMulti() {
	runSecond(pairEmit())
}

func GoodRequireVariadic() {
	runVariadicIdx(noop, emit)
}
`}
	cases := []struct {
		expr string
		want int
	}{
		{"no_call_under_lock(mu -> emit) func=BadVariadicIdx", 1},
		{"no_call_under_lock(mu -> emit) func=BadVariadicLoop", 1},
		{"no_call_under_lock(mu -> emit) func=BadMultiResult", 1},
		{"no_call_under_lock(mu -> emit) func=BadMultiIntoVariadic", 1},
		{"no_call_under_lock(mu -> emit) func=BadForwardMulti", 1},
		{"no_call_under_lock(mu -> emit) func=BadNestedMulti", 1},
		{"no_call_under_lock(mu -> emit) func=BadMultiAssign", 1},
		{"no_call_under_lock(mu -> emit) func=GoodVariadicAndMulti", 0},
		{"call_order(auth < emit) func=BadOrderMulti", 1},
		{"call_order(auth < emit) func=GoodOrderMulti", 0},
		{"require_call(emit) func=GoodRequireMulti", 0},
		{"require_call(emit) func=GoodRequireVariadic", 0},
	}
	for _, tc := range cases {
		if got := evalSpecOnMap(t, files, tc.expr, []string{"pkg/a/"}); len(got) != tc.want {
			t.Errorf("%s = %v, want %d finding(s)", tc.expr, got, tc.want)
		}
	}
}

func TestCheckDSLForbidTypeAssertRangeBindings(t *testing.T) {
	files := map[string]string{
		"pkg/a/types.go": `package a
type Client interface{ Send() }
type Other interface{ Run() }
type ClientList []Client
type mux struct {
	peers map[string]Client
}
func (st *mux) listPeers() []Client { return nil }
`,
		"pkg/a/a.go": `package a
import "iter"

func BadSliceRange(xs []Client) {
	for _, c := range xs {
		_ = c.(interface{ Extra() })
	}
}

func BadStructMapRange(st *mux) {
	for _, p := range st.peers {
		_ = p.(interface{ Extra() })
	}
}

func BadNestedMapSliceRange(groups map[string][]Client) {
	for _, grp := range groups {
		for _, c := range grp {
			_ = c.(interface{ Extra() })
		}
	}
}

func BadChanRange(ch <-chan Client) {
	for c := range ch {
		_ = c.(interface{ Extra() })
	}
}

func BadMapKeyRange(m map[Client]int) {
	for k := range m {
		_ = k.(interface{ Extra() })
	}
}

func BadNamedSliceRange(xs ClientList) {
	for _, c := range xs {
		_ = c.(interface{ Extra() })
	}
}

func BadVariadicRange(xs ...Client) {
	for _, c := range xs {
		_ = c.(interface{ Extra() })
	}
}

func BadMethodReturnRange(st *mux) {
	for _, c := range st.listPeers() {
		_ = c.(interface{ Extra() })
	}
}

func BadIterSeqRange(seq iter.Seq[Client]) {
	for c := range seq {
		_ = c.(interface{ Extra() })
	}
}

func BadRangeFuncType(seq func(func(Client) bool)) {
	for c := range seq {
		_ = c.(interface{ Extra() })
	}
}

func BadDirectIndex(xs []Client) {
	_ = xs[0].(interface{ Extra() })
}

func GoodSliceIndexRange(xs []Client) {
	for i := range xs {
		_ = any(i).(int)
	}
}

func GoodMapStringKeyRange(m map[string]Client) {
	for k := range m {
		_ = any(k).(string)
	}
}

func GoodOtherSliceRange(ys []Other) {
	for _, y := range ys {
		_ = y.(interface{ Extra() })
	}
}
`,
	}
	cases := []struct {
		expr string
		want int
	}{
		{"forbid_type_assert(Client) func=BadSliceRange", 1},
		{"forbid_type_assert(Client) func=BadStructMapRange", 1},
		{"forbid_type_assert(Client) func=BadNestedMapSliceRange", 1},
		{"forbid_type_assert(Client) func=BadChanRange", 1},
		{"forbid_type_assert(Client) func=BadMapKeyRange", 1},
		{"forbid_type_assert(Client) func=BadNamedSliceRange", 1},
		{"forbid_type_assert(Client) func=BadVariadicRange", 1},
		{"forbid_type_assert(Client) func=BadMethodReturnRange", 1},
		{"forbid_type_assert(Client) func=BadIterSeqRange", 1},
		{"forbid_type_assert(Client) func=BadRangeFuncType", 1},
		{"forbid_type_assert(Client) func=BadDirectIndex", 1},
		{"forbid_type_assert(Client) func=GoodSliceIndexRange", 0},
		{"forbid_type_assert(Client) func=GoodMapStringKeyRange", 0},
		{"forbid_type_assert(Client) func=GoodOtherSliceRange", 0},
	}
	for _, tc := range cases {
		if got := evalSpecOnMap(t, files, tc.expr, []string{"pkg/a/"}); len(got) != tc.want {
			t.Errorf("%s = %v, want %d finding(s)", tc.expr, got, tc.want)
		}
	}
}

func TestCheckDSLForbidTypeAssertLexicalScopeAndMultiResult(t *testing.T) {
	files := map[string]string{
		"pkg/a/types.go": `package a
type Client interface{ Send() }
type Other interface{ Run() }
type svc struct{}
func pair() (int, Client) { return 0, nil }
func (svc) pairMethod() (string, Client) { return "", nil }
`,
		"pkg/a/a.go": `package a

func BadOuterShadowedLater(c Client) {
	_ = c.(interface{ Extra() })
	{
		var c Other
		_ = c
	}
}

func BadAfterInnerShadow(c Client) {
	{
		var c Other
		_ = c
	}
	_ = c.(interface{ Extra() })
}

func GoodInnerShadowedToOther(client Client) {
	{
		var client Other
		_ = client.(interface{ Extra() })
	}
}

func BadInnerShadowToClient(c Other) {
	{
		var c Client
		_ = c.(interface{ Extra() })
	}
	_ = c.(interface{ Extra() })
}

func BadClosureShadow(c Client) {
	fn := func(c Other) {
		_ = c.(interface{ Extra() })
	}
	_ = fn
	_ = c.(interface{ Extra() })
}

func BadOuterAnyAssignedInIf(src Client, ok bool) {
	var c any
	if ok {
		c = src
	}
	_ = c.(interface{ Extra() })
}

func BadSelfShadowAssign(c Client) {
	c := c.(interface{ Extra() })
	_ = c
}

func BadSelectRecv(ch <-chan Client) {
	select {
	case c := <-ch:
		_ = c.(interface{ Extra() })
	default:
	}
}

func BadMultiResultFunc() {
	_, c := pair()
	_ = c.(interface{ Extra() })
}

func BadMultiResultMethod(s svc) {
	_, c := s.pairMethod()
	_ = c.(interface{ Extra() })
}

func BadMultiResultVarDecl() {
	var _, c = pair()
	_ = c.(interface{ Extra() })
}

func BadMultiResultFuncParam(fn func() (int, Client)) {
	_, c := fn()
	_ = c.(interface{ Extra() })
}

func GoodMultiResultFirstSlot() {
	n, _ := pair()
	_ = any(n).(int)
}

func BadMapCommaOkVal(m map[string]Client) {
	v, _ := m["k"]
	_ = v.(interface{ Extra() })
}

func GoodMapCommaOkFlag(m map[string]Client) {
	_, ok := m["k"]
	_ = any(ok).(bool)
}

func BadParallelSwap(a Client, b Other) {
	var x, y any = a, b
	x, y = y, x
	_ = y.(interface{ Extra() })
}

func GoodParallelSwap(a Client, b Other) {
	var x, y any = a, b
	x, y = y, x
	_ = x.(interface{ Extra() })
}
`,
	}
	cases := []struct {
		expr string
		want int
	}{
		{"forbid_type_assert(Client) func=BadOuterShadowedLater", 1},
		{"forbid_type_assert(Client) func=BadAfterInnerShadow", 1},
		{"forbid_type_assert(Client) func=GoodInnerShadowedToOther", 0},
		{"forbid_type_assert(Client) func=BadInnerShadowToClient", 1},
		{"forbid_type_assert(Client) func=BadClosureShadow", 1},
		{"forbid_type_assert(Client) func=BadOuterAnyAssignedInIf", 1},
		{"forbid_type_assert(Client) func=BadSelfShadowAssign", 1},
		{"forbid_type_assert(Client) func=BadSelectRecv", 1},
		{"forbid_type_assert(Client) func=BadMultiResultFunc", 1},
		{"forbid_type_assert(Client) func=BadMultiResultMethod", 1},
		{"forbid_type_assert(Client) func=BadMultiResultVarDecl", 1},
		{"forbid_type_assert(Client) func=BadMultiResultFuncParam", 1},
		{"forbid_type_assert(Client) func=GoodMultiResultFirstSlot", 0},
		{"forbid_type_assert(Client) func=BadMapCommaOkVal", 1},
		{"forbid_type_assert(Client) func=GoodMapCommaOkFlag", 0},
		{"forbid_type_assert(Client) func=BadParallelSwap", 1},
		{"forbid_type_assert(Client) func=GoodParallelSwap", 0},
	}
	for _, tc := range cases {
		if got := evalSpecOnMap(t, files, tc.expr, []string{"pkg/a/"}); len(got) != tc.want {
			t.Errorf("%s = %v, want %d finding(s)", tc.expr, got, tc.want)
		}
	}
}

func TestCheckDSLLoopFixpointConvergenceAndFailClosed(t *testing.T) {
	files := map[string]string{
		"pkg/a/a.go": `package a
import "sync"
var mu sync.Mutex
func noop() {}
func authorize() {}
func emit() {}

func Start() {
	a, b, c, d, e := noop, noop, noop, noop, noop
	for i := 0; i < 20; i++ {
		a()
		a, b, c, d, e = b, c, d, e, emit
	}
	authorize()
	emit()
}

func GotoShift() {
	a, b, c, d, e := noop, noop, noop, noop, noop
	i := 0
top:
	if i < 20 {
		a()
		a, b, c, d, e = b, c, d, e, emit
		i++
		goto top
	}
	authorize()
	emit()
}

func LockShift() {
	mu.Lock()
	defer mu.Unlock()
	a, b, c, d, e, f, g, h, j, k := noop, noop, noop, noop, noop, noop, noop, noop, noop, noop
	for i := 0; i < 20; i++ {
		a()
		a, b, c, d, e, f, g, h, j, k = b, c, d, e, f, g, h, j, k, emit
	}
}

func GoodShift() {
	authorize()
	a, b, c, d, e := noop, noop, noop, noop, noop
	for i := 0; i < 20; i++ {
		a()
		a, b, c, d, e = b, c, d, e, emit
	}
}
`,
	}
	for _, tc := range []struct {
		expr     string
		wantFail bool
	}{
		{"call_order(authorize < emit) func=Start", true},
		{"call_order(authorize < emit) func=GotoShift", true},
		{"no_call_under_lock(mu -> emit) func=LockShift", true},
		{"call_order(authorize < emit) func=GoodShift", false},
	} {
		got := evalSpecOnMap(t, files, tc.expr, []string{"pkg/a/"})
		if tc.wantFail && len(got) == 0 {
			t.Errorf("%s unexpectedly passed", tc.expr)
		}
		if !tc.wantFail && len(got) != 0 {
			t.Errorf("%s unexpectedly failed: %v", tc.expr, got)
		}
	}

	const chainLen = 70
	var vars, initVals, shiftRHS []string
	for i := range chainLen {
		vars = append(vars, "v"+strconv.Itoa(i))
		initVals = append(initVals, "noop")
		if i+1 < chainLen {
			shiftRHS = append(shiftRHS, "v"+strconv.Itoa(i+1))
		} else {
			shiftRHS = append(shiftRHS, "emit")
		}
	}
	lhs := strings.Join(vars, ", ")
	inits := strings.Join(initVals, ", ")
	rhs := strings.Join(shiftRHS, ", ")
	var sb strings.Builder
	sb.WriteString("package a\nimport \"sync\"\nvar mu sync.Mutex\nfunc noop() {}\nfunc authorize() {}\nfunc emit() {}\n")
	sb.WriteString("func DeepOrder() {\n\t" + lhs + " := " + inits + "\n\tfor i := 0; i < 100; i++ {\n\t\tv0()\n\t\t" + lhs + " = " + rhs + "\n\t}\n\tauthorize()\n\temit()\n}\n")
	sb.WriteString("func DeepLock() {\n\tmu.Lock()\n\tdefer mu.Unlock()\n\t" + lhs + " := " + inits + "\n\tfor i := 0; i < 100; i++ {\n\t\tv0()\n\t\t" + lhs + " = " + rhs + "\n\t}\n}\n")

	deepFiles := map[string]string{"pkg/a/a.go": sb.String()}
	if got := evalSpecOnMap(t, deepFiles, "call_order(authorize < emit) func=DeepOrder", []string{"pkg/a/"}); len(got) == 0 {
		t.Fatalf("expected non-converging call_order loop to fail closed")
	}
	if got := evalSpecOnMap(t, deepFiles, "no_call_under_lock(mu -> emit) func=DeepLock", []string{"pkg/a/"}); len(got) == 0 {
		t.Fatalf("expected non-converging lock loop to fail closed")
	}
}

func TestCheckDSLKeyedCallbackCollectionLiterals(t *testing.T) {
	files := map[string]string{
		"pkg/a/a.go": `package a

import "sync"

var mu sync.Mutex

type callbackSlice []func()

var pkgCallbacks = []func(){0: emit}

func noop() {}
func authorize() {}
func emit() {}

func getCallbacks() []func() {
	return []func(){0: emit}
}

func Start() {
	mu.Lock()
	callbacks := []func(){0: emit}
	callbacks[0]()
	mu.Unlock()
}

func KeyedArray() {
	mu.Lock()
	callbacks := [2]func(){1: emit}
	callbacks[1]()
	mu.Unlock()
}

func MapLiteral() {
	mu.Lock()
	callbacks := map[string]func(){"go": emit}
	callbacks["go"]()
	mu.Unlock()
}

func NamedCollection() {
	mu.Lock()
	callbacks := callbackSlice{0: emit}
	callbacks[0]()
	mu.Unlock()
}

func NestedElided() {
	mu.Lock()
	callbacks := [][]func(){0: {0: emit}}
	callbacks[0][0]()
	mu.Unlock()
}

func DirectIndexed() {
	mu.Lock()
	([]func(){0: emit})[0]()
	mu.Unlock()
}

func PkgVarKeyed() {
	mu.Lock()
	pkgCallbacks[0]()
	mu.Unlock()
}

func ReturnedKeyed() {
	mu.Lock()
	getCallbacks()[0]()
	mu.Unlock()
}

func RangeMapLiteral() {
	mu.Lock()
	for _, cb := range map[string]func(){"a": emit} {
		cb()
	}
	mu.Unlock()
}

func OrderKeyed() {
	callbacks := []func(){0: emit}
	callbacks[0]()
	authorize()
}

func OrderDirectIndexed() {
	([]func(){0: emit})[0]()
	authorize()
}

func RequireKeyed() {
	callbacks := []func(){0: authorize}
	callbacks[0]()
}

func SafeKeyed() {
	mu.Lock()
	callbacks := []func(){0: noop}
	callbacks[0]()
	mu.Unlock()
}
`,
	}
	for _, tc := range []struct {
		expr     string
		wantFail bool
	}{
		{"no_call_under_lock(mu -> emit) func=Start", true},
		{"no_call_under_lock(mu -> emit) func=KeyedArray", true},
		{"no_call_under_lock(mu -> emit) func=MapLiteral", true},
		{"no_call_under_lock(mu -> emit) func=NamedCollection", true},
		{"no_call_under_lock(mu -> emit) func=NestedElided", true},
		{"no_call_under_lock(mu -> emit) func=DirectIndexed", true},
		{"no_call_under_lock(mu -> emit) func=PkgVarKeyed", true},
		{"no_call_under_lock(mu -> emit) func=ReturnedKeyed", true},
		{"no_call_under_lock(mu -> emit) func=RangeMapLiteral", true},
		{"call_order(authorize < emit) func=OrderKeyed", true},
		{"call_order(authorize < emit) func=OrderDirectIndexed", true},
		{"require_call(authorize) func=RequireKeyed", false},
		{"no_call_under_lock(mu -> emit) func=SafeKeyed", false},
	} {
		got := evalSpecOnMap(t, files, tc.expr, []string{"pkg/a/"})
		if tc.wantFail && len(got) == 0 {
			t.Errorf("%s unexpectedly passed", tc.expr)
		}
		if !tc.wantFail && len(got) != 0 {
			t.Errorf("%s unexpectedly failed: %v", tc.expr, got)
		}
	}
}

func TestCheckDSLMapParameterCallbacks(t *testing.T) {
	files := map[string]string{
		"pkg/a/a.go": `package a

import "sync"

var mu sync.Mutex

func noop() {}
func authorize() {}
func emit() {}

func run(callbacks map[string]func()) {
	callbacks["emit"]()
}

func runRange(callbacks map[string]func()) {
	for _, cb := range callbacks {
		cb()
	}
}

func runNested(callbacks map[string][]func()) {
	callbacks["k"][0]()
}

func runLock(locks map[string]*sync.Mutex) {
	locks["m"].Lock()
	emit()
	locks["m"].Unlock()
}

func Start() {
	mu.Lock()
	run(map[string]func(){"emit": emit})
	mu.Unlock()
}

func StartRange() {
	mu.Lock()
	runRange(map[string]func(){"emit": emit})
	mu.Unlock()
}

func StartNested() {
	mu.Lock()
	runNested(map[string][]func(){"k": {0: emit}})
	mu.Unlock()
}

func StartLockMap() {
	runLock(map[string]*sync.Mutex{"m": &mu})
}

func OrderMapParam() {
	run(map[string]func(){"emit": emit})
	authorize()
}

func RequireMapParam() {
	run(map[string]func(){"auth": authorize})
}

func SafeMapParam() {
	mu.Lock()
	run(map[string]func(){"ok": noop})
	mu.Unlock()
}
`,
	}
	for _, tc := range []struct {
		expr     string
		wantFail bool
	}{
		{"no_call_under_lock(mu -> emit) func=Start", true},
		{"no_call_under_lock(mu -> emit) func=StartRange", true},
		{"no_call_under_lock(mu -> emit) func=StartNested", true},
		{"no_call_under_lock(mu -> emit) func=StartLockMap", true},
		{"call_order(authorize < emit) func=OrderMapParam", true},
		{"require_call(authorize) func=RequireMapParam", false},
		{"no_call_under_lock(mu -> emit) func=SafeMapParam", false},
	} {
		got := evalSpecOnMap(t, files, tc.expr, []string{"pkg/a/"})
		if tc.wantFail && len(got) == 0 {
			t.Errorf("%s unexpectedly passed", tc.expr)
		}
		if !tc.wantFail && len(got) != 0 {
			t.Errorf("%s unexpectedly failed: %v", tc.expr, got)
		}
	}
}

func TestCheckDSLIndexedAssignmentAndAppendCallbacks(t *testing.T) {
	files := map[string]string{
		"pkg/a/a.go": `package a

import "sync"

var mu sync.Mutex
var pkgEmitSlice = []func(){emit, noop}
var pkgNoopSlice = []func(){noop}

func noop() {}
func authorize() {}
func emit() {}

func getPair() (func(), func()) {
	return noop, emit
}

func Start() {
	mu.Lock()
	callbacks := []func(){noop}
	callbacks[0] = emit
	callbacks[0]()
	mu.Unlock()
}

func MapIndexAssign() {
	mu.Lock()
	callbacks := make(map[string]func())
	callbacks["go"] = emit
	callbacks["go"]()
	mu.Unlock()
}

func NestedIndexAssign() {
	mu.Lock()
	callbacks := [][]func(){{noop}}
	callbacks[0][0] = emit
	callbacks[0][0]()
	mu.Unlock()
}

func PreserveOtherIndex() {
	mu.Lock()
	callbacks := []func(){emit, noop}
	callbacks[1] = noop
	callbacks[0]()
	mu.Unlock()
}

func LoopIndexAssign() {
	mu.Lock()
	callbacks := []func(){noop}
	for i := 0; i < 5; i++ {
		callbacks[0] = emit
	}
	callbacks[0]()
	mu.Unlock()
}

func ClosureIndexAssign() {
	callbacks := []func(){noop}
	set := func() { callbacks[0] = emit }
	set()
	mu.Lock()
	callbacks[0]()
	mu.Unlock()
}

func MultiReturnIndexAssign() {
	mu.Lock()
	callbacks := []func(){noop, noop}
	callbacks[0], callbacks[1] = getPair()
	callbacks[1]()
	mu.Unlock()
}

func AppendAndSlice() {
	mu.Lock()
	var callbacks []func()
	callbacks = append(callbacks, emit)
	sub := callbacks[:1]
	sub[0]()
	mu.Unlock()
}

func PkgSliceKeepExisting() {
	mu.Lock()
	pkgEmitSlice[1] = noop
	pkgEmitSlice[0]()
	mu.Unlock()
}

func PkgSliceAddEmit() {
	mu.Lock()
	pkgNoopSlice[0] = emit
	pkgNoopSlice[0]()
	mu.Unlock()
}

func IndexedLockAssign() {
	locks := make([]*sync.Mutex, 1)
	locks[0] = &mu
	locks[0].Lock()
	emit()
	locks[0].Unlock()
}

func OrderIndexAssign() {
	callbacks := []func(){noop}
	callbacks[0] = emit
	callbacks[0]()
	authorize()
}

func OrderAppend() {
	var callbacks []func()
	callbacks = append(callbacks, emit)
	callbacks[0]()
	authorize()
}

func RequireIndexAssign() {
	callbacks := []func(){noop}
	callbacks[0] = authorize
	callbacks[0]()
}

func SafeIndexAssign() {
	mu.Lock()
	callbacks := []func(){noop}
	callbacks[0] = noop
	callbacks[0]()
	mu.Unlock()
}
`,
	}
	for _, tc := range []struct {
		expr     string
		wantFail bool
	}{
		{"no_call_under_lock(mu -> emit) func=Start", true},
		{"no_call_under_lock(mu -> emit) func=MapIndexAssign", true},
		{"no_call_under_lock(mu -> emit) func=NestedIndexAssign", true},
		{"no_call_under_lock(mu -> emit) func=PreserveOtherIndex", true},
		{"no_call_under_lock(mu -> emit) func=LoopIndexAssign", true},
		{"no_call_under_lock(mu -> emit) func=ClosureIndexAssign", true},
		{"no_call_under_lock(mu -> emit) func=MultiReturnIndexAssign", true},
		{"no_call_under_lock(mu -> emit) func=AppendAndSlice", true},
		{"no_call_under_lock(mu -> emit) func=PkgSliceKeepExisting", true},
		{"no_call_under_lock(mu -> emit) func=PkgSliceAddEmit", true},
		{"no_call_under_lock(mu -> emit) func=IndexedLockAssign", true},
		{"call_order(authorize < emit) func=OrderIndexAssign", true},
		{"call_order(authorize < emit) func=OrderAppend", true},
		{"require_call(authorize) func=RequireIndexAssign", false},
		{"no_call_under_lock(mu -> emit) func=SafeIndexAssign", false},
	} {
		got := evalSpecOnMap(t, files, tc.expr, []string{"pkg/a/"})
		if tc.wantFail && len(got) == 0 {
			t.Errorf("%s unexpectedly passed", tc.expr)
		}
		if !tc.wantFail && len(got) != 0 {
			t.Errorf("%s unexpectedly failed: %v", tc.expr, got)
		}
	}
}

func TestCheckDSLStructFieldCallbacks(t *testing.T) {
	files := map[string]string{
		"pkg/a/a.go": `package a

import "sync"

var mu sync.Mutex

func emit()      {}
func authorize() {}
func noop()      {}

type Holder struct {
	cb  func()
	cbs []func()
	m   *sync.Mutex
}

func (h Holder) Run() {
	h.cb()
}

type Outer struct {
	inner Holder
}

var globalHolder = Holder{cb: emit}

func makeHolder() Holder {
	return Holder{cb: emit}
}

func runHolder(h Holder) {
	h.cb()
}

func runHolderPtr(h *Holder) {
	h.cb()
}

func Start() {
	mu.Lock()
	s := struct{ cb func() }{cb: emit}
	s.cb()
	mu.Unlock()
}

func NamedKeyedStruct() {
	mu.Lock()
	s := Holder{cb: emit}
	s.cb()
	mu.Unlock()
}

func NamedPositionalStruct() {
	mu.Lock()
	s := Holder{emit, nil, nil}
	s.cb()
	mu.Unlock()
}

func PointerLiteralStruct() {
	mu.Lock()
	s := &Holder{cb: emit}
	s.cb()
	mu.Unlock()
}

func DerefPointerStruct() {
	mu.Lock()
	p := &Holder{cb: emit}
	(*p).cb()
	mu.Unlock()
}

func FieldReassign() {
	mu.Lock()
	var s Holder
	s.cb = emit
	s.cb()
	mu.Unlock()
}

func NestedStructField() {
	mu.Lock()
	o := Outer{inner: Holder{cb: emit}}
	o.inner.cb()
	mu.Unlock()
}

func StructCopyAndAlias() {
	mu.Lock()
	s := Holder{cb: emit}
	t := s
	fn := t.cb
	fn()
	mu.Unlock()
}

func HelperParamStruct() {
	mu.Lock()
	runHolder(Holder{cb: emit})
	mu.Unlock()
}

func HelperParamStructPtr() {
	mu.Lock()
	runHolderPtr(&Holder{cb: emit})
	mu.Unlock()
}

func MethodReceiverField() {
	mu.Lock()
	s := Holder{cb: emit}
	s.Run()
	mu.Unlock()
}

func ReturnedStructField() {
	mu.Lock()
	makeHolder().cb()
	mu.Unlock()
}

func DirectLiteralFieldCall() {
	mu.Lock()
	(struct{ cb func() }{cb: emit}).cb()
	mu.Unlock()
}

func PkgGlobalStructField() {
	mu.Lock()
	globalHolder.cb()
	mu.Unlock()
}

func StructSliceField() {
	mu.Lock()
	s := Holder{cbs: []func(){noop}}
	s.cbs[0] = emit
	s.cbs[0]()
	mu.Unlock()
}

func StructSliceRangeField() {
	mu.Lock()
	s := Holder{cbs: []func(){emit}}
	for _, fn := range s.cbs {
		fn()
	}
	mu.Unlock()
}

func SliceOfHoldersField() {
	mu.Lock()
	hs := []Holder{{cb: emit}, {cb: noop}}
	hs[1].cb = noop
	hs[0].cb()
	mu.Unlock()
}

func StructLockField() {
	s := Holder{m: &mu}
	s.m.Lock()
	emit()
	s.m.Unlock()
}

func DeferredStructField() {
	s := Holder{cb: emit}
	mu.Lock()
	defer s.cb()
}

func OrderStructField() {
	s := Holder{cb: emit}
	s.cb()
	authorize()
}

func OrderDeferredStructField() {
	s := Holder{cb: emit}
	defer s.cb()
}

func RequireStructField() {
	s := Holder{cb: authorize}
	s.cb()
}

func SafeOtherField() {
	mu.Lock()
	s := struct{ ok, bad func() }{ok: noop, bad: emit}
	s.ok()
	mu.Unlock()
}

func SafeOverwrittenField() {
	mu.Lock()
	s := Holder{cb: emit}
	s.cb = noop
	s.cb()
	mu.Unlock()
}

func SafeShadowedStruct(cond bool) {
	mu.Lock()
	s := Holder{cb: emit}
	if cond {
		var s Holder
		s.cb()
	}
	_ = s
	mu.Unlock()
}
`,
	}
	for _, tc := range []struct {
		expr     string
		wantFail bool
	}{
		{"no_call_under_lock(mu -> emit) func=Start", true},
		{"no_call_under_lock(mu -> emit) func=NamedKeyedStruct", true},
		{"no_call_under_lock(mu -> emit) func=NamedPositionalStruct", true},
		{"no_call_under_lock(mu -> emit) func=PointerLiteralStruct", true},
		{"no_call_under_lock(mu -> emit) func=DerefPointerStruct", true},
		{"no_call_under_lock(mu -> emit) func=FieldReassign", true},
		{"no_call_under_lock(mu -> emit) func=NestedStructField", true},
		{"no_call_under_lock(mu -> emit) func=StructCopyAndAlias", true},
		{"no_call_under_lock(mu -> emit) func=HelperParamStruct", true},
		{"no_call_under_lock(mu -> emit) func=HelperParamStructPtr", true},
		{"no_call_under_lock(mu -> emit) func=MethodReceiverField", true},
		{"no_call_under_lock(mu -> emit) func=ReturnedStructField", true},
		{"no_call_under_lock(mu -> emit) func=DirectLiteralFieldCall", true},
		{"no_call_under_lock(mu -> emit) func=PkgGlobalStructField", true},
		{"no_call_under_lock(mu -> emit) func=StructSliceField", true},
		{"no_call_under_lock(mu -> emit) func=StructSliceRangeField", true},
		{"no_call_under_lock(mu -> emit) func=SliceOfHoldersField", true},
		{"no_call_under_lock(mu -> emit) func=StructLockField", true},
		{"no_call_under_lock(mu -> emit) func=DeferredStructField", true},
		{"call_order(authorize < emit) func=OrderStructField", true},
		{"call_order(authorize < emit) func=OrderDeferredStructField", true},
		{"require_call(authorize) func=RequireStructField", false},
		{"no_call_under_lock(mu -> emit) func=SafeOtherField", false},
		{"no_call_under_lock(mu -> emit) func=SafeOverwrittenField", false},
		{"no_call_under_lock(mu -> emit) func=SafeShadowedStruct", false},
	} {
		got := evalSpecOnMap(t, files, tc.expr, []string{"pkg/a/"})
		if tc.wantFail && len(got) == 0 {
			t.Errorf("%s unexpectedly passed", tc.expr)
		}
		if !tc.wantFail && len(got) != 0 {
			t.Errorf("%s unexpectedly failed: %v", tc.expr, got)
		}
	}
}

func TestCheckDSLBuiltinCopyCallbacks(t *testing.T) {
	files := map[string]string{
		"pkg/a/a.go": `package a

import (
	"maps"
	"slices"
	"sync"
)

var mu sync.Mutex

func emit()      {}
func authorize() {}
func noop()      {}

type Holder struct {
	cb  func()
	cbs []func()
}

var (
	pkgEmitSlice = []func(){emit}
	pkgNoopSlice = []func(){noop}
	pkgHolders   = []Holder{{cb: emit}}
)

func Start() {
	mu.Lock()
	callbacks := []func(){noop}
	copy(callbacks, []func(){emit})
	callbacks[0]()
	mu.Unlock()
}

func CopySubsliceDst() {
	mu.Lock()
	callbacks := []func(){noop, noop}
	copy(callbacks[1:], []func(){emit})
	callbacks[1]()
	mu.Unlock()
}

func CopyStructSliceField() {
	mu.Lock()
	s := Holder{cbs: []func(){noop}}
	copy(s.cbs, []func(){emit})
	s.cbs[0]()
	mu.Unlock()
}

func CopyFromPkgSlice() {
	mu.Lock()
	callbacks := []func(){noop}
	copy(callbacks, pkgEmitSlice)
	callbacks[0]()
	mu.Unlock()
}

func CopyIntoPkgSlice() {
	mu.Lock()
	copy(pkgNoopSlice, []func(){emit})
	pkgNoopSlice[0]()
	mu.Unlock()
}

func CopyStructSliceFromPkg() {
	mu.Lock()
	hs := make([]Holder, 1)
	copy(hs, pkgHolders)
	hs[0].cb()
	mu.Unlock()
}

func CopyInAssignExpr() {
	mu.Lock()
	callbacks := []func(){noop}
	n := copy(callbacks, []func(){emit})
	_ = n
	callbacks[0]()
	mu.Unlock()
}

func CopyInCondExpr() {
	mu.Lock()
	callbacks := []func(){noop}
	if copy(callbacks, []func(){emit}) > 0 {
		callbacks[0]()
	}
	mu.Unlock()
}

func CopyInClosure() {
	mu.Lock()
	callbacks := []func(){noop}
	func() {
		copy(callbacks, []func(){emit})
	}()
	callbacks[0]()
	mu.Unlock()
}

func CopyDeferredLIFO() {
	callbacks := []func(){noop}
	mu.Lock()
	defer func() { callbacks[0]() }()
	defer copy(callbacks, []func(){emit})
}

func MapsCopyCallbacks() {
	mu.Lock()
	dst := map[string]func(){"ok": noop}
	maps.Copy(dst, map[string]func(){"bad": emit})
	dst["bad"]()
	mu.Unlock()
}

func SlicesCloneCallbacks() {
	mu.Lock()
	cloned := slices.Clone([]func(){emit})
	cloned[0]()
	mu.Unlock()
}

func SlicesConcatCallbacks() {
	mu.Lock()
	all := slices.Concat([]func(){noop}, []func(){emit})
	all[1]()
	mu.Unlock()
}

func MapsCloneCallbacks() {
	mu.Lock()
	cloned := maps.Clone(map[string]func(){"bad": emit})
	cloned["bad"]()
	mu.Unlock()
}

func OrderCopyCallbacks() {
	callbacks := []func(){noop}
	copy(callbacks, []func(){emit})
	callbacks[0]()
	authorize()
}

func RequireCopyCallbacks() {
	callbacks := []func(){noop}
	copy(callbacks, []func(){authorize})
	callbacks[0]()
}

func SafeCopyNoop() {
	mu.Lock()
	callbacks := make([]func(), 1)
	copy(callbacks, []func(){noop})
	callbacks[0]()
	mu.Unlock()
}

func SafeShadowedCopy() {
	mu.Lock()
	copy := func(a, b []func()) {}
	callbacks := []func(){noop}
	copy(callbacks, []func(){emit})
	callbacks[0]()
	mu.Unlock()
}
`,
	}
	for _, tc := range []struct {
		expr     string
		wantFail bool
	}{
		{"no_call_under_lock(mu -> emit) func=Start", true},
		{"no_call_under_lock(mu -> emit) func=CopySubsliceDst", true},
		{"no_call_under_lock(mu -> emit) func=CopyStructSliceField", true},
		{"no_call_under_lock(mu -> emit) func=CopyFromPkgSlice", true},
		{"no_call_under_lock(mu -> emit) func=CopyIntoPkgSlice", true},
		{"no_call_under_lock(mu -> emit) func=CopyStructSliceFromPkg", true},
		{"no_call_under_lock(mu -> emit) func=CopyInAssignExpr", true},
		{"no_call_under_lock(mu -> emit) func=CopyInCondExpr", true},
		{"no_call_under_lock(mu -> emit) func=CopyInClosure", true},
		{"no_call_under_lock(mu -> emit) func=CopyDeferredLIFO", true},
		{"no_call_under_lock(mu -> emit) func=MapsCopyCallbacks", true},
		{"no_call_under_lock(mu -> emit) func=SlicesCloneCallbacks", true},
		{"no_call_under_lock(mu -> emit) func=SlicesConcatCallbacks", true},
		{"no_call_under_lock(mu -> emit) func=MapsCloneCallbacks", true},
		{"call_order(authorize < emit) func=OrderCopyCallbacks", true},
		{"require_call(authorize) func=RequireCopyCallbacks", false},
		{"no_call_under_lock(mu -> emit) func=SafeCopyNoop", false},
		{"no_call_under_lock(mu -> emit) func=SafeShadowedCopy", false},
	} {
		got := evalSpecOnMap(t, files, tc.expr, []string{"pkg/a/"})
		if tc.wantFail && len(got) == 0 {
			t.Errorf("%s unexpectedly passed", tc.expr)
		}
		if !tc.wantFail && len(got) != 0 {
			t.Errorf("%s unexpectedly failed: %v", tc.expr, got)
		}
	}
}

func TestCheckDSLSlicedRangeCallbacks(t *testing.T) {
	files := map[string]string{
		"pkg/a/a.go": `package a

import (
	"slices"
	"sync"
)

var mu sync.Mutex

func emit()      {}
func authorize() {}
func noop()      {}

type Holder struct {
	cb  func()
	cbs []func()
}

var (
	pkgEmitSlice = []func(){emit}
	pkgHolder    = Holder{cbs: []func(){emit}}
)

func makeCallbacks() []func() {
	return []func(){emit}
}

func Start() {
	callbacks := []func(){emit}
	mu.Lock()
	for _, cb := range callbacks[:] {
		cb()
	}
	mu.Unlock()
}

func RangeSubsliceBounds() {
	callbacks := []func(){noop, emit}
	mu.Lock()
	for _, cb := range callbacks[1:2] {
		cb()
	}
	mu.Unlock()
}

func RangeStructFieldSlice() {
	s := Holder{cbs: []func(){emit}}
	mu.Lock()
	for _, cb := range s.cbs[:] {
		cb()
	}
	mu.Unlock()
}

func RangePkgSlice() {
	mu.Lock()
	for _, cb := range pkgEmitSlice {
		cb()
	}
	mu.Unlock()
}

func RangePkgSliceSliced() {
	mu.Lock()
	for _, cb := range pkgEmitSlice[:] {
		cb()
	}
	mu.Unlock()
}

func RangePkgHolderFieldSliced() {
	mu.Lock()
	for _, cb := range pkgHolder.cbs[:] {
		cb()
	}
	mu.Unlock()
}

func RangeReturnedSlice() {
	mu.Lock()
	for _, cb := range makeCallbacks()[:] {
		cb()
	}
	mu.Unlock()
}

func RangeAppendPkgSlice() {
	mu.Lock()
	for _, cb := range append(pkgEmitSlice, noop)[:] {
		cb()
	}
	mu.Unlock()
}

func RangeClonedPkgSlice() {
	mu.Lock()
	for _, cb := range slices.Clone(pkgEmitSlice) {
		cb()
	}
	mu.Unlock()
}

func RangeArrayPtr() {
	arr := [1]func(){emit}
	mu.Lock()
	for _, cb := range &arr {
		cb()
	}
	mu.Unlock()
}

func RangeDerefArrayPtr() {
	arr := [1]func(){emit}
	p := &arr
	mu.Lock()
	for _, cb := range *p {
		cb()
	}
	mu.Unlock()
}

func RangeSlicedHolders() {
	hs := []Holder{{cb: emit}}
	mu.Lock()
	for _, h := range hs[:] {
		h.cb()
	}
	mu.Unlock()
}

func OrderSlicedRange() {
	callbacks := []func(){emit}
	for _, cb := range callbacks[:] {
		cb()
	}
	authorize()
}

func RequireSlicedRange() {
	callbacks := []func(){authorize}
	for _, cb := range callbacks[:] {
		cb()
	}
}

func SafeSlicedRange() {
	callbacks := []func(){noop}
	mu.Lock()
	for _, cb := range callbacks[:] {
		cb()
	}
	mu.Unlock()
}
`,
	}
	assertCheckDSLExprCases(t, files, []checkDSLExprCase{
		{"no_call_under_lock(mu -> emit) func=Start", true},
		{"no_call_under_lock(mu -> emit) func=RangeSubsliceBounds", true},
		{"no_call_under_lock(mu -> emit) func=RangeStructFieldSlice", true},
		{"no_call_under_lock(mu -> emit) func=RangePkgSlice", true},
		{"no_call_under_lock(mu -> emit) func=RangePkgSliceSliced", true},
		{"no_call_under_lock(mu -> emit) func=RangePkgHolderFieldSliced", true},
		{"no_call_under_lock(mu -> emit) func=RangeReturnedSlice", true},
		{"no_call_under_lock(mu -> emit) func=RangeAppendPkgSlice", true},
		{"no_call_under_lock(mu -> emit) func=RangeClonedPkgSlice", true},
		{"no_call_under_lock(mu -> emit) func=RangeArrayPtr", true},
		{"no_call_under_lock(mu -> emit) func=RangeDerefArrayPtr", true},
		{"no_call_under_lock(mu -> emit) func=RangeSlicedHolders", true},
		{"call_order(authorize < emit) func=OrderSlicedRange", true},
		{"require_call(authorize) func=RequireSlicedRange", false},
		{"no_call_under_lock(mu -> emit) func=SafeSlicedRange", false},
	})
}

type checkDSLExprCase struct {
	expr     string
	wantFail bool
}

func assertCheckDSLExprCases(t *testing.T, files map[string]string, cases []checkDSLExprCase) {
	t.Helper()
	for _, tc := range cases {
		got := evalSpecOnMap(t, files, tc.expr, []string{"pkg/a/"})
		if tc.wantFail && len(got) == 0 {
			t.Errorf("%s unexpectedly passed", tc.expr)
		}
		if !tc.wantFail && len(got) != 0 {
			t.Errorf("%s unexpectedly failed: %v", tc.expr, got)
		}
	}
}

func TestCheckDSLCollectionAliasWrites(t *testing.T) {
	files := map[string]string{
		"pkg/a/a.go": `package a

import (
	"maps"
	"slices"
	"sync"
)

var mu sync.Mutex

func emit()      {}
func authorize() {}
func noop()      {}

type Holder struct {
	cb  func()
	cbs []func()
}

var pkgNoopSlice = []func(){noop}

func Start() {
	mu.Lock()
	callbacks := []func(){noop}
	alias := callbacks
	alias[0] = emit
	callbacks[0]()
	mu.Unlock()
}

func SubsliceCopyAlias() {
	mu.Lock()
	callbacks := []func(){noop}
	sub := callbacks[:]
	copy(sub, []func(){emit})
	callbacks[0]()
	mu.Unlock()
}

func ReverseAliasWrite() {
	mu.Lock()
	callbacks := []func(){noop}
	alias := callbacks
	callbacks[0] = emit
	alias[0]()
	mu.Unlock()
}

func TransitiveSubsliceAlias() {
	mu.Lock()
	callbacks := []func(){noop}
	a := callbacks
	b := a[:]
	b[0] = emit
	callbacks[0]()
	mu.Unlock()
}

func SiblingAliases() {
	mu.Lock()
	callbacks := []func(){noop}
	a1 := callbacks
	a2 := callbacks
	a1[0] = emit
	a2[0]()
	mu.Unlock()
}

func BranchAlias(cond bool) {
	mu.Lock()
	a := []func(){noop}
	b := []func(){noop}
	var alias []func()
	if cond {
		alias = a
	} else {
		alias = b
	}
	alias[0] = emit
	a[0]()
	mu.Unlock()
}

func MapAliasWrite() {
	mu.Lock()
	m := map[string]func(){"k": noop}
	alias := m
	alias["k"] = emit
	m["k"]()
	mu.Unlock()
}

func MapAliasCopy() {
	mu.Lock()
	m := map[string]func(){"k": noop}
	alias := m
	maps.Copy(alias, map[string]func(){"k": emit})
	m["k"]()
	mu.Unlock()
}

func StructFieldAliasesSlice() {
	mu.Lock()
	callbacks := []func(){noop}
	s := Holder{cbs: callbacks}
	s.cbs[0] = emit
	callbacks[0]()
	mu.Unlock()
}

func SubsliceAliasesStructField() {
	mu.Lock()
	s := Holder{cbs: []func(){noop}}
	sub := s.cbs[:]
	copy(sub, []func(){emit})
	s.cbs[0]()
	mu.Unlock()
}

func StructValueCopySharesSliceField() {
	mu.Lock()
	s := Holder{cbs: []func(){noop}}
	t := s
	t.cbs[0] = emit
	s.cbs[0]()
	mu.Unlock()
}

func StructPtrAliasWrite() {
	mu.Lock()
	s := Holder{cb: noop}
	p := &s
	p.cb = emit
	s.cb()
	mu.Unlock()
}

func StructPtrAliasReverseWrite() {
	mu.Lock()
	s := Holder{cb: noop}
	p := &s
	q := p
	s.cb = emit
	q.cb()
	mu.Unlock()
}

func PkgSliceAliasWrite() {
	mu.Lock()
	alias := pkgNoopSlice
	alias[0] = emit
	pkgNoopSlice[0]()
	mu.Unlock()
}

func PkgSliceReverseAliasWrite() {
	mu.Lock()
	alias := pkgNoopSlice
	pkgNoopSlice[0] = emit
	alias[0]()
	mu.Unlock()
}

func OrderAliasWrite() {
	callbacks := []func(){noop}
	sub := callbacks[:]
	copy(sub, []func(){emit})
	callbacks[0]()
	authorize()
}

func RequireAliasWrite() {
	callbacks := []func(){noop}
	alias := callbacks
	alias[0] = authorize
	callbacks[0]()
}

func SafeReassignedAlias() {
	mu.Lock()
	callbacks := []func(){noop}
	alias := callbacks
	alias = []func(){noop}
	alias[0] = emit
	callbacks[0]()
	mu.Unlock()
}

func SafeClonedSlice() {
	mu.Lock()
	callbacks := []func(){noop}
	cloned := slices.Clone(callbacks)
	cloned[0] = emit
	callbacks[0]()
	mu.Unlock()
}

func SafeClonedMap() {
	mu.Lock()
	m := map[string]func(){"k": noop}
	cloned := maps.Clone(m)
	cloned["k"] = emit
	m["k"]()
	mu.Unlock()
}

func SafeStructValueCopyScalarField() {
	mu.Lock()
	s := Holder{cb: noop}
	t := s
	t.cb = emit
	s.cb()
	mu.Unlock()
}

func SafeDistinctSliceLiteralsWithSharedFn() {
	mu.Lock()
	fn := noop
	s1 := []func(){fn}
	s2 := []func(){fn}
	s1[0] = emit
	s2[0]()
	mu.Unlock()
}
`,
	}
	assertCheckDSLExprCases(t, files, []checkDSLExprCase{
		{"no_call_under_lock(mu -> emit) func=Start", true},
		{"no_call_under_lock(mu -> emit) func=SubsliceCopyAlias", true},
		{"no_call_under_lock(mu -> emit) func=ReverseAliasWrite", true},
		{"no_call_under_lock(mu -> emit) func=TransitiveSubsliceAlias", true},
		{"no_call_under_lock(mu -> emit) func=SiblingAliases", true},
		{"no_call_under_lock(mu -> emit) func=BranchAlias", true},
		{"no_call_under_lock(mu -> emit) func=MapAliasWrite", true},
		{"no_call_under_lock(mu -> emit) func=MapAliasCopy", true},
		{"no_call_under_lock(mu -> emit) func=StructFieldAliasesSlice", true},
		{"no_call_under_lock(mu -> emit) func=SubsliceAliasesStructField", true},
		{"no_call_under_lock(mu -> emit) func=StructValueCopySharesSliceField", true},
		{"no_call_under_lock(mu -> emit) func=StructPtrAliasWrite", true},
		{"no_call_under_lock(mu -> emit) func=StructPtrAliasReverseWrite", true},
		{"no_call_under_lock(mu -> emit) func=PkgSliceAliasWrite", true},
		{"no_call_under_lock(mu -> emit) func=PkgSliceReverseAliasWrite", true},
		{"call_order(authorize < emit) func=OrderAliasWrite", true},
		{"require_call(authorize) func=RequireAliasWrite", false},
		{"no_call_under_lock(mu -> emit) func=SafeReassignedAlias", false},
		{"no_call_under_lock(mu -> emit) func=SafeClonedSlice", false},
		{"no_call_under_lock(mu -> emit) func=SafeClonedMap", false},
		{"no_call_under_lock(mu -> emit) func=SafeStructValueCopyScalarField", false},
		{"no_call_under_lock(mu -> emit) func=SafeDistinctSliceLiteralsWithSharedFn", false},
	})
}

func TestCheckDSLHelperMutatedCollectionArgs(t *testing.T) {
	files := map[string]string{
		"pkg/a/a.go": `package a

import "sync"

var mu sync.Mutex

func emit()      {}
func authorize() {}
func noop()      {}

type Holder struct {
	cb  func()
	cbs []func()
}

func (h *Holder) Set() {
	h.cb = emit
}

func (h Holder) FillSlice() {
	h.cbs[0] = emit
}

func (h Holder) TrySetValue() {
	h.cb = emit
}

func fill(xs []func()) {
	xs[0] = emit
}

func fillCopy(xs []func()) {
	copy(xs, []func(){emit})
}

func fillOuter(xs []func()) {
	fill(xs)
}

func fillMaybe(xs []func(), cond bool) {
	if cond {
		xs[0] = emit
		return
	}
}

func fillMap(m map[string]func()) {
	m["k"] = emit
}

func setCB(h *Holder) {
	h.cb = emit
}

func fillHolders(hs []Holder) {
	hs[0].cb = emit
}

func fillAuth(xs []func()) {
	xs[0] = authorize
}

func fillNoop(xs []func()) {
	xs[0] = noop
}

func rebindLocal(xs []func()) {
	xs = []func(){emit}
	xs[0] = emit
	_ = xs
}

func Start() {
	mu.Lock()
	callbacks := []func(){noop}
	fill(callbacks)
	callbacks[0]()
	mu.Unlock()
}

func HelperCopy() {
	mu.Lock()
	callbacks := []func(){noop}
	fillCopy(callbacks)
	callbacks[0]()
	mu.Unlock()
}

func HelperAliasedSubslice() {
	mu.Lock()
	callbacks := []func(){noop}
	alias := callbacks
	fill(alias[:])
	callbacks[0]()
	mu.Unlock()
}

func HelperMemoizedSecondSlice() {
	mu.Lock()
	a := []func(){noop}
	b := []func(){noop}
	fill(a)
	fill(b)
	b[0]()
	mu.Unlock()
}

func HelperChained() {
	mu.Lock()
	callbacks := []func(){noop}
	fillOuter(callbacks)
	callbacks[0]()
	mu.Unlock()
}

func HelperEarlyReturn(cond bool) {
	mu.Lock()
	callbacks := []func(){noop}
	fillMaybe(callbacks, cond)
	callbacks[0]()
	mu.Unlock()
}

func HelperMapArg() {
	mu.Lock()
	m := map[string]func(){"k": noop}
	fillMap(m)
	m["k"]()
	mu.Unlock()
}

func HelperStructPtrArg() {
	mu.Lock()
	s := Holder{cb: noop}
	setCB(&s)
	s.cb()
	mu.Unlock()
}

func HelperStructPtrVarArg() {
	mu.Lock()
	s := Holder{cb: noop}
	p := &s
	setCB(p)
	s.cb()
	mu.Unlock()
}

func HelperPtrReceiverMethod() {
	mu.Lock()
	s := Holder{cb: noop}
	s.Set()
	s.cb()
	mu.Unlock()
}

func HelperPtrMethodExpr() {
	mu.Lock()
	s := Holder{cb: noop}
	(*Holder).Set(&s)
	s.cb()
	mu.Unlock()
}

func HelperValueReceiverSliceField() {
	mu.Lock()
	s := Holder{cbs: []func(){noop}}
	s.FillSlice()
	s.cbs[0]()
	mu.Unlock()
}

func HelperSliceOfHolders() {
	mu.Lock()
	hs := []Holder{{cb: noop}}
	fillHolders(hs)
	hs[0].cb()
	mu.Unlock()
}

func ClosureParamMutation() {
	mu.Lock()
	callbacks := []func(){noop}
	fn := func(xs []func()) { xs[0] = emit }
	fn(callbacks)
	callbacks[0]()
	mu.Unlock()
}

func OrderHelperFill() {
	callbacks := []func(){noop}
	fill(callbacks)
	callbacks[0]()
	authorize()
}

func RequireHelperFill() {
	callbacks := []func(){noop}
	fillAuth(callbacks)
	callbacks[0]()
}

func SafeRebindLocal() {
	mu.Lock()
	callbacks := []func(){noop}
	rebindLocal(callbacks)
	callbacks[0]()
	mu.Unlock()
}

func SafeValueReceiverScalarField() {
	mu.Lock()
	s := Holder{cb: noop}
	s.TrySetValue()
	s.cb()
	mu.Unlock()
}

func SafeFillNoop() {
	mu.Lock()
	callbacks := []func(){noop}
	fillNoop(callbacks)
	callbacks[0]()
	mu.Unlock()
}
`,
	}
	assertCheckDSLExprCases(t, files, []checkDSLExprCase{
		{"no_call_under_lock(mu -> emit) func=Start", true},
		{"no_call_under_lock(mu -> emit) func=HelperCopy", true},
		{"no_call_under_lock(mu -> emit) func=HelperAliasedSubslice", true},
		{"no_call_under_lock(mu -> emit) func=HelperMemoizedSecondSlice", true},
		{"no_call_under_lock(mu -> emit) func=HelperChained", true},
		{"no_call_under_lock(mu -> emit) func=HelperEarlyReturn", true},
		{"no_call_under_lock(mu -> emit) func=HelperMapArg", true},
		{"no_call_under_lock(mu -> emit) func=HelperStructPtrArg", true},
		{"no_call_under_lock(mu -> emit) func=HelperStructPtrVarArg", true},
		{"no_call_under_lock(mu -> emit) func=HelperPtrReceiverMethod", true},
		{"no_call_under_lock(mu -> emit) func=HelperPtrMethodExpr", true},
		{"no_call_under_lock(mu -> emit) func=HelperValueReceiverSliceField", true},
		{"no_call_under_lock(mu -> emit) func=HelperSliceOfHolders", true},
		{"no_call_under_lock(mu -> emit) func=ClosureParamMutation", true},
		{"call_order(authorize < emit) func=OrderHelperFill", true},
		{"require_call(authorize) func=RequireHelperFill", false},
		{"no_call_under_lock(mu -> emit) func=SafeRebindLocal", false},
		{"no_call_under_lock(mu -> emit) func=SafeValueReceiverScalarField", false},
		{"no_call_under_lock(mu -> emit) func=SafeFillNoop", false},
	})
}

func TestCheckDSLPtrDerefAssignments(t *testing.T) {
	files := map[string]string{
		"pkg/a/a.go": `package a

import "sync"

var mu sync.Mutex

func emit()      {}
func authorize() {}
func noop()      {}

type Holder struct {
	cb func()
}

var pkgCB = noop

func setFn(fp *func()) {
	*fp = emit
}

func appendViaPtr(sp *[]func()) {
	*sp = append(*sp, emit)
}

func Start() {
	mu.Lock()
	cb := noop
	p := &cb
	*p = emit
	cb()
	mu.Unlock()
}

func DerefCallAfterDerefWrite() {
	mu.Lock()
	cb := noop
	p := &cb
	*p = emit
	(*p)()
	mu.Unlock()
}

func DerefCallAfterPointeeWrite() {
	mu.Lock()
	cb := noop
	p := &cb
	cb = emit
	(*p)()
	mu.Unlock()
}

func TransitivePtrDeref() {
	mu.Lock()
	cb := noop
	p := &cb
	q := p
	*q = emit
	cb()
	mu.Unlock()
}

func StructFieldPtrDeref() {
	mu.Lock()
	s := Holder{cb: noop}
	p := &s.cb
	*p = emit
	s.cb()
	mu.Unlock()
}

func WholeStructPtrDeref() {
	mu.Lock()
	s := Holder{cb: noop}
	p := &s
	*p = Holder{cb: emit}
	s.cb()
	mu.Unlock()
}

func SliceElemPtrDeref() {
	mu.Lock()
	cbs := []func(){noop}
	p := &cbs[0]
	*p = emit
	cbs[0]()
	mu.Unlock()
}

func HelperFnPtrDeref() {
	mu.Lock()
	cb := noop
	setFn(&cb)
	cb()
	mu.Unlock()
}

func HelperSlicePtrAppend() {
	mu.Lock()
	cbs := []func(){noop}
	appendViaPtr(&cbs)
	cbs[0]()
	mu.Unlock()
}

func PkgVarPtrDeref() {
	mu.Lock()
	p := &pkgCB
	*p = emit
	pkgCB()
	mu.Unlock()
}

func OrderPtrDeref() {
	cb := noop
	p := &cb
	*p = emit
	cb()
	authorize()
}

func RequirePtrDeref() {
	cb := noop
	p := &cb
	*p = authorize
	cb()
}

func SafeRetargetedPtr() {
	mu.Lock()
	cb := noop
	other := noop
	p := &cb
	p = &other
	*p = emit
	cb()
	mu.Unlock()
}
`,
	}
	assertCheckDSLExprCases(t, files, []checkDSLExprCase{
		{"no_call_under_lock(mu -> emit) func=Start", true},
		{"no_call_under_lock(mu -> emit) func=DerefCallAfterDerefWrite", true},
		{"no_call_under_lock(mu -> emit) func=DerefCallAfterPointeeWrite", true},
		{"no_call_under_lock(mu -> emit) func=TransitivePtrDeref", true},
		{"no_call_under_lock(mu -> emit) func=StructFieldPtrDeref", true},
		{"no_call_under_lock(mu -> emit) func=WholeStructPtrDeref", true},
		{"no_call_under_lock(mu -> emit) func=SliceElemPtrDeref", true},
		{"no_call_under_lock(mu -> emit) func=HelperFnPtrDeref", true},
		{"no_call_under_lock(mu -> emit) func=HelperSlicePtrAppend", true},
		{"no_call_under_lock(mu -> emit) func=PkgVarPtrDeref", true},
		{"call_order(authorize < emit) func=OrderPtrDeref", true},
		{"require_call(authorize) func=RequirePtrDeref", false},
		{"no_call_under_lock(mu -> emit) func=SafeRetargetedPtr", false},
	})
}

func TestCheckDSLHelperPkgVarMutations(t *testing.T) {
	files := map[string]string{
		"pkg/a/a.go": `package a

import "sync"

var mu sync.Mutex

func emit()      {}
func authorize() {}
func noop()      {}

type Holder struct {
	cb func()
}

var (
	callbacks    = []func(){noop}
	globalCB     = noop
	globalEmit   = emit
	globalHolder = Holder{cb: noop}
	pkgFill      = func() { callbacks[0] = emit }
)

func fill() {
	callbacks[0] = emit
}

func fillCopy() {
	copy(callbacks, []func(){emit})
}

func fillOuter() {
	fill()
}

func callGlobalSlice() {
	callbacks[0]()
}

func setGlobal() {
	globalCB = emit
}

func setGlobalField() {
	globalHolder.cb = emit
}

func fillAuth() {
	callbacks[0] = authorize
}

func resetGlobal() {
	globalEmit = noop
}

func Start() {
	mu.Lock()
	fill()
	callbacks[0]()
	mu.Unlock()
}

func HelperPkgCopy() {
	mu.Lock()
	fillCopy()
	callbacks[0]()
	mu.Unlock()
}

func HelperPkgChained() {
	mu.Lock()
	fillOuter()
	callbacks[0]()
	mu.Unlock()
}

func HelperPkgCrossHelperRead() {
	mu.Lock()
	fill()
	callGlobalSlice()
	mu.Unlock()
}

func HelperPkgScalarVar() {
	mu.Lock()
	setGlobal()
	globalCB()
	mu.Unlock()
}

func HelperPkgStructField() {
	mu.Lock()
	setGlobalField()
	globalHolder.cb()
	mu.Unlock()
}

func HelperPkgLocalAlias() {
	mu.Lock()
	alias := callbacks
	fill()
	alias[0]()
	mu.Unlock()
}

func PkgClosureMutatesPkgVar() {
	mu.Lock()
	pkgFill()
	callbacks[0]()
	mu.Unlock()
}

func OrderHelperPkgVar() {
	fill()
	callbacks[0]()
	authorize()
}

func RequireHelperPkgVar() {
	fillAuth()
	callbacks[0]()
}

func SafeShadowedLocal() {
	callbacks := []func(){noop}
	mu.Lock()
	fill()
	callbacks[0]()
	mu.Unlock()
}

func SafeResetGlobal() {
	mu.Lock()
	resetGlobal()
	globalEmit()
	mu.Unlock()
}
`,
	}
	assertCheckDSLExprCases(t, files, []checkDSLExprCase{
		{"no_call_under_lock(mu -> emit) func=Start", true},
		{"no_call_under_lock(mu -> emit) func=HelperPkgCopy", true},
		{"no_call_under_lock(mu -> emit) func=HelperPkgChained", true},
		{"no_call_under_lock(mu -> emit) func=HelperPkgCrossHelperRead", true},
		{"no_call_under_lock(mu -> emit) func=HelperPkgScalarVar", true},
		{"no_call_under_lock(mu -> emit) func=HelperPkgStructField", true},
		{"no_call_under_lock(mu -> emit) func=HelperPkgLocalAlias", true},
		{"no_call_under_lock(mu -> emit) func=PkgClosureMutatesPkgVar", true},
		{"call_order(authorize < emit) func=OrderHelperPkgVar", true},
		{"require_call(authorize) func=RequireHelperPkgVar", false},
		{"no_call_under_lock(mu -> emit) func=SafeShadowedLocal", false},
		{"no_call_under_lock(mu -> emit) func=SafeResetGlobal", false},
	})
}

func TestCheckDSLFuncValuesSelectLoopsAndShadowedHeaders(t *testing.T) {
	const head = "package a\nimport (\n\t\"crypto/subtle\"\n\t\"net\"\n\t\"os\"\n)\nfunc compare() bool { return subtle.ConstantTimeCompare(nil, nil) == 1 }\nfunc noop() bool { return true }\nfunc issueToken() {}\n"
	const lit, eq = "func() bool { return subtle.ConstantTimeCompare(nil, nil) == 1 }", "func() int { return subtle.ConstantTimeEq(1, 1) }"
	const anywhere, verify = "require_call(subtle.ConstantTimeEq)", "require_call(subtle.ConstantTimeCompare) func=Verify"
	const order, start = "call_order(issueToken < net.Listen) func=Start", "\nfunc Start() { mint(); _, _ = net.Listen(\"tcp\", \":0\") }"
	const forbid, dead = "forbid_call(os.OpenFile) func=Run", "\t\tif false {\n\t\t\t_, _ = os.OpenFile(\"x\", 0, 0)\n\t\t}\n\t}\n}"
	sel := func(pre, clauses string) string {
		return "func Verify(ch chan bool) bool {\n\tf := " + pre + "\n\tselect {\n" + clauses + "\n\t}\n\treturn f()\n}"
	}
	for _, tc := range []struct {
		name, expr, body string
		want             int
	}{
		{"initializer calls it", anywhere, "var one = subtle.ConstantTimeEq(1, 1)", 0},
		{"literal nobody calls", anywhere, "var check = " + eq, 1},
		{"discarded literal", anywhere, "var _ = " + eq, 1},
		{"local literal left unused", anywhere, "var ready = func() bool {\n\tunused := " + eq + "\n\t_ = unused\n\treturn true\n}()", 1},
		{"local literal discarded", anywhere, "var ready = func() bool {\n\t_ = " + eq + "\n\treturn true\n}()", 1},
		{"local literal called", anywhere, "var ready = func() bool {\n\tused := " + eq + "\n\treturn used() == 1\n}()", 0},
		{"local literal called by alias", anywhere, "var ready = func() bool {\n\tinner := " + eq + "\n\trun := inner\n\treturn run() == 1\n}()", 0},
		{"local alias left unused", anywhere, "var ready = func() bool {\n\tinner := " + eq + "\n\trun := inner\n\t_ = run\n\treturn true\n}()", 1},
		{"var holds a literal", verify, "var check = " + lit + "\nfunc Verify() bool { return check() }", 0},
		{"var holds an empty literal", verify, "var check = func() bool { return true }\nfunc Verify() bool { return check() }", 1},
		{"var holds a helper", verify, "var check = compare\nfunc Verify() bool { return check() }", 0},
		{"var holds another helper", verify, "var check = noop\nfunc Verify() bool { return check() }", 1},
		{"var holds the import", verify, "var check = subtle.ConstantTimeCompare\nfunc Verify() bool { return check(nil, nil) == 1 }", 0},
		{"vars hold each other", verify, "var check = check2\nvar check2 = check\nfunc Verify() bool { return check() }", 1},
		{"ordered literal", order, "var mint = func() { issueToken() }" + start, 0},
		{"ordered empty literal", order, "var mint = func() {}" + start, 1},
		{"ordered helper", order, "var mint = issueToken" + start, 0},
		{"ordered other helper", order, "var mint = noop" + start, 1},
		{"ordered vars hold each other", order, "var mint = mint2\nvar mint2 = mint" + start, 1},
		{"select clause calls it", verify, sel("noop", "\tcase <-ch:\n\t\treturn compare()\n\tdefault:"), 0},
		{"select never calls it", verify, sel("noop", "\tcase <-ch:\n\t\treturn noop()\n\tdefault:"), 1},
		{"select sends its result", verify, sel("noop", "\tcase ch <- compare():\n\tdefault:"), 0},
		{"select clause binds it", verify, sel("noop", "\tcase <-ch:\n\t\tf = compare\n\tdefault:"), 0},
		{"select clause binds it and returns", verify, sel("noop", "\tcase <-ch:\n\t\tf = compare\n\t\treturn true\n\tdefault:"), 1},
		{"select clause shadows it", verify, sel("noop", "\tcase <-ch:\n\t\tf := compare\n\t\t_ = f\n\tdefault:"), 1},
		{"every select clause rebinds it", verify, sel("compare", "\tcase <-ch:\n\t\tf = noop\n\tdefault:\n\t\tf = noop"), 1},
		{"type switch clause calls it", verify, "func Verify(v any) bool {\n\tswitch v.(type) {\n\tcase int:\n\t\treturn compare()\n\t}\n\treturn true\n}", 0},
		{"labeled loop calls it", verify, "func Verify() bool {\nout:\n\tfor {\n\t\tcompare()\n\t\tbreak out\n\t}\n\treturn true\n}", 0},
		{"goroutine calls it", verify, "func Verify() bool {\n\tgo compare()\n\treturn true\n}", 0},
		{"loop init calls it", verify, "func Verify() bool {\n\tfor ok := compare(); ok; ok = noop() {\n\t}\n\treturn true\n}", 0},
		{"loop condition calls it", verify, "func Verify() bool {\n\tfor compare() {\n\t}\n\treturn true\n}", 0},
		{"loop post statement calls it", verify, "func Verify() bool {\n\tfor i := 0; i < 1; compare() {\n\t}\n\treturn true\n}", 0},
		{"loop never calls it", verify, "func Verify() bool {\n\tfor ok := noop(); ok; ok = noop() {\n\t}\n\treturn true\n}", 1},
		{"local type takes the helper's name", verify, "func Verify() bool {\n\ttype compare bool\n\treturn bool(compare(true))\n}", 1},
		{"dead branch in a switch", forbid, "func Run(v any) {\n\tswitch x := 1; x {\n\tdefault:\n" + dead, 0},
		{"switch init shadows false", forbid, "func Run(v any) {\n\tswitch false := true; {\n\tdefault:\n" + dead, 1},
		{"dead branch in a type switch", forbid, "func Run(v any) {\n\tswitch x := v; x.(type) {\n\tdefault:\n" + dead, 0},
		{"type switch init shadows false", forbid, "func Run(v any) {\n\tswitch false := true; v.(type) {\n\tdefault:\n" + dead, 1},
		{"type switch binding shadows false", forbid, "func Run(v any) {\n\tswitch false := v.(type) {\n\tcase bool:\n" + dead, 1},
	} {
		if got := evalSpecOnMap(t, map[string]string{"pkg/a/a.go": head + tc.body + "\n"}, tc.expr, []string{"pkg/a/"}); len(got) != tc.want {
			t.Errorf("%s: %d violations %v, want %d", tc.name, len(got), got, tc.want)
		}
	}
}

func TestParseCheckSpecNamesTheMistake(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"forbid_call(os.Open", "unbalanced parentheses"},
		{"forbid_call(,)", "requires at least one target"},
		{"lock_order(a b < c)", `invalid left target "a b"`},
		{"call_order(< b)", `requires non-empty operands around "<"`},
		{"call_order(a < b c)", `invalid right target "b c"`},
		{"symbol_pin(var: a.b)", `invalid symbol name "a.b"`},
		{`forbid_pattern("a"b)`, "unterminated quote"},
		{`forbid_pattern("")`, "requires a non-empty regular expression"},
		{"file_parity(a.md == )", "requires two file paths"},
		{"file_parity(a.md == b.md) in pkg/", "does not accept in, func=, or exclude="},
		{"forbid_call(os.Open) in", "'in' requires at least one path"},
		{"forbid_call(os.Open) exclude=,", "exclude= requires at least one path"},
	} {
		_, err := ParseCheckSpec(tc.raw)
		wantErrText(t, tc.raw, err, tc.want)
	}
}
