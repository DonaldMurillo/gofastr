package scan

import (
	"fmt"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/ancestor"
	"golang.org/x/tools/go/packages"
)

// packagesLoad is a var so tests can count a scan's loads.
var packagesLoad = packages.Load

const loadMode = packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles |
	packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo |
	packages.NeedImports | packages.NeedModule

func findModuleRoot(dir string) (string, error) {
	moduleRoot, found, err := ancestor.Find(dir, func(dir string) (bool, error) {
		r, err := os.OpenRoot(dir)
		if err != nil {
			return false, fmt.Errorf("open %s: %w", dir, err)
		}
		_, statErr := r.Stat("go.mod")
		r.Close()
		return statErr == nil, nil
	})
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("scan: no go.mod at or above %s", moduleRoot)
	}
	return moduleRoot, nil
}

func loadPackages(root, moduleRoot string) ([]*packages.Package, error) {
	return runLoad(moduleRoot, []string{scanPattern(root, moduleRoot)}, nil, nil)
}

func scanPattern(root, moduleRoot string) string {
	if rel, err := filepath.Rel(moduleRoot, root); err == nil && rel != "." {
		return "./" + filepath.ToSlash(rel) + "/..."
	}
	return "./..."
}

func runLoad(dir string, patterns []string, env, buildFlags []string) ([]*packages.Package, error) {
	cfg := &packages.Config{
		Mode:       loadMode,
		Dir:        dir,
		Tests:      true,
		Env:        append(os.Environ(), env...),
		BuildFlags: buildFlags,
	}
	return packagesLoad(cfg, patterns...)
}

type loadOutcome struct {
	pkgs    []*packages.Package
	dir     string
	pattern string
}

func nestedModuleSkip(name string) bool {
	switch name {
	case "vendor", "testdata", "node_modules":
		return true
	}
	return strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")
}

func (e *engine) loadNestedModules(loads []loadOutcome) []loadOutcome {
	covered := map[string]bool{}
	for _, lo := range loads {
		for _, p := range lo.pkgs {
			if p.Module != nil {
				covered[p.Module.Dir] = true
			}
		}
	}
	fs.WalkDir(e.appFS, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != "." && nestedModuleSkip(d.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if d.Name() != "go.mod" || p == "go.mod" {
			return nil
		}
		rel := path.Dir(p)
		dir := filepath.Join(e.root, filepath.FromSlash(rel))
		e.moduleDirs = append(e.moduleDirs, dir)
		if covered[dir] {
			return nil
		}
		pkgs, err := runLoad(dir, []string{"./..."}, nil, nil)
		if err != nil {
			e.noteUnscanned(path.Join(rel, "go.mod"), "load failed: "+err.Error())
			return nil
		}
		loads = append(loads, loadOutcome{pkgs: pkgs, dir: dir, pattern: "./..."})
		return nil
	})
	return loads
}

func (e *engine) loadConfigurations(loads []loadOutcome) {
	scanned := map[string]bool{}
	for _, lo := range loads {
		for _, p := range lo.pkgs {
			for _, f := range compiledSources(p) {
				scanned[f] = true
			}
		}
	}
	type group struct {
		dir             string
		patterns        []string
		env, buildFlags []string
		goos, goarch    string
		files           []string
	}
	type groupKey struct {
		dir string
		cfg string
	}
	groups := map[groupKey]*group{}
	order := []groupKey{}
	pending := map[string]bool{}
	dirNames := map[string]map[string]bool{}
	for _, lo := range loads {
		for _, p := range lo.pkgs {
			for _, f := range compiledSources(p) {
				d := filepath.Dir(f)
				if dirNames[d] == nil {
					dirNames[d] = map[string]bool{}
				}
				dirNames[d][p.Name] = true
			}
		}
	}
	consider := func(f string, mdir string) {
		rel, ok := e.fileRel(f)
		if !ok {
			return
		}
		src, err := e.appRoot.ReadFile(rel)
		if err != nil {
			e.noteUnscanned(rel, "unreadable: "+err.Error())
			return
		}
		cfg, err := solveFileConfig(src, filepath.Base(f))
		if err != nil {
			e.noteUnscanned(rel, err.Error())
			return
		}
		if slices.Contains(cfg.tags, "ignore") {
			name := packageClause(src)
			if dirNames[filepath.Dir(f)][name] {
				e.noteUnscanned(rel, "excluded from every build by //go:build ignore")
				return
			}
			k := groupKey{dir: mdir, cfg: "run " + filepath.Dir(f) + " " + name}
			g := groups[k]
			if g == nil {
				g = &group{dir: mdir, goos: runtime.GOOS, goarch: runtime.GOARCH}
				groups[k] = g
				order = append(order, k)
			}
			g.patterns = append(g.patterns, f)
			g.files = append(g.files, f)
			return
		}
		k := groupKey{dir: mdir, cfg: cfg.key()}
		g := groups[k]
		if g == nil {
			pattern := "./..."
			if mdir == e.moduleDirs[0] {
				pattern = scanPattern(e.root, mdir)
			}
			g = &group{
				dir: mdir, patterns: []string{pattern},
				env: cfg.env(), buildFlags: cfg.buildFlags(),
				goos: cfg.goos, goarch: cfg.goarch,
			}
			groups[k] = g
			order = append(order, k)
		}
		g.files = append(g.files, f)
	}
	for _, lo := range loads {
		for _, p := range lo.pkgs {
			for _, f := range p.IgnoredFiles {
				if scanned[f] || pending[f] || !strings.HasSuffix(f, ".go") {
					continue
				}
				pending[f] = true
				mdir := lo.dir
				if p.Module != nil {
					mdir = p.Module.Dir
				}
				consider(f, mdir)
			}
		}
	}
	e.walkMissed(func(rel, mdir string) {
		f := filepath.Join(e.root, filepath.FromSlash(rel))
		if scanned[f] || pending[f] {
			return
		}
		pending[f] = true
		consider(f, mdir)
	})
	sort.Slice(order, func(i, j int) bool {
		if order[i].dir != order[j].dir {
			return order[i].dir < order[j].dir
		}
		return order[i].cfg < order[j].cfg
	})
	for _, k := range order {
		g := groups[k]
		pkgs, err := runLoad(g.dir, g.patterns, g.env, g.buildFlags)
		if err != nil {
			for _, f := range g.files {
				rel, _ := e.fileRel(f)
				e.noteUnscanned(rel, fmt.Sprintf("load under GOOS=%s GOARCH=%s failed: %v", g.goos, g.goarch, err))
			}
			continue
		}
		e.collectPkgNames(pkgs)
		want := map[string]bool{}
		for _, f := range g.files {
			want[f] = true
		}
		built := map[string]bool{}
		for _, p := range pkgs {
			report := map[string]bool{}
			for _, f := range compiledSources(p) {
				if want[f] {
					report[f] = true
					built[f] = true
				}
			}
			if len(report) > 0 {
				e.indexPackage(p, report)
			}
		}
		for _, f := range g.files {
			if !built[f] {
				rel, _ := e.fileRel(f)
				e.noteUnscanned(rel, fmt.Sprintf("not compiled under GOOS=%s GOARCH=%s", g.goos, g.goarch))
			}
		}
	}
}

func (e *engine) walkMissed(visit func(rel, mdir string)) {
	nested := map[string]string{}
	for _, dir := range e.moduleDirs[1:] {
		if rel, ok := e.fileRel(dir); ok {
			nested[rel] = dir
		}
	}
	owner := func(slashDir string) string {
		for d := slashDir; d != "."; d = path.Dir(d) {
			if dir, ok := nested[d]; ok {
				return dir
			}
		}
		return e.moduleDirs[0]
	}
	fs.WalkDir(e.appFS, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if p != "." && (nestedModuleSkip(d.Name()) || nested[p] != "") {
				return fs.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".go") ||
			strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
			return nil
		}
		visit(p, owner(path.Dir(p)))
		return nil
	})
}

type buildConfig struct {
	goos, goarch string
	tags         []string
	cgo          bool
}

func (c buildConfig) key() string {
	return fmt.Sprintf("%s/%s/%v/%v", c.goos, c.goarch, c.tags, c.cgo)
}

func (c buildConfig) env() []string {
	cgo := "0"
	if c.cgo {
		cgo = "1"
	}
	return []string{"GOOS=" + c.goos, "GOARCH=" + c.goarch, "CGO_ENABLED=" + cgo}
}

func (c buildConfig) buildFlags() []string {
	if len(c.tags) == 0 {
		return nil
	}
	return []string{"-tags", strings.Join(c.tags, ",")}
}

var knownOS = stringSet("aix", "android", "darwin", "dragonfly", "freebsd", "hurd",
	"illumos", "ios", "js", "linux", "nacl", "netbsd", "openbsd", "plan9",
	"solaris", "wasip1", "windows", "zos")
var knownArch = stringSet("386", "amd64", "amd64p32", "arm", "arm64", "arm64be", "armbe",
	"loong64", "mips", "mips64", "mips64le", "mips64p32", "mips64p32le", "mipsle",
	"ppc", "ppc64", "ppc64le", "riscv", "riscv64", "s390", "s390x", "sparc",
	"sparc64", "wasm")
var unixOS = stringSet("aix", "android", "darwin", "dragonfly", "freebsd", "hurd",
	"illumos", "ios", "linux", "netbsd", "openbsd", "solaris")

var osArches = map[string][]string{
	"aix":       {"ppc64"},
	"android":   {"386", "amd64", "arm", "arm64"},
	"darwin":    {"amd64", "arm64"},
	"dragonfly": {"amd64"},
	"freebsd":   {"386", "amd64", "arm", "arm64"},
	"illumos":   {"amd64"},
	"ios":       {"amd64", "arm64"},
	"js":        {"wasm"},
	"linux":     {"386", "amd64", "arm", "arm64", "loong64", "mips", "mips64", "mips64le", "mipsle", "ppc64", "ppc64le", "riscv64", "s390x"},
	"netbsd":    {"386", "amd64", "arm", "arm64"},
	"openbsd":   {"386", "amd64", "arm", "arm64", "ppc64", "riscv64"},
	"plan9":     {"386", "amd64", "arm"},
	"solaris":   {"amd64"},
	"wasip1":    {"wasm"},
	"windows":   {"386", "amd64", "arm64"},
}

var osList = slices.Sorted(maps.Keys(osArches))

var archHasPair = func() map[string]bool {
	set := map[string]bool{}
	for _, arches := range osArches {
		for _, arch := range arches {
			set[arch] = true
		}
	}
	return set
}()

var archList = slices.Sorted(maps.Keys(archHasPair))

const maxConstraintTags = 8

func solveFileConfig(src []byte, name string) (buildConfig, error) {
	fos, farch := fileOSArch(name)
	expr, hasExpr := fileBuildConstraint(src)
	if importsC(src) {
		expr, hasExpr = andTag(expr, "cgo"), true
	}
	if !hasExpr {
		if fos == "" && farch == "" {
			return buildConfig{goos: runtime.GOOS, goarch: runtime.GOARCH}, nil
		}
		return solveBuildConstraint(nil, fos, farch)
	}
	return solveBuildConstraint(expr, fos, farch)
}

func solveBuildConstraint(expr constraint.Expr, fos, farch string) (buildConfig, error) {
	var osTags, archTags, free []string
	seen := stringSet()
	add := func(tag string) {
		if seen[tag] {
			return
		}
		seen[tag] = true
		switch {
		case osArches[tag] != nil:
			osTags = append(osTags, tag)
		case archHasPair[tag]:
			archTags = append(archTags, tag)
		case tag == "unix" || tag == "cgo" || tag == "gc" ||
			tag == "gccgo" || tag == "boringcrypto":
		default:
			free = append(free, tag)
		}
	}
	if osArches[fos] == nil {
		if fos != "" {
			expr = andTag(expr, fos)
			fos = ""
		}
	} else {
		farch = archFor(fos, farch)
	}
	if farch != "" && !archHasPair[farch] {
		expr = andTag(expr, farch)
		farch = ""
	}
	constraintTags(expr, add)
	sort.Strings(osTags)
	sort.Strings(archTags)
	sort.Strings(free)
	if len(free) > maxConstraintTags {
		return buildConfig{}, fmt.Errorf("constraint names more than %d tags", maxConstraintTags)
	}
	candidates := func(host string, named, known []string) []string {
		out := append([]string{host}, named...)
		out = append(out, known...)
		sort.Strings(out[1+len(named):])
		return dedupSorted(out)
	}
	osNamed := osTags
	if fos != "" && !slices.Contains(osNamed, fos) {
		osNamed = append([]string{fos}, osNamed...)
	}
	osCands := candidates(runtime.GOOS, osNamed, osList)
	archCands := candidates(runtime.GOARCH, archTags, archList)
	for _, cgo := range []bool{false, true} {
		for mask := range 1 << len(free) {
			for _, goos := range osCands {
				if fos != "" && !satisfiesOSSuffix(goos, fos) {
					continue
				}
				for _, goarch := range archCands {
					if farch != "" && goarch != farch {
						continue
					}
					if !slices.Contains(osArches[goos], goarch) {
						continue
					}
					sat := func(tag string) bool {
						switch {
						case tag == goos, tag == goarch:
							return true
						case tag == "unix":
							return unixOS[goos]
						case tag == "cgo":
							return cgo
						case tag == "gc":
							return true
						case tag == "gccgo" || tag == "boringcrypto":
							return false
						case tag == "linux" && goos == "android",
							tag == "darwin" && goos == "ios",
							tag == "solaris" && goos == "illumos":
							return true
						}
						for i, t := range free {
							if t == tag {
								return mask&(1<<i) != 0
							}
						}
						return false
					}
					if expr == nil || expr.Eval(sat) {
						var tags []string
						for i, tag := range free {
							if mask&(1<<i) != 0 {
								tags = append(tags, tag)
							}
						}
						return buildConfig{goos: goos, goarch: goarch, tags: tags, cgo: cgo}, nil
					}
				}
			}
		}
	}
	return buildConfig{}, fmt.Errorf("no satisfiable build configuration")
}

func andTag(expr constraint.Expr, tag string) constraint.Expr {
	t := &constraint.TagExpr{Tag: tag}
	if expr == nil {
		return t
	}
	return &constraint.AndExpr{X: expr, Y: t}
}

func satisfiesOSSuffix(goos, fos string) bool {
	if goos == fos {
		return true
	}
	return (goos == "android" && fos == "linux") ||
		(goos == "illumos" && fos == "solaris") ||
		(goos == "ios" && fos == "darwin")
}

func constraintTags(x constraint.Expr, add func(string)) {
	switch x := x.(type) {
	case *constraint.TagExpr:
		add(x.Tag)
	case *constraint.AndExpr:
		constraintTags(x.X, add)
		constraintTags(x.Y, add)
	case *constraint.OrExpr:
		constraintTags(x.X, add)
		constraintTags(x.Y, add)
	case *constraint.NotExpr:
		constraintTags(x.X, add)
	}
}

func fileOSArch(name string) (goos, goarch string) {
	base := strings.TrimSuffix(name, "_test.go")
	if len(base) == len(name) {
		base = strings.TrimSuffix(name, ".go")
	}
	if base == name {
		return "", ""
	}
	parts := strings.Split(base, "_")
	if n := len(parts); n >= 3 && knownOS[parts[n-2]] && knownArch[parts[n-1]] {
		return parts[n-2], parts[n-1]
	}
	if n := len(parts); n >= 2 && knownArch[parts[n-1]] {
		return "", parts[n-1]
	}
	if n := len(parts); n >= 2 && knownOS[parts[n-1]] {
		return parts[n-1], ""
	}
	return "", ""
}

func archFor(goos, goarch string) string {
	if goarch != "" {
		return goarch
	}
	switch goos {
	case "js", "wasip1":
		return "wasm"
	}
	return ""
}

func fileBuildConstraint(src []byte) (constraint.Expr, bool) {
	var legacy constraint.Expr
	for _, line := range strings.Split(string(src), "\n") {
		if strings.HasPrefix(line, "package ") {
			break
		}
		if !constraint.IsGoBuild(line) && !constraint.IsPlusBuild(line) {
			continue
		}
		expr, err := constraint.Parse(line)
		if err != nil {
			continue
		}
		if constraint.IsGoBuild(line) {
			return expr, true
		}
		if legacy == nil {
			legacy = expr
		} else {
			legacy = &constraint.AndExpr{X: legacy, Y: expr}
		}
	}
	return legacy, legacy != nil
}

func importsC(src []byte) bool {
	f, err := parser.ParseFile(token.NewFileSet(), "", src, parser.ImportsOnly)
	if err != nil {
		return false
	}
	for _, im := range f.Imports {
		if im.Path.Value == `"C"` {
			return true
		}
	}
	return false
}

func packageClause(src []byte) string {
	f, err := parser.ParseFile(token.NewFileSet(), "", src, parser.PackageClauseOnly)
	if err != nil {
		return ""
	}
	return f.Name.Name
}

func stringSet(tags ...string) map[string]bool {
	set := make(map[string]bool, len(tags))
	for _, tag := range tags {
		set[tag] = true
	}
	return set
}

func dedupSorted(sorted []string) []string {
	out := sorted[:0]
	for i, s := range sorted {
		if i == 0 || s != sorted[i-1] {
			out = append(out, s)
		}
	}
	return out
}
