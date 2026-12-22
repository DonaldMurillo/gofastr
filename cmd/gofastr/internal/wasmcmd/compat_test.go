package wasmcmd

import (
	"errors"
	"go/types"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/internal/testinputs"
	"github.com/DonaldMurillo/gofastr/internal/wasmhost/wasmtest"
	"golang.org/x/tools/go/packages"
)

const mainFile = `package main

import (
	"fmt"
	"net/http"

	"example.com/app/cee"
	"example.com/app/copied"
	"example.com/app/dialer"
	"example.com/app/dot"
	"example.com/app/field"
	"example.com/app/generic"
	"example.com/app/literal"
	"example.com/app/mail"
	"example.com/app/server"
	"example.com/app/shell"
	"example.com/app/signature"
	"example.com/app/tagged"
	"example.com/app/unused"
	"example.com/app/value"
)

func main() {
	fmt.Println(mail.Send(), shell.New().Go(), cee.Name(), tagged.Name(), unused.Fine())
	fmt.Println(value.Run("ls"), dialer.Dial(), server.Run(), copied.Run(), dot.Run(), literal.Run(), (&generic.Pool[int]{}).Dial())
	fmt.Println(field.Run(), signature.Run(nil))
	fmt.Println(http.ListenAndServe(":1", nil))
}
`

// project writes files and their go.mod to a new directory and moves the test
// into it.
func project(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	files["go.mod"] = "module example.com/app\n\ngo 1.27\n"
	for name, body := range files {
		clitest.WriteFileAll(t, dir+"/"+name, body)
	}
	t.Chdir(dir)
	return dir
}

func TestEveryPackageThatCannotWorkIsNamed(t *testing.T) {
	project(t, map[string]string{
		"main.go":       mainFile,
		"mail/mail.go":  "package mail\n\nimport \"net/smtp\"\n\nfunc Send() error { return smtp.SendMail(\"a:25\", nil, \"a\", nil, nil) }\n",
		"cee/cee.go":    "package cee\n\nfunc Name() string { return \"go\" }\n",
		"cee/native.go": "package cee\n\nimport \"C\"\n\nfunc Fast() int { return 1 }\n",

		"tagged/tagged.go":   "package tagged\n\nfunc Name() string { return \"go\" }\n",
		"tagged/tag.go":      "//go:build fast\n\npackage tagged\n\nimport \"C\"\n",
		"value/value.go":     "package value\n\nimport \"os/exec\"\n\nvar command = exec.Command\n\nfunc Run(name string) error { return command(name).Err }\n",
		"dialer/dialer.go":   "package dialer\n\nimport \"net\"\n\nvar d = &net.Dialer{}\n\nfunc Dial() any { return d }\n",
		"field/field.go":     "package field\n\nimport (\n\t\"context\"\n\t\"net\"\n)\n\ntype T struct {\n\td net.Dialer\n\tl net.ListenConfig\n}\n\nfunc Run() any {\n\tvar t T\n\tt.d.DialContext(context.Background(), \"tcp\", \"db:1\")\n\tl, _ := t.l.Listen(context.Background(), \"tcp\", \":0\")\n\treturn l\n}\n",
		"signature/s.go":     "package signature\n\nimport \"net\"\n\nfunc Run(d *net.Dialer) bool {\n\tnone := func(r *net.Resolver) bool { return r == nil }\n\treturn d == nil && none(nil)\n}\n",
		"server/server.go":   "package server\n\nimport \"net/http\"\n\nfunc Run() error { return (&http.Server{}).ListenAndServe() }\n",
		"copied/copied.go":   "package copied\n\nimport \"os/exec\"\n\nfunc Run() error {\n\tcmd := exec.Command(\"ls\")\n\tcmd.Dir = \"/\"\n\treturn cmd.Err\n}\n",
		"generic/generic.go": "package generic\n\nimport \"net\"\n\ntype Pool[T any] struct{ open []net.Conn }\n\nfunc (p *Pool[T]) Dial() error {\n\tfor range 3 {\n\t\tc, err := net.Dial(\"tcp\", \"db:1\")\n\t\tif err != nil {\n\t\t\treturn err\n\t\t}\n\t\tp.open = append(p.open, c)\n\t}\n\treturn nil\n}\n",
		"dot/dot.go":         "package dot\n\nimport . \"os/exec\"\n\nfunc Run() error { return Command(\"ls\").Err }\n",
		"literal/literal.go": "package literal\n\nimport \"os/exec\"\n\nfunc Run() error { return (&exec.Cmd{Path: \"ls\"}).Run() }\n",
		"shell/shell.go": `package shell

import run "os/exec"

type T struct{ n int }

func New() *T { return &T{} }

func (t *T) Go() error {
	t.n++
	later := func() error { return run.Command("ls").Run() }
	if t.n > 5 {
		return nil
	}
	return later()
}
`,
		"unused/unused.go": `package unused

import "os/exec"

var never = exec.Command

func Fine() int { return 1 }

func Short() error { return never("ls").Run() }

func Never(a int) error {
	a++
	if a > 3 {
		return nil
	}
	return exec.Command("ls").Run()
}
`,
	})
	c, err := Compile(t.Context(), Options{Pkg: ".", Target: "browser"})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range c.Findings {
		if f.Fix == "" || f.Fatal {
			t.Errorf("%s: fix %q, fatal %v", f.Package, f.Fix, f.Fatal)
		}
		problem, _, _ := strings.Cut(f.Problem, " ")
		got = append(got, strings.TrimPrefix(f.Package, "example.com/")+" "+problem+" "+strings.Join(f.Where, ", "))
	}
	want := []string{
		"app runs main: http.ListenAndServe",
		"app/cee is ",
		"app/copied starts Run: exec.Command",
		"app/dialer opens var d: net.Dialer",
		"app/dot starts Run: exec.Command",
		"app/field opens Run: net.Dialer, Run: net.ListenConfig",
		"app/generic opens (*Pool).Dial: net.Dial",
		"app/literal starts Run: exec.Cmd.Run",
		"app/mail opens Send: smtp.SendMail",
		"app/server runs Run: http.Server.ListenAndServe",
		"app/shell starts (*T).Go: exec.Command, (*T).Go: exec.Cmd.Run",
		"app/value starts var command: exec.Command",
	}
	if !slices.Equal(got, want) {
		t.Errorf("findings\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if text := c.Findings[10].String(); !strings.Contains(text, "imported by example.com/app\n") {
		t.Errorf("a finding does not say who imports the package:\n%s", text)
	}
}

// TestEachKindOfCallIsNamed builds testdata/app, which is in this module to
// reach the framework's own packages.
//
//gofastr:test-reads cmd/gofastr/internal/wasmcmd/testdata/app/
func TestEachKindOfCallIsNamed(t *testing.T) {
	const app = "./testdata/app"
	testinputs.Command(t, app, wasmtest.Target...)
	c, err := Compile(t.Context(), Options{Pkg: app, Target: "browser"})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, f := range c.Findings {
		if strings.HasPrefix(f.Package, "github.com/lib/pq") {
			f.Problem = f.Package
		}
		got[f.Problem] = f.Where
	}
	want := map[string][]string{
		usesSocket.problem:  {"var dialer: net.Dialer", "listen: net.Listen", "resolve: net.ResolveTCPAddr"},
		"github.com/lib/pq": {"defaultDialer.Dial: net.Dialer", "defaultDialer.DialContext: net.Dialer"},
		usesLock.problem:    {"lock: filelock.Lock"},
		usesGuard.problem:   {"guarded: netguard.GuardedTransport"},
		usesPlugin.problem:  {"load: plugin.Open"},
		usesServer.problem:  {"serve: http.Server.Serve", "serveTLS: http.Server.ListenAndServeTLS"},
	}
	if !maps.EqualFunc(got, want, slices.Equal) {
		t.Errorf("findings\n%q\nwant\n%q", got, want)
	}
}

// TestUsesNamesWhatIsThere finds every entry of uses in its package.
func TestUsesNamesWhatIsThere(t *testing.T) {
	loaded, err := packages.Load(&packages.Config{Context: t.Context(), Env: wasmEnv(), Mode: packages.NeedName | packages.NeedTypes | packages.NeedImports},
		slices.Sorted(maps.Keys(uses))...)
	if err != nil || len(loaded) != len(uses) {
		t.Fatalf("loaded %d of %d packages: %v", len(loaded), len(uses), err)
	}
	for _, p := range loaded {
		for entry := range uses[p.PkgPath] {
			name, method, isMethod := strings.Cut(entry, ".")
			obj := p.Types.Scope().Lookup(name)
			if obj != nil && isMethod {
				obj, _, _ = types.LookupFieldOrMethod(types.NewPointer(obj.Type()), true, p.Types, method)
			}
			if pkg, got := declaredName(obj); pkg != p.Types || got != entry {
				t.Errorf("%s has no %s", p.PkgPath, entry)
			}
		}
	}
}

func TestAPackageThatDoesNotCompileStopsTheBuild(t *testing.T) {
	project(t, map[string]string{
		"main.go":           "package main\n\nimport \"example.com/app/store\"\n\nfunc main() { store.Open() }\n",
		"store/store.go":    "package store\n\nimport \"example.com/app/store/lock\"\n\nfunc Open() { lock.Take() }\n",
		"store/lock/a.go":   "package lock\n\nfunc Take() { take() }\n",
		"store/lock/b.go":   "//go:build unix\n\npackage lock\n\nfunc take() {}\n",
		"elsewhere/main.go": "package elsewhere\n",
	})
	_, err := Compile(t.Context(), Options{Pkg: ".", Target: "browser"})
	var broken *Incompatible
	if !errors.As(err, &broken) || len(broken.Findings) != 1 {
		t.Fatalf("Compile: %v", err)
	}
	f := broken.Findings[0]
	want := []string{"example.com/app", "example.com/app/store", "example.com/app/store/lock"}
	if !f.Fatal || f.Package != want[2] || !slices.Equal(f.Chain, want) || !strings.Contains(f.Problem, "undefined: take") {
		t.Errorf("the finding is %+v", f)
	}
}

func TestAKnownPackageGetsItsReplacement(t *testing.T) {
	broken := &goPackage{ImportPath: "modernc.org/libc", Error: &struct{ Err string }{"# modernc.org/libc\n./x.go:1:1: undefined: y"}}
	g := &packageGraph{root: "app", byPath: map[string]*goPackage{
		"app":                {ImportPath: "app", Imports: []string{"modernc.org/sqlite"}},
		"modernc.org/sqlite": {ImportPath: "modernc.org/sqlite", Imports: []string{"modernc.org/libc"}},
		"modernc.org/libc":   broken,
	}}
	found := uncompilable(g)
	if len(found) != 1 || !strings.Contains(found[0].Fix, "gofastr/sqlite/stdlib") || !strings.HasSuffix(found[0].Problem, "./x.go:1:1: undefined: y") {
		t.Errorf("found %+v", found)
	}
}

func TestAKnownFixHoldsForThePackagesBelow(t *testing.T) {
	if fix := fixFor("github.com/jackc/pgx/v5/pgconn", "other"); !strings.Contains(fix, "gofastr/sqlite/stdlib") {
		t.Errorf("the fix for pgconn is %q", fix)
	}
	if fix := fixFor("github.com/jackc/other", "other"); fix != "other" {
		t.Errorf("the fix for a package nobody knows is %q", fix)
	}
}

func TestOnlyTheFrameworkItselfIsLeftOut(t *testing.T) {
	for path, want := range map[string]bool{
		frameworkModule: true, frameworkModule + "/framework/ui": true, frameworkModule + "/core/a2a": true,
		frameworkModule + "/battery/email": false, frameworkModule + "/examples/site": false, frameworkModule + "x/core": false,
	} {
		if got := (&goPackage{ImportPath: path}).isFramework(); got != want {
			t.Errorf("isFramework(%s) = %v", path, got)
		}
	}
}

func TestLinkedSymbolsReadsTheLinkersNames(t *testing.T) {
	linked, rest := linkedSymbols(strings.Join([]string{
		"# example.com/app",
		"main.main -> example.com/a%2eb.Run",
		"main.main -> example.com/x.(*T).Go.func1 <ReflectMethod>",
		"main.main -> example.com/x.Each[go.shape.int].func2.1",
		"main.main -> example.com/x.(*Set[go.shape.map[string][]int]).Add.func1 <UsedInIface>",
		"main.main -> example.com/x.init.0",
		"./main.go:3:1: something wrong",
	}, "\n"))
	for _, name := range []string{"example.com/a%2eb.Run", "example.com/x.(*T).Go", "example.com/x.Each", "example.com/x.(*Set).Add", "example.com/x.init"} {
		if !linked[name] {
			t.Errorf("%s is not linked", name)
		}
	}
	if rest != "./main.go:3:1: something wrong" {
		t.Errorf("the rest of the output is %q", rest)
	}
	if got := symbolPrefix("example.com/a.b"); got != "example.com/a%2eb" {
		t.Errorf("symbolPrefix = %q", got)
	}
}

// TestAnExampleAppHasNoFindings keeps the framework itself free of what a
// WebAssembly build cannot do, in an app with sign-in, live updates and SQLite.
//
//gofastr:test-reads examples/teamwork/
func TestAnExampleAppHasNoFindings(t *testing.T) {
	const app = "../../../../examples/teamwork"
	testinputs.Command(t, app, wasmtest.Target...)
	c, err := Compile(t.Context(), Options{Pkg: app, Target: "cloudflare"})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range c.Findings {
		t.Error(f)
	}
	if _, err := c.files(); err != nil {
		t.Errorf("it does not fit in a Worker: %v", err)
	}
}
