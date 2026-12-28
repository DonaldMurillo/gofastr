package primitives

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestExtraTestPackagesAndManualGates(t *testing.T) {
	prim := validPrimitive + `obligations:
  - kind: extra_tests
    targets:
      - pkg/heavy
    why: Heavy exercises store.
  - kind: run_gen
    command: go generate ./pkg/store
    verified_by: pkg/store.TestOrder
  - kind: manual_gate
    surface: visual_browser
    instruction: Inspect store view in a real browser.
`
	root := fixture(t, prim)
	write(t, root, ConfigFile, projectSettings("strict: false"))
	write(t, root, "pkg/heavy/heavy_test.go", "package heavy\nfunc TestHeavy(t *testing.T) {}\n")
	c, findings, err := Load(root)
	if err != nil || len(findings) != 0 {
		t.Fatal(err, findings)
	}
	t.Cleanup(c.Close)
	if got := c.Lint(); len(got) != 0 {
		t.Fatalf("lint findings: %v", got)
	}
	if pkgs := c.ExtraTestPackages([]string{"pkg/store/store_test.go"}); len(pkgs) != 0 {
		t.Fatalf("test-only change triggered extra_tests: %v", pkgs)
	}
	pkgs := c.ExtraTestPackages([]string{"pkg/store/store.go"})
	if !slices.Equal(pkgs, []string{"pkg/heavy", "pkg/store"}) {
		t.Fatalf("ExtraTestPackages = %v, want [pkg/heavy pkg/store]", pkgs)
	}
	gates := c.ManualGates([]string{"pkg/store/store.go"})
	if len(gates) != 1 || gates[0].Surface != SurfaceVisualBrowser || gates[0].Primitive != "store" {
		t.Fatalf("ManualGates = %+v", gates)
	}
	if gates := c.ManualGates([]string{"pkg/store/store_test.go"}); len(gates) != 0 {
		t.Fatalf("test-only change triggered manual gate: %+v", gates)
	}
}

func TestEvaluateCoChangeTriggers(t *testing.T) {
	prim := validPrimitive + `obligations:
  - kind: co_change
    when: exported_api_changed
    targets: [docs/store.md]
    why: Exported API updates docs.
  - kind: co_change
    when: struct_field_changed
    targets: [pkg/heavy/heavy.go]
    why: Struct fields update heavy mirror.
`
	root := fixture(t, prim)
	c, _, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)

	beforeSrc := `package store
const Version = "v1"
type Box[T any] struct {
	V T
}
type Alias = int
type Row struct {
	ID string
}
func Open() error { return nil }
func helper() int { return 1 }
`
	cases := []struct {
		name     string
		afterSrc string
		changed  []string
		wantWhen []string
	}{
		{
			name:     "internal-body-refactor-no-trigger",
			afterSrc: strings.Replace(beforeSrc, "return 1", "return 2", 1),
			changed:  []string{"pkg/store/store.go"},
		},
		{
			name:     "exported-const-value-triggers-exported-api",
			afterSrc: strings.Replace(beforeSrc, `"v1"`, `"v2"`, 1),
			changed:  []string{"pkg/store/store.go"},
			wantWhen: []string{TriggerExportedAPI},
		},
		{
			name:     "exported-func-sig-triggers-exported-api",
			afterSrc: strings.Replace(beforeSrc, "func Open() error", "func Open(path string) error", 1),
			changed:  []string{"pkg/store/store.go"},
			wantWhen: []string{TriggerExportedAPI},
		},
		{
			name:     "generic-type-param-constraint-change-triggers-exported-api",
			afterSrc: strings.Replace(beforeSrc, "type Box[T any]", "type Box[T comparable]", 1),
			changed:  []string{"pkg/store/store.go"},
			wantWhen: []string{TriggerExportedAPI},
		},
		{
			name:     "type-alias-to-defined-type-triggers-exported-api",
			afterSrc: strings.Replace(beforeSrc, "type Alias = int", "type Alias int", 1),
			changed:  []string{"pkg/store/store.go"},
			wantWhen: []string{TriggerExportedAPI},
		},
		{
			name:     "exported-api-satisfied-by-doc-change",
			afterSrc: strings.Replace(beforeSrc, "func Open() error", "func Open(path string) error", 1),
			changed:  []string{"pkg/store/store.go", "docs/store.md"},
		},
		{
			name:     "struct-field-add-triggers-both-exported-and-struct",
			afterSrc: strings.Replace(beforeSrc, "ID string", "ID string\n\tName string", 1),
			changed:  []string{"pkg/store/store.go"},
			wantWhen: []string{TriggerExportedAPI, TriggerStructField},
		},
		{
			name:     "struct-field-satisfied-when-both-targets-change",
			afterSrc: strings.Replace(beforeSrc, "ID string", "ID string\n\tName string", 1),
			changed:  []string{"pkg/store/store.go", "docs/store.md", "pkg/heavy/heavy.go"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			readBefore := func(string) ([]byte, error) { return []byte(beforeSrc), nil }
			readAfter := func(string) ([]byte, error) { return []byte(tc.afterSrc), nil }
			got := c.EvaluateCoChange(tc.changed, readBefore, readAfter)
			var whens []string
			for _, v := range got {
				whens = append(whens, v.When)
			}
			if !slices.Equal(whens, tc.wantWhen) {
				t.Fatalf("violations when=%v, want %v (full: %+v)", whens, tc.wantWhen, got)
			}
		})
	}
}

func TestDiffRulesDetectsObligationAndWhereEdits(t *testing.T) {
	before := `primitive: store
summary: Keeps rows.
code:
  - pkg/store/
obligations:
  - kind: co_change
    when: exported_api_changed
    targets: [docs/store.md]
invariants:
  - id: judged-only
    rule: Names are kind.
    where: "kindName"
    judge: Is a name unkind?
`
	droppedOblig := strings.Replace(before, "obligations:\n  - kind: co_change\n    when: exported_api_changed\n    targets: [docs/store.md]\n", "", 1)
	edits := DiffRules("primitives/store/primitive.yml", []byte(before), []byte(droppedOblig))
	if !slices.ContainsFunc(edits, func(e RuleEdit) bool { return e.Kind == "obligation" && e.Change == "removed" }) {
		t.Fatalf("expected removed obligation edit, got %+v", edits)
	}

	editedWhere := strings.Replace(before, `where: "kindName"`, `where: "otherName"`, 1)
	edits = DiffRules("primitives/store/primitive.yml", []byte(before), []byte(editedWhere))
	if !slices.ContainsFunc(edits, func(e RuleEdit) bool { return e.Kind == "invariant" && e.Change == "edited" }) {
		t.Fatalf("expected edited invariant on where change, got %+v", edits)
	}

	withoutWhere := strings.Replace(before, "    where: \"kindName\"\n", "", 1)
	edits = DiffRules("primitives/store/primitive.yml", []byte(withoutWhere), []byte(before))
	if !slices.ContainsFunc(edits, func(e RuleEdit) bool { return e.Kind == "invariant" && e.Change == "edited" }) {
		t.Fatalf("expected edited invariant when narrowing judge with a new where selector, got %+v", edits)
	}
}

func TestWhereSelectorKeepsTheQuestionForADeletedFile(t *testing.T) {
	root := t.TempDir()
	write(t, root, NeutralConfigFile, "strict: false\n")
	write(t, root, "go.mod", "module example.test/ob\n")
	write(t, root, "pkg/store/guard.go", "package store\n\nfunc guard() { kindName() }\n")
	write(t, root, "primitives/store/primitive.yml", `primitive: store
summary: Keeps rows.
code:
  - pkg/store/
invariants:
  - id: guard-is-called
    rule: Names are kind.
    where: "kindName"
    judge: Does this change drop the guard?
`)
	c, findings, err := Load(root)
	if err != nil || len(findings) != 0 {
		t.Fatalf("load: err=%v findings=%v", err, findings)
	}
	defer c.Close()
	if got := c.Checks([]string{"pkg/store/guard.go"}); len(got) != 1 || len(got[0].Sites) != 1 {
		t.Fatalf("present file: %+v, want one question with one site", got)
	}
	if err := os.Remove(filepath.Join(root, "pkg/store/guard.go")); err != nil {
		t.Fatal(err)
	}
	got := c.Checks([]string{"pkg/store/guard.go"})
	if len(got) != 1 || !slices.Equal(got[0].Files, []string{"pkg/store/guard.go"}) || len(got[0].Sites) != 0 {
		t.Fatalf("deleted file: %+v, want the question for the file with no site", got)
	}
}

func TestObligationsAdversarialReview(t *testing.T) {
	root := t.TempDir()
	write(t, root, NeutralConfigFile, "strict: false\n")
	write(t, root, "go.mod", "module example.test/ob\n")
	write(t, root, "pkg/a/a.go", "package a\nfunc A() {}\n")
	write(t, root, "pkg/a/sub/sub.go", "package sub\nfunc Sub() {}\n")
	write(t, root, "pkg/testonly/only_test.go", "package testonly\nimport \"testing\"\nfunc TestOnly(t *testing.T) {}\n")
	write(t, root, "src/app.ts", "export const x = 1;\n")
	write(t, root, "docs/a.md", "# A\n")
	write(t, root, "primitives/a/primitive.yml", `primitive: a
summary: Parent A.
code: [pkg/a/]
obligations:
  - kind: extra_tests
    targets: [pkg/testonly]
  - kind: co_change
    when: any_code_changed
    targets: [docs/a.md]
`)
	write(t, root, "primitives/a/sub/primitive.yml", "primitive: a.sub\nsummary: Child.\ncode: [pkg/a/sub/]\n")
	c, findings, err := Load(root)
	if err != nil || len(findings) != 0 {
		t.Fatalf("Load: err=%v findings=%v", err, findings)
	}
	defer c.Close()
	if out := c.Lint(); len(out) != 0 {
		t.Fatalf("test-only extra_tests dir should pass lint: %v", out)
	}
	if v := c.EvaluateCoChange([]string{"pkg/a/sub/sub.go"}, nil, nil); len(v) != 1 || v[0].Primitive != "a" {
		t.Fatalf("ancestor co_change did not fire for child file: %+v", v)
	}

	write(t, root, "primitives/ts/primitive.yml", "primitive: ts\nsummary: TS.\ncode: [src/]\nobligations:\n  - kind: run_gen\n    command: npm run gen\n    verified_by: src/app.ts\n")
	c2, _, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	if got := strings.Join(findingStrings(c2.Lint()), "\n"); !strings.Contains(got, "must name a test file") {
		t.Fatalf("non-test TS verified_by should fail lint, got: %s", got)
	}

	baseAPI := "package p\nimport \"time\"\ntype hidden struct{ Promoted int }\ntype privAlias int\ntype PublicAlias = privAlias\ntype Public struct{ hidden }\nconst privBase = 1\nconst privDerived = privBase + 1\nconst privLen = 8\nconst privUnused = 99\nconst PublicConst = privDerived\ntype PublicBuf [privLen]byte\nconst (\n\tFirst = iota\n\tSecond\n)\nvar Default = 1\nfunc Now() time.Time { return time.Time{} }\n"
	for name, edited := range map[string]string{
		"iota-shift":       strings.Replace(baseAPI, "\tFirst = iota\n", "\tZero = iota\n\tFirst\n", 1),
		"untyped-var":      strings.Replace(baseAPI, "var Default = 1", "var Default = 1.5", 1),
		"embedded-hidden":  strings.Replace(baseAPI, "Promoted int", "Promoted string", 1),
		"alias-underlying": strings.Replace(baseAPI, "type privAlias int", "type privAlias string", 1),
		"private-const":    strings.Replace(baseAPI, "const privBase = 1", `const privBase = "x"`, 1),
		"const-array-len":  strings.Replace(baseAPI, "const privLen = 8", "const privLen = 16", 1),
		"import-swap":      strings.Replace(baseAPI, `import "time"`, `import time "example.org/faketime"`, 1),
	} {
		if exportedAPISignature([]byte(baseAPI)) == exportedAPISignature([]byte(edited)) {
			t.Errorf("exportedAPISignature missed %s change", name)
		}
	}
	unusedEdit := strings.Replace(baseAPI, "const privUnused = 99", "const privUnused = 100", 1)
	if exportedAPISignature([]byte(baseAPI)) != exportedAPISignature([]byte(unusedEdit)) {
		t.Errorf("unreferenced private const edit should not change exportedAPISignature")
	}
}

func TestEvaluateCoChangeCrossFileGoPackageAPI(t *testing.T) {
	root := t.TempDir()
	write(t, root, NeutralConfigFile, "strict: false\n")
	write(t, root, "go.mod", "module example.test/pkgapi\n")
	write(t, root, "docs/store.md", "# Store\n")
	write(t, root, "primitives/store/primitive.yml", `primitive: store
summary: Store package.
code: [pkg/store/]
obligations:
  - kind: co_change
    when: exported_api_changed
    targets: [docs/store.md]
`)
	publicSrc := `package store

type Public = private
type PublicBox struct{ hidden }
type PublicBuf [midLen]byte
var Default = makeDefault()
var _, PublicPair = makePair()
`
	midSrc := `package store

import "time"

const midLen = leafLen

type hidden struct {
	When time.Time
}
`
	privateSrc := `package store

const leafLen = 8
const unusedConst = 1

type private int
type unusedType int

func makeDefault() int { return 1 }
func makePair() (int, int) { return 1, 2 }
`
	write(t, root, "pkg/store/public.go", publicSrc)
	write(t, root, "pkg/store/mid.go", midSrc)
	write(t, root, "pkg/store/private.go", privateSrc)

	c, findings, err := Load(root)
	if err != nil || len(findings) != 0 {
		t.Fatalf("Load: err=%v findings=%v", err, findings)
	}
	defer c.Close()

	base := map[string][]byte{
		"pkg/store/public.go":  []byte(publicSrc),
		"pkg/store/mid.go":     []byte(midSrc),
		"pkg/store/private.go": []byte(privateSrc),
	}
	readMap := func(m map[string][]byte) func(string) ([]byte, error) {
		return func(p string) ([]byte, error) {
			return m[p], nil
		}
	}

	cases := []struct {
		name      string
		file      string
		edit      func(string) string
		wantAlert bool
	}{
		{
			name:      "cross-file-type-alias-underlying-change",
			file:      "pkg/store/private.go",
			edit:      func(s string) string { return strings.Replace(s, "type private int", "type private string", 1) },
			wantAlert: true,
		},
		{
			name: "cross-file-embedded-hidden-import-swap",
			file: "pkg/store/mid.go",
			edit: func(s string) string {
				return strings.Replace(s, `import "time"`, `import time "example.org/faketime"`, 1)
			},
			wantAlert: true,
		},
		{
			name:      "cross-file-transitive-const-array-len",
			file:      "pkg/store/private.go",
			edit:      func(s string) string { return strings.Replace(s, "const leafLen = 8", "const leafLen = 16", 1) },
			wantAlert: true,
		},
		{
			name: "cross-file-var-inferred-from-unexported-func-sig",
			file: "pkg/store/private.go",
			edit: func(s string) string {
				return strings.Replace(s, "func makeDefault() int { return 1 }", `func makeDefault() string { return "x" }`, 1)
			},
			wantAlert: true,
		},
		{
			name: "cross-file-tuple-var-inferred-from-unexported-func-sig",
			file: "pkg/store/private.go",
			edit: func(s string) string {
				return strings.Replace(s, "func makePair() (int, int) { return 1, 2 }", `func makePair() (int, string) { return 1, "two" }`, 1)
			},
			wantAlert: true,
		},
		{
			name: "cross-file-tuple-var-position-swap",
			file: "pkg/store/public.go",
			edit: func(s string) string {
				return strings.Replace(s, "var _, PublicPair = makePair()", "var PublicPair, _ = makePair()", 1)
			},
			wantAlert: true,
		},
		{
			name:      "cross-file-unexported-func-body-only-no-trigger",
			file:      "pkg/store/private.go",
			edit:      func(s string) string { return strings.Replace(s, "return 1, 2", "return 3, 4", 1) },
			wantAlert: false,
		},
		{
			name:      "cross-file-unreferenced-private-decls-no-trigger",
			file:      "pkg/store/private.go",
			edit:      func(s string) string { return strings.Replace(s, "type unusedType int", "type unusedType string", 1) },
			wantAlert: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			after := map[string][]byte{
				"pkg/store/public.go":  base["pkg/store/public.go"],
				"pkg/store/mid.go":     base["pkg/store/mid.go"],
				"pkg/store/private.go": base["pkg/store/private.go"],
			}
			after[tc.file] = []byte(tc.edit(string(base[tc.file])))
			got := c.EvaluateCoChange([]string{tc.file}, readMap(base), readMap(after))
			if tc.wantAlert && len(got) != 1 {
				t.Fatalf("got %d violations, want 1: %+v", len(got), got)
			}
			if !tc.wantAlert && len(got) != 0 {
				t.Fatalf("got unexpected violations: %+v", got)
			}
		})
	}
}

func findingStrings(fs []Finding) []string {
	out := make([]string, len(fs))
	for i, f := range fs {
		out[i] = f.String()
	}
	return out
}

type goAPISigCase struct {
	name       string
	old        string
	new        string
	wantChange bool
}

func assertGoAPISigCases(t *testing.T, baseSrc string, cases []goAPISigCase) {
	t.Helper()
	baseSig := exportedAPISignature([]byte(baseSrc))
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			after := strings.Replace(baseSrc, tc.old, tc.new, 1)
			if after == baseSrc {
				t.Fatalf("substring %q not found", tc.old)
			}
			gotSig := exportedAPISignature([]byte(after))
			if tc.wantChange && gotSig == baseSig {
				t.Fatalf("expected API signature change, remained:\n%s", gotSig)
			}
			if !tc.wantChange && gotSig != baseSig {
				t.Fatalf("expected stable API signature:\nbase=%s\ngot=%s", baseSig, gotSig)
			}
		})
	}
}

func TestGoExportedFuncLitVarBodiesExcluded(t *testing.T) {
	baseSrc := `package api

func bodyHelper(x int) int { return x }

var privImpl = func(x int) int { return bodyHelper(x) }

var Configure = func(x int) int { return x + 1 }
var Alias = privImpl
var PairA, PairB = func() (int, string) { return 1, "a" }()
var Handlers = map[string]func(int) int{"a": func(x int) int { return x + 10 }}
`
	assertGoAPISigCases(t, baseSrc, []goAPISigCase{
		{"exported-funclit-body-only", "return x + 1 }", "return x + 2 }", false},
		{"private-funclit-body-only", "return bodyHelper(x) }", "return bodyHelper(x) + 1 }", false},
		{"helper-called-only-in-funclit-body", "func bodyHelper(x int) int", "func bodyHelper(x int, y int) int", false},
		{"tuple-iife-body-only", `return 1, "a" }()`, `return 2, "b" }()`, false},
		{"composite-funclit-body-only", "return x + 10 }}", "return x + 20 }}", false},
		{"exported-funclit-sig-change", "var Configure = func(x int) int", "var Configure = func(x, y int) int", true},
		{"private-funclit-sig-change", "var privImpl = func(x int) int", "var privImpl = func(x int) string", true},
		{"tuple-iife-sig-change", "func() (int, string)", "func() (int64, string)", true},
		{"composite-funclit-sig-change", `map[string]func(int) int{"a": func(x int) int`, `map[string]func(int) string{"a": func(x int) string`, true},
	})
}

func TestGoPrivateMethodDepsAndNonBasenameImports(t *testing.T) {
	baseSrc := `package api

import (
	"fmt"
	"gopkg.in/yaml.v2"
)

type item int
type maker struct{}
type other struct{}

func newMaker() *maker { return &maker{} }
func (maker) make() int { return 1 }
func (*maker) build() item { return 0 }
func (other) make() int { return 9 }
func (maker) unused() int { return 2 }

var m = newMaker()
var Public = maker{}.make()
var PublicFromVar = m.build()

func Configure(n yaml.Unmarshaler) {
	_ = fmt.Sprint(n)
}
`
	assertGoAPISigCases(t, baseSrc, []goAPISigCase{
		{"private-method-return-change", "func (maker) make() int", "func (maker) make() string", true},
		{"private-method-receiver-change", "func (maker) make() int", "func (*maker) make() int", true},
		{"var-receiver-method-return-change", "func (*maker) build() item", "func (*maker) build() string", true},
		{"var-receiver-method-transitive-type", "type item int", "type item string", true},
		{"gopkg-dot-version-import-swap", `"gopkg.in/yaml.v2"`, `"gopkg.in/yaml.v3"`, true},
		{"private-method-body-only", "func (maker) make() int { return 1 }", "func (maker) make() int { return 2 }", false},
		{"unrelated-receiver-same-method-name", "func (other) make() int", "func (other) make() string", false},
		{"unused-private-method", "func (maker) unused() int", "func (maker) unused() string", false},
		{"unused-body-only-import", `"fmt"`, `"strings"`, false},
	})

	customA := `package api
import "github.com/acme/custom-codec"
func Decode(c codec.Decoder) {}
`
	customB := `package api
import "github.com/acme/custom-codec-v2"
func Decode(c codec.Decoder) {}
`
	if exportedAPISignature([]byte(customA)) == exportedAPISignature([]byte(customB)) {
		t.Fatalf("non-basename custom import path swap missed:\n%s", exportedAPISignature([]byte(customA)))
	}
}

func TestGoExportedAPIPackageName(t *testing.T) {
	oldPkg := []byte("package oldname\n\nfunc Configure(x int) {}\n")
	newPkg := []byte("package newname\n\nfunc Configure(x int) {}\n")
	if exportedAPISignature(oldPkg) == exportedAPISignature(newPkg) {
		t.Fatalf("Go package rename was not detected:\n%s", exportedAPISignature(oldPkg))
	}

	single := exportedPackageAPISignature(map[string][]byte{
		"a.go": oldPkg,
	})
	withHelper := exportedPackageAPISignature(map[string][]byte{
		"a.go":      oldPkg,
		"helper.go": []byte("package oldname\n\nfunc helper() {}\n"),
	})
	if single != withHelper {
		t.Fatalf("adding internal-only file in same package changed API surface:\nsingle=%s\nwithHelper=%s", single, withHelper)
	}
}

func TestGoExportedAPIBuildConstraints(t *testing.T) {
	cases := []struct {
		name       string
		before     map[string][]byte
		after      map[string][]byte
		wantChange bool
	}{
		{
			name:       "go-build-os-swap",
			before:     map[string][]byte{"a.go": []byte("//go:build windows\n\npackage api\nfunc Configure(x int) {}\n")},
			after:      map[string][]byte{"a.go": []byte("//go:build linux\n\npackage api\nfunc Configure(x int) {}\n")},
			wantChange: true,
		},
		{
			name:       "go-build-added",
			before:     map[string][]byte{"a.go": []byte("package api\nfunc Configure(x int) {}\n")},
			after:      map[string][]byte{"a.go": []byte("//go:build linux\n\npackage api\nfunc Configure(x int) {}\n")},
			wantChange: true,
		},
		{
			name:       "go-build-without-blank-line",
			before:     map[string][]byte{"a.go": []byte("//go:build windows\npackage api\nfunc Configure(x int) {}\n")},
			after:      map[string][]byte{"a.go": []byte("//go:build linux\npackage api\nfunc Configure(x int) {}\n")},
			wantChange: true,
		},
		{
			name:       "plus-build-os-swap",
			before:     map[string][]byte{"a.go": []byte("// +build windows\n\npackage api\nfunc Configure(x int) {}\n")},
			after:      map[string][]byte{"a.go": []byte("// +build linux\n\npackage api\nfunc Configure(x int) {}\n")},
			wantChange: true,
		},
		{
			name:       "plus-build-to-equivalent-go-build",
			before:     map[string][]byte{"a.go": []byte("// +build linux\n// +build amd64\n\npackage api\nfunc Configure(x int) {}\n")},
			after:      map[string][]byte{"a.go": []byte("//go:build linux && amd64\n\npackage api\nfunc Configure(x int) {}\n")},
			wantChange: false,
		},
		{
			name:       "go-build-whitespace-only",
			before:     map[string][]byte{"a.go": []byte("//go:build   linux &&  amd64\n\npackage api\nfunc Configure(x int) {}\n")},
			after:      map[string][]byte{"a.go": []byte("//go:build linux && amd64\n\npackage api\nfunc Configure(x int) {}\n")},
			wantChange: false,
		},
		{
			name: "swap-constraints-across-two-exporting-files",
			before: map[string][]byte{
				"a.go": []byte("//go:build windows\n\npackage api\nfunc A() {}\n"),
				"b.go": []byte("//go:build linux\n\npackage api\nfunc B() {}\n"),
			},
			after: map[string][]byte{
				"a.go": []byte("//go:build linux\n\npackage api\nfunc A() {}\n"),
				"b.go": []byte("//go:build windows\n\npackage api\nfunc B() {}\n"),
			},
			wantChange: true,
		},
		{
			name:       "filename-os-suffix-change",
			before:     map[string][]byte{"pkg/api/config_windows.go": []byte("package api\nfunc Configure(x int) {}\n")},
			after:      map[string][]byte{"pkg/api/config_linux.go": []byte("package api\nfunc Configure(x int) {}\n")},
			wantChange: true,
		},
		{
			name:       "filename-arch-suffix-change",
			before:     map[string][]byte{"pkg/api/config_linux_amd64.go": []byte("package api\nfunc Configure(x int) {}\n")},
			after:      map[string][]byte{"pkg/api/config_linux_arm64.go": []byte("package api\nfunc Configure(x int) {}\n")},
			wantChange: true,
		},
		{
			name: "referenced-unexported-type-file-constraint-change",
			before: map[string][]byte{
				"api.go": []byte("package api\ntype Config struct { Inner cfg }\n"),
				"cfg.go": []byte("//go:build windows\n\npackage api\ntype cfg struct { H uintptr }\n"),
			},
			after: map[string][]byte{
				"api.go": []byte("package api\ntype Config struct { Inner cfg }\n"),
				"cfg.go": []byte("//go:build linux\n\npackage api\ntype cfg struct { H uintptr }\n"),
			},
			wantChange: true,
		},
		{
			name: "internal-only-file-constraint-change-ignored",
			before: map[string][]byte{
				"api.go":      []byte("package api\nfunc Configure(x int) {}\n"),
				"internal.go": []byte("//go:build windows\n\npackage api\nfunc helper() {}\n"),
			},
			after: map[string][]byte{
				"api.go":      []byte("package api\nfunc Configure(x int) {}\n"),
				"internal.go": []byte("//go:build linux\n\npackage api\nfunc helper() {}\n"),
			},
			wantChange: false,
		},
		{
			name:       "doc-and-struct-field-comments-ignored",
			before:     map[string][]byte{"a.go": []byte("//go:build linux\n\n// Package api v1.\npackage api\n// Config holds fields.\ntype Config struct {\n\t// X doc.\n\tX int // inline\n}\n")},
			after:      map[string][]byte{"a.go": []byte("//go:build linux\n\n// Package api v2.\npackage api\n// Config holds fields v2.\ntype Config struct {\n\t// X doc changed.\n\tX int // inline changed\n}\n")},
			wantChange: false,
		},
		{
			name:       "unexported-typed-const-and-var-ignored",
			before:     map[string][]byte{"a.go": []byte("package api\nfunc Run() {}\n")},
			after:      map[string][]byte{"a.go": []byte("package api\nfunc Run() {}\ntype mode uint8\nconst ( modeA mode = iota; modeB )\nvar defaultMode mode = modeA\n")},
			wantChange: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := exportedPackageAPISignature(tc.before)
			after := exportedPackageAPISignature(tc.after)
			changed := before != after
			if changed != tc.wantChange {
				t.Fatalf("changed=%v, want %v\nbefore:\n%s\nafter:\n%s", changed, tc.wantChange, before, after)
			}
		})
	}
}

func TestStructFieldsSignatureOrder(t *testing.T) {
	cases := []struct {
		name       string
		before     string
		after      string
		wantChange bool
	}{
		{
			name:       "reordered-fields-change",
			before:     "package p\ntype Options struct { Host string; Port string }\n",
			after:      "package p\ntype Options struct { Port string; Host string }\n",
			wantChange: true,
		},
		{
			name:       "reordered-grouped-field-names-change",
			before:     "package p\ntype Pair struct { Host, Port string }\n",
			after:      "package p\ntype Pair struct { Port, Host string }\n",
			wantChange: true,
		},
		{
			name:       "reordered-unrelated-structs-stable",
			before:     "package p\ntype Alpha struct { X int }\ntype Beta struct { Y string }\n",
			after:      "package p\ntype Beta struct { Y string }\ntype Alpha struct { X int }\n",
			wantChange: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := structFieldsSignature([]byte(tc.before))
			a := structFieldsSignature([]byte(tc.after))
			if (b != a) != tc.wantChange {
				t.Fatalf("changed=%v, want %v\nbefore:\n%s\nafter:\n%s", b != a, tc.wantChange, b, a)
			}
		})
	}
}
