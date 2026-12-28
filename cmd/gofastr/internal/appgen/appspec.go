package appgen

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/astbase"
	"github.com/DonaldMurillo/gofastr/internal/dsnredact"
)

// ExpandAppSpecSeed returns bp with Count generated rows appended to each
// seed entity that declares a Count, and Authored set to the number of
// rows the author wrote. It leaves the caller's slices unchanged.
func ExpandAppSpecSeed(bp appspec.AppSpec) appspec.AppSpec {
	entityMap := make(map[string]framework.EntityDeclaration, len(bp.Entities))
	for _, d := range bp.Entities {
		entityMap[d.Name] = d
	}
	bp.Seed = slices.Clone(bp.Seed)
	for i := range bp.Seed {
		s := &bp.Seed[i]
		if s.Count <= 0 {
			continue
		}
		decl, ok := entityMap[s.Entity]
		if !ok {
			continue
		}
		s.Authored = len(s.Rows)
		s.Rows = append(slices.Clip(s.Rows), appspec.AppSpecGenerateSeedRows(decl, s.Count, s.Weights)...)
	}
	return bp
}

func RenderAppSpecFiles(bp appspec.AppSpec) ([]GeneratedFile, error) {
	return renderAppSpec(bp, 0, 0, true)
}

func renderAppSpecFilesWithOrder(bp appspec.AppSpec, entityOrderOffset, screenOrderOffset int) ([]GeneratedFile, error) {
	return renderAppSpec(bp, entityOrderOffset, screenOrderOffset, true)
}

// RenderAppSpecCode renders the app's files without fetching webfonts.
func RenderAppSpecCode(bp appspec.AppSpec) ([]GeneratedFile, error) {
	return renderAppSpec(bp, 0, 0, false)
}

func renderAppSpec(bp appspec.AppSpec, entityOrderOffset, screenOrderOffset int, fonts bool) ([]GeneratedFile, error) {
	driver, err := bp.App.DatabaseDriver()
	if err != nil {
		return nil, fmt.Errorf("app spec %w", err)
	}
	bp.App.DBDriver = driver
	bp = appspec.AppSpecSynthesizeCRUDScreens(bp)
	bp = ExpandAppSpecSeed(bp)
	files := renderAppSpecModuleFiles(bp)
	entityFiles, err := renderAppSpecEntityFiles(bp, entityOrderOffset)
	if err != nil {
		return nil, err
	}
	files = append(files, entityFiles...)
	coreFiles, err := renderAppSpecCoreFiles(bp, screenOrderOffset)
	if err != nil {
		return nil, err
	}
	files = append(files, coreFiles...)
	viewFiles, err := renderAppSpecViewStubs(bp)
	if err != nil {
		return nil, err
	}
	files = append(files, viewFiles...)
	files = append(files, renderAppSpecSupportFiles(bp, fonts)...)
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	if err := assertAppSpecGoParses(files); err != nil {
		return nil, err
	}
	return files, nil
}

func renderAppSpecModuleFiles(bp appspec.AppSpec) []GeneratedFile {
	if bp.App.Module == "" {
		return nil
	}
	return []GeneratedFile{
		{Name: "main.go", Content: RenderAppSpecMain(bp)},
		{Name: "i18n.go", Content: appSpecI18nGo},
		{Name: "i18n_test.go", Content: appSpecI18nTestGo},
		{Name: "locales/README.md", Content: strings.Replace(appSpecLocalesReadme, "{{pick}}", appSpecLocalesPick(bp), 1)},
	}
}

func renderAppSpecEntityFiles(bp appspec.AppSpec, entityOrderOffset int) ([]GeneratedFile, error) {
	if len(bp.Entities) == 0 {
		if len(bp.Endpoints) > 0 {
			return nil, fmt.Errorf("app spec: endpoints hang under entities, and the app spec declares none")
		}
		if bp.App.Module != "" {
			return []GeneratedFile{{Name: "entities/register.go", Content: RenderRegisterSeam()}}, nil
		}
		return nil, nil
	}
	decls := make([]framework.EntityDeclaration, len(bp.Entities))
	copy(decls, bp.Entities)
	for i := range decls {
		decls[i].Endpoints = nil
	}
	entityFiles, err := renderGeneratedProjectWithOrder(decls, entityOrderOffset)
	if err != nil {
		return nil, err
	}
	endpointFiles, client, err := renderAppSpecEndpoints(bp, decls, entityFiles)
	if err != nil {
		return nil, err
	}
	files := make([]GeneratedFile, 0, len(entityFiles)+len(endpointFiles))
	for _, file := range entityFiles {
		if client != "" && filepath.ToSlash(file.Name) == "client/client.go" {
			file.Content = client
		}
		files = append(files, GeneratedFile{Name: path.Join("entities", filepath.ToSlash(file.Name)), Content: file.Content})
	}
	return append(files, endpointFiles...), nil
}

func appSpecEmitsApp(bp appspec.AppSpec) bool {
	return bp.App.Name != "" || bp.App.Module != "" || bp.App.DBDriver != "" || bp.App.DBURL != "" ||
		bp.App.StaticDir != "" || bp.App.OutputDir != "" || appspec.AppSpecHasTheme(bp.App) ||
		len(bp.Screens) > 0 || len(bp.Middleware) > 0 || len(bp.Plugins) > 0
}

func renderAppSpecCoreFiles(bp appspec.AppSpec, screenOrderOffset int) ([]GeneratedFile, error) {
	emitsApp := appSpecEmitsApp(bp)
	files := appSpecScreenFiles(bp, screenOrderOffset)
	if len(bp.Screens) == 0 && emitsApp {
		files = append(files, GeneratedFile{Name: "screens_register.go", Content: appSpecScreensRegisterGo})
	}
	if bp.App.Admin.Enabled {
		files = append(files, GeneratedFile{Name: "admin_register.go", Content: appSpecAdminRegisterGo})
	}
	if len(bp.Middleware) > 0 || len(bp.Plugins) > 0 || len(bp.Helpers) > 0 || len(bp.Seed) > 0 || len(bp.Hooks) > 0 {
		files = append(files, GeneratedFile{Name: "stubs.go", Content: RenderAppSpecStubs(bp)})
	}
	if emitsApp {
		files = append(files, GeneratedFile{Name: "app.go", Content: RenderAppSpecApp(bp)})
	}
	chromeFiles, err := renderAppSpecMarketingChrome(bp)
	if err != nil {
		return nil, err
	}
	files = append(files, chromeFiles...)
	if emitsApp {
		files = append(files, GeneratedFile{Name: "extensions.go", Content: appSpecExtensionsGo})
	}
	return files, nil
}

func renderAppSpecMarketingChrome(bp appspec.AppSpec) ([]GeneratedFile, error) {
	if !appSpecHasMarketing(bp) {
		return nil, nil
	}
	if bp.App.Module == "" {
		return nil, fmt.Errorf("marketing screens need a Go module (set app.module, or generate inside a go.mod): the generated header/footer live in subpackages the app imports by module path")
	}
	var files []GeneratedFile
	chromeImport := appSpecImportBase(bp)
	for _, pkg := range []string{"siteheader", "sitefooter"} {
		chrome, _, _, cerr := copyCanonicalPackage(pkg, chromeImport+"/"+pkg)
		if cerr != nil {
			return nil, cerr
		}
		for _, f := range chrome {
			files = append(files, GeneratedFile{Name: pkg + "/" + f.Name, Content: f.Content})
		}
	}
	return files, nil
}

func renderAppSpecViewStubs(bp appspec.AppSpec) ([]GeneratedFile, error) {
	stub, err := renderViewStubs()
	if err != nil {
		return nil, err
	}
	files := []GeneratedFile{stub}
	views := appSpecFuncViews(bp)
	for _, decl := range bp.Entities {
		if !entityHasFuncViews(decl.Name, views) {
			continue
		}
		registration, err := renderEntityViewStubs(decl.Name, views)
		if err != nil {
			return nil, err
		}
		files = append(files, registration)
	}
	return files, nil
}

func entityHasFuncViews(entity string, views [][2]string) bool {
	for _, view := range views {
		if view[0] == entity {
			return true
		}
	}
	return false
}

func renderAppSpecSupportFiles(bp appspec.AppSpec, fonts bool) []GeneratedFile {
	var files []GeneratedFile
	if appSpecNeedsAuthHooks(bp) {
		files = append(files, GeneratedFile{Name: "auth_hooks.go", Content: appSpecAuthHooksGo(bp)})
	}
	if bp.App.Module != "" && len(bp.Screens) > 0 {
		files = append(files, GeneratedFile{Name: "e2e_test.go", Content: renderAppSpecE2ETest(bp)})
		files = append(files, GeneratedFile{Name: "axe_test.go", Content: renderAppSpecAxeTest(bp)})
	}
	if env := RenderAppSpecEnv(bp); env != "" {
		files = append(files, GeneratedFile{Name: ".env", Content: env, Mode: 0o600})
	}
	files = append(files, GeneratedFile{Name: ".gitignore", Content: appSpecGitignore})
	if fonts {
		fontFiles, _ := appSpecFontAssets(bp)
		files = append(files, fontFiles...)
	}
	return append(files, appSpecPWAIconAssets(bp)...)
}

func assertAppSpecGoParses(files []GeneratedFile) error {
	parsed := make([]parsedGoFile, 0, len(files))
	for _, file := range files {
		if !strings.HasSuffix(file.Name, ".go") {
			continue
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, file.Name, file.Content, parser.SkipObjectResolution)
		if err != nil {
			return fmt.Errorf("app spec: generated %s does not parse (%w): an app spec value escaped the Go literal it was emitted into. Please report this with the app spec that produced it", file.Name, err)
		}
		parsed = append(parsed, parsedGoFile{name: file.Name, file: f})
	}
	return assertAppSpecDeclsUnique(parsed)
}

type parsedGoFile struct {
	name string
	file *ast.File
}

type declSite struct{ file, what string }

func assertAppSpecDeclsUnique(files []parsedGoFile) error {
	type pkgKey struct{ dir, name string }
	decls := map[pkgKey]map[string]declSite{}
	imports := map[pkgKey]map[string]string{}
	var order []pkgKey
	for _, pf := range files {
		key := pkgKey{dir: path.Dir(filepath.ToSlash(pf.name)), name: pf.file.Name.Name}
		if decls[key] == nil {
			decls[key], imports[key] = map[string]declSite{}, map[string]string{}
			order = append(order, key)
		}
		recordFileImports(pf, imports[key])
		if err := claimFileDecls(pf, decls[key]); err != nil {
			return err
		}
	}
	for _, key := range order {
		for _, name := range slices.Sorted(maps.Keys(imports[key])) {
			if d, dup := decls[key][name]; dup {
				return fmt.Errorf("app spec: generated %s declares %s %s, which %s imports as a package name; rename the app spec item that produces it", d.file, d.what, name, imports[key][name])
			}
		}
	}
	return nil
}

func recordFileImports(pf parsedGoFile, dst map[string]string) {
	for _, imp := range pf.file.Imports {
		if name := goImportName(imp); name != "" && dst[name] == "" {
			dst[name] = pf.name
		}
	}
}

func claimFileDecls(pf parsedGoFile, dst map[string]declSite) error {
	for _, d := range pf.file.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			name, what := d.Name.Name, "func"
			if d.Recv != nil && len(d.Recv.List) > 0 {
				name, what = astbase.RecvBaseNameGeneric(d)+"."+name, "method"
			}
			if err := claimDeclName(dst, pf.name, name, what); err != nil {
				return err
			}
		case *ast.GenDecl:
			if err := claimGenDecl(dst, pf.name, d); err != nil {
				return err
			}
		}
	}
	return nil
}

func claimDeclName(dst map[string]declSite, file, name, what string) error {
	if name == "_" || (name == "init" && what == "func") {
		return nil
	}
	if prev, dup := dst[name]; dup {
		return fmt.Errorf("app spec: generated %s declares %s %s, which %s already declares as a %s: two app spec names (entities, fields, enum values, move keys, endpoint handlers, hooks, screens or stubs) meet in one identifier; rename the app spec item that produces one of them", file, what, name, prev.file, prev.what)
	}
	dst[name] = declSite{file: file, what: what}
	return nil
}

func claimGenDecl(dst map[string]declSite, file string, d *ast.GenDecl) error {
	what := "var"
	if d.Tok == token.CONST {
		what = "const"
	}
	for _, spec := range d.Specs {
		switch spec := spec.(type) {
		case *ast.TypeSpec:
			if err := claimDeclName(dst, file, spec.Name.Name, "type"); err != nil {
				return err
			}
		case *ast.ValueSpec:
			if err := claimValueNames(dst, file, spec.Names, what); err != nil {
				return err
			}
		}
	}
	return nil
}

func claimValueNames(dst map[string]declSite, file string, names []*ast.Ident, what string) error {
	for _, n := range names {
		if err := claimDeclName(dst, file, n.Name, what); err != nil {
			return err
		}
	}
	return nil
}

func goImportName(imp *ast.ImportSpec) string {
	if imp.Name != nil {
		if imp.Name.Name == "_" || imp.Name.Name == "." {
			return ""
		}
		return imp.Name.Name
	}
	p, err := strconv.Unquote(imp.Path.Value)
	if err != nil {
		return ""
	}
	elems := strings.Split(p, "/")
	last := elems[len(elems)-1]
	if len(elems) > 1 && len(last) > 1 && last[0] == 'v' && strings.Trim(last[1:], "0123456789") == "" {
		last = elems[len(elems)-2]
	}
	return last
}

const appSpecGitignore = `# Generated by gofastr.
.env
.env.local
# Local build artifacts (axe-coverage manifest, dev state). Regenerated
# by go test / the gofastr CLI; never ship or commit them.
.gofastr/
# gofastr build output.
bin/
# gofastr build --target writes its files here. wrangler.jsonc is yours to keep.
dist/browser/
dist/cloudflare/*
!dist/cloudflare/wrangler.jsonc
# The default SQLite database and the WAL/SHM files beside it.
*.db
*.db-shm
*.db-wal
`

// RenderAppSpecEnv returns the generated .env, which holds every app spec
// value that must not be a committed Go literal, or "" when there is none.
func RenderAppSpecEnv(bp appspec.AppSpec) string {
	var b strings.Builder
	writeSecret := func(key, value string) {
		if isSelfEnvRef(key, value) {
			b.WriteString("# " + key + " must be supplied by the environment;\n" +
				"# the app spec carries a ${" + key + "} reference, not a value.\n" +
				"# " + key + "=\n")
			return
		}
		b.WriteString(key + "=" + envQuote(value) + "\n")
	}
	if bp.App.Auth.Enabled && bp.App.Auth.JWTSecret != "" {
		writeSecret("JWT_SECRET", bp.App.Auth.JWTSecret)
	}
	if dsnredact.HasSecret(bp.App.DBURL) {
		writeSecret("DATABASE_URL", bp.App.DBURL)
	}
	if bp.App.Auth.Enabled && bp.App.Admin.SeedEmail != "" && bp.App.Admin.SeedPassword != "" {
		writeSecret("ADMIN_SEED_PASSWORD", bp.App.Admin.SeedPassword) // not-a-secret: renders the app spec's value into the generated (gitignored) .env
	}
	if b.Len() == 0 {
		return ""
	}
	return "# Generated by gofastr from your app spec. Keep out of source\n" +
		"# control (the generated .gitignore already excludes it).\n" +
		"# Regenerating with --force rewrites this file from the app spec.\n" +
		b.String()
}

func isSelfEnvRef(key, value string) bool {
	return strings.TrimSpace(value) == "${"+key+"}"
}

func envQuote(v string) string {
	if v == "" || (v == strings.TrimSpace(v) && v[0] != '"' && v[0] != '\'' && !strings.ContainsAny(v, "\n\r")) {
		return v
	}
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(v); i++ {
		switch c := v[i]; c {
		case '\\', '"', '$':
			b.WriteByte('\\')
			b.WriteByte(c)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func redactDSN(dsn string) string {
	return dsnredact.Redact(dsn)
}

const appSpecI18nGo = `package main

import (
	"embed"
	"fmt"
	"os"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
)

// localeFS holds the app's translations: one locales/<tag>.json per
// language (es.json, pt-br.json), keyed like the phrases the screens
// declare. English is the phrases themselves and needs no file.
//
//go:embed locales
var localeFS embed.FS

// pseudoLocale is the tag GOFASTR_PSEUDO_LOCALE=1 adds: every phrase
// accented and lengthened, for finding layouts that cannot take longer
// words. A browser asking for en-XA gets it, or /en-xa/ under
// app.locale_prefixes (the catalog stores tags lowercase).
const pseudoLocale = "en-XA"

// translatorOption returns the option that installs the app's
// translator, or the error that the locale files could not be read.
func translatorOption() (framework.AppOption, error) {
	c, err := i18n.LoadJSONCatalog(localeFS, "locales")
	if err != nil {
		return nil, fmt.Errorf("locales: %w", err)
	}
	if os.Getenv("GOFASTR_PSEUDO_LOCALE") == "1" {
		i18nui.AddPseudo(c, pseudoLocale)
	}
	return framework.WithI18n(i18n.NewTranslator(c, "en")), nil
}
`

const appSpecI18nTestGo = `package main

import (
	"io/fs"
	"path"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/i18n"
)

// Each locales/<tag>.json names only phrases the app and the framework
// define, and keeps every {{placeholder}} of a phrase's English. Entity
// keys name the app's data rather than a defined phrase, so the check
// leaves them alone. Pass i18n.Require("<app>.") to also fail on a
// phrase a locale does not translate yet.
func TestCatalogsMatchPhrases(t *testing.T) {
	c, err := i18n.LoadJSONCatalog(localeFS, "locales")
	if err != nil {
		t.Fatal(err)
	}
	names, err := fs.Glob(localeFS, "locales/*.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		tag := strings.TrimSuffix(path.Base(name), ".json")
		for _, is := range i18n.CheckCatalog(c, tag, i18n.Skip("entity.")) {
			t.Errorf("%s: %s: %s (English %q, translation %q)", tag, is.Key, is.Problem, is.English, is.Text)
		}
	}
}
`

const appSpecLocalesReadme = `# Translations

Add one JSON file per language, named by its tag: ` + "`es.json`" + `,
` + "`pt-br.json`" + `. Each key is a phrase key. The screens declare theirs at
the top of each screen file (` + "`i18n.Define(\"<key>\", \"<English>\")`" + `).
` + "`i18n.Phrases()`" + ` returns every key the app knows with its English,
the framework's own words (form buttons, table headers, the admin)
included. Dots nest:

` + "```json" + `
{
  "shop": {"screens": {"home": {"welcome": "Bienvenido"}}},
  "entity": {"orders": {"name": "Pedidos"}}
}
` + "```" + `

A key with no translation renders its English. {{pick}}
`

func appSpecLocalesPick(bp appspec.AppSpec) string {
	if bp.App.LocalePrefixes {
		return "Each language lives under its own\n" +
			"path: `/es/` serves es.json, and English keeps the plain paths. Run\n" +
			"with `GOFASTR_PSEUDO_LOCALE=1` and open `/en-xa/` to see every phrase\n" +
			"accented and lengthened."
	}
	return "The browser's\n" +
		"Accept-Language picks the locale. Run with `GOFASTR_PSEUDO_LOCALE=1` and\n" +
		"ask for `en-XA` to see every phrase accented and lengthened."
}

const appSpecExtensionsGo = `package main

import "github.com/DonaldMurillo/gofastr/framework/entityui"

// appExtensions holds the entityui extensions this app adds beside its
// screens. Everything starts empty: a view whose filter depends on the
// caller, a field kind, a record tab or an action each lands here, keyed
// by entity. See 'gofastr docs app-spec' ("Extending the screens") and
// the framework/entityui package doc for each extension point.
//
//	var appExtensions = entityui.Extensions{
//		Entities: map[string]entityui.Extension{
//			"invoices": {
//				Views: map[string]entityui.ViewFunc{
//					"overdue": {Filter: overdueFilter},
//				},
//			},
//		},
//	}
var appExtensions = entityui.Extensions{}
`

func appSpecImportBase(bp appspec.AppSpec) string {
	outputDir := strings.TrimSuffix(strings.TrimPrefix(filepath.ToSlash(bp.App.OutputDir), "./"), "/")
	imp := strings.TrimSuffix(bp.App.Module, "/")
	if outputDir != "" && outputDir != "." {
		imp += "/" + outputDir
	}
	return imp
}
