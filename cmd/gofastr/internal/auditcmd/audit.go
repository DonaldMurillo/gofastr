package auditcmd

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/internal/sourcewalk"
)

// AuditFinding is one candidate call site of a tracked global registration API.
type AuditFinding struct {
	Pkg  string // Package label derived from the selected root
	Kind string // "style.Contribute", "render.RegisterComponent", …
	File string // relative path from the audited root
	Line int
}

var trackedKinds = []struct {
	ImportPath  string
	PackageName string // the import alias most callers use
	FuncName    string
	Kind        string // label shown in the report
}{
	{"github.com/DonaldMurillo/gofastr/core-ui/style", "style", "Contribute", "style.Contribute"},
	{"github.com/DonaldMurillo/gofastr/core-ui/registry", "registry", "RegisterStyle", "registry.RegisterStyle"},
	{"github.com/DonaldMurillo/gofastr/core/render", "render", "RegisterComponent", "render.RegisterComponent"},
	{"github.com/DonaldMurillo/gofastr/core/render", "render", "RegisterLayout", "render.RegisterLayout"},
	{"github.com/DonaldMurillo/gofastr/core/render", "render", "RegisterFunc", "render.RegisterFunc"},
}

// auditDeps walks non-test .go files under root, skipping vendor,
// node_modules, dist, bin, build, tmp, and hidden/underscore descendants.
func auditDeps(root string) ([]AuditFinding, error) {
	modulePath := contracts.ReadModulePath(root)
	var findings []AuditFinding

	err := sourcewalk.Walk(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		parsed, err := parseFile(path, source)
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		pkgPath := contracts.ImportPathFor(modulePath, root, filepath.Dir(path))
		findings = append(findings, scanFile(parsed, pkgPath, filepath.ToSlash(rel))...)
		return nil
	})
	if err != nil {
		return nil, err
	}

	sortAuditFindings(findings)
	return findings, nil
}

func sortAuditFindings(findings []AuditFinding) {
	sort.Slice(findings, func(i, j int) bool {
		if findings[i].Pkg != findings[j].Pkg {
			return findings[i].Pkg < findings[j].Pkg
		}
		if findings[i].Kind != findings[j].Kind {
			return findings[i].Kind < findings[j].Kind
		}
		if findings[i].File != findings[j].File {
			return findings[i].File < findings[j].File
		}
		return findings[i].Line < findings[j].Line
	})
}

type parsedFile struct {
	fset *token.FileSet
	f    *ast.File
}

func parseFile(path string, source []byte) (*parsedFile, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, source, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	return &parsedFile{fset: fset, f: f}, nil
}

func scanFile(pf *parsedFile, pkg, rel string) []AuditFinding {
	want := make(map[[2]string]string)
	for _, imp := range pf.f.Imports {
		ipath, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		for _, tk := range trackedKinds {
			if ipath != tk.ImportPath {
				continue
			}
			alias := tk.PackageName
			if imp.Name != nil {
				alias = imp.Name.Name
			}
			if alias == "_" {
				continue
			}
			want[[2]string{alias, tk.FuncName}] = tk.Kind
		}
	}
	if len(want) == 0 {
		return nil
	}

	var out []AuditFinding
	ast.Inspect(pf.f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		var key [2]string
		switch fn := call.Fun.(type) {
		case *ast.SelectorExpr:
			ident, ok := fn.X.(*ast.Ident)
			if !ok {
				return true
			}
			key = [2]string{ident.Name, fn.Sel.Name}
		case *ast.Ident:
			key = [2]string{".", fn.Name}
		default:
			return true
		}
		kind, ok := want[key]
		if !ok {
			return true
		}
		pos := pf.fset.Position(call.Pos())
		out = append(out, AuditFinding{
			Pkg:  pkg,
			Kind: kind,
			File: rel,
			Line: pos.Line,
		})
		return true
	})
	return out
}

func formatAuditReport(findings []AuditFinding) string {
	if len(findings) == 0 {
		return "No candidate global registration call sites found.\n"
	}

	var b strings.Builder
	b.WriteString("Candidate global registration call sites\n\n")

	type group map[string][]AuditFinding
	byPkg := make(map[string]group)
	for _, f := range findings {
		if byPkg[f.Pkg] == nil {
			byPkg[f.Pkg] = make(group)
		}
		byPkg[f.Pkg][f.Kind] = append(byPkg[f.Pkg][f.Kind], f)
	}

	pkgs := make([]string, 0, len(byPkg))
	for p := range byPkg {
		pkgs = append(pkgs, p)
	}
	sort.Strings(pkgs)

	for _, p := range pkgs {
		fmt.Fprintf(&b, "%s\n", p)
		kinds := byPkg[p]
		kindNames := make([]string, 0, len(kinds))
		for k := range kinds {
			kindNames = append(kindNames, k)
		}
		sort.Strings(kindNames)
		for _, k := range kindNames {
			entries := kinds[k]
			fmt.Fprintf(&b, "  %s ×%d\n", k, len(entries))
			for _, e := range entries {
				fmt.Fprintf(&b, "    %s:%d\n", e.File, e.Line)
			}
		}
		b.WriteString("\n")
	}
	return b.String()
}

// JSONMode reports whether an `audit` invocation owns stdout as JSON.
func JSONMode(args []string) bool {
	if len(args) == 0 || !cli.HasFlagBeforeTerminator(args, "--json") {
		return false
	}
	switch args[0] {
	case "ui", "seo":
		return true
	case "code":
		return len(args) < 2 || args[1] != "hook"
	case "taste":
		return len(args) >= 2 && (args[1] == "profile" || args[1] == "train")
	default:
		return false
	}
}

// RunAudit implements `gofastr audit deps`, `gofastr audit a11y`, `gofastr audit ui`, and `gofastr audit model`.
func RunAudit(args []string) {
	if wantsAuditHelp(args) {
		printAuditUsage()
		cli.OsExit(0)
	}
	if len(args) == 0 {
		printAuditUsage()
		cli.OsExit(2)
	}
	switch args[0] {
	case "deps":
		runAuditDeps(args[1:])
	case "seo":
		runAuditSEO(args[1:])
	case "a11y":
		runAuditA11y(args[1:])
	case "ui":
		runAuditUI(args[1:])
	case "code":
		runAuditCode(args[1:])
	case "taste":
		runAuditTaste(args[1:])
	case "model":
		runAuditModel(args[1:])
	default:
		cli.Fprintf(os.Stderr, "Unknown audit subcommand: %s\n", args[0])
		cli.OsExit(2)
	}
}

func wantsAuditHelp(args []string) bool {
	if len(args) == 0 {
		return false
	}
	if args[0] != "deps" && args[0] != "--help" && args[0] != "-h" {
		return false
	}
	for _, a := range args {
		if a == "--help" || a == "-h" {
			return true
		}
	}
	return false
}

func printAuditUsage() {
	fmt.Println("Usage: gofastr audit <subcommand>")
	fmt.Println()
	fmt.Println("Subcommands:")
	fmt.Println("  deps    Find candidate global registration calls in a source tree")
	fmt.Println("  seo     Audit public pages and Core Web Vitals with --url")
	fmt.Println("  a11y    Accessibility audit: static lint of core-ui/html usage, or a full")
	fmt.Println("          axe-core scan of a running app with --url (see `gofastr audit a11y --help`)")
	fmt.Println("  ui      3-tier UI/UX layout & interaction audit (horizontal overflow, feedback")
	fmt.Println("          layout shifts, sidebar scroll-out, visual hierarchy, taste, local S1 + optional BYO-LLM)")
	fmt.Println("  code    3-tier recipe nudges & app hygiene audit (optional best practices, promote/demote")
	fmt.Println("          between audit and verify, canonical recipes, Local S1 + optional BYO-LLM)")
	fmt.Println("  taste   Inspect Taste Profiles, record pairwise UI preferences, and train local weights")
	fmt.Println("  model   Manage the optional local pure-Go GGUF S1 model (`status`, `install`, `verify`)")
	fmt.Println()
	fmt.Println("`gofastr verify` covers the source rules and the static half of a11y, with a")
	fmt.Println("reason and a fix attached to every finding, a config file, and per-line")
	fmt.Println("suppression. `audit` remains for what verify does not do: runtime browser")
	fmt.Println("audits (`ui`, `a11y --url`), optional recipe/hygiene nudges (`code`), and the registration report (`deps`).")
}

func runAuditDeps(args []string) {
	root := "."
	if len(args) > 0 {
		root = args[0]
	}
	findings, err := auditDeps(root)
	if err != nil {
		cli.Fprintf(os.Stderr, "audit deps: %v\n", err)
		cli.OsExit(1)
	}
	cli.Print(formatAuditReport(findings))
	_, entries, err := project.UnmountedSettings(root)
	if err != nil {
		cli.Fprintf(os.Stderr, "audit deps: %v\n", err)
		cli.OsExit(1)
	}
	if len(entries) == 0 {
		return
	}
	fmt.Println()
	fmt.Println("Unmounted gofastr packages (copies this app owns; framework fixes no longer reach them):")
	for _, e := range entries {
		cli.Printf("  %s\n", project.DescribeUnmounted(e))
	}
}

func mkdirAll(path string) error { return os.MkdirAll(path, 0o755) }

func writeFile(p string, b []byte) error { return os.WriteFile(p, b, 0o644) }
