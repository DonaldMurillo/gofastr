package upgradefixtures

import (
	"fmt"
	"go/types"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/upgrade"
	"github.com/DonaldMurillo/gofastr/internal/upgrade/scan"
	"golang.org/x/tools/go/packages"
)

// ---------------------------------------------------------------------------
// Gate 3: every shapes regex describes the shape its release retired
// ---------------------------------------------------------------------------
//
// A shapes entry matches a use of a symbol by the type that use resolves
// to. The symbol gate proves the symbol existed; nothing proved the regex
// was written against the type the symbol really had. A regex that spells
// a parameter name the release never used (ctx for _), a package the type
// checker prints differently, or the NEW shape instead of the old one
// compiles, parses, and then matches nothing (or matches ported code
// forever) without any test noticing. This gate type-checks each shapes
// symbol at the newest tag below its release, where the regex must match,
// and at the release itself (its tag, or the working tree while it is
// untagged), where a surviving symbol must have moved off the shape.

// TestRegistryShapesMatchTheirRelease runs gate 3 over the shipped
// registry.
func TestRegistryShapesMatchTheirRelease(t *testing.T) {
	if os.Getenv("GOFASTR_UPGRADE_FIXTURES") != "1" {
		t.Skip("set GOFASTR_UPGRADE_FIXTURES=1 to run the registry shapes gate (reads git history, type-checks old releases)")
	}
	t.Parallel()
	reg, err := upgrade.Load()
	if err != nil {
		t.Fatalf("load the migration registry: %v", err)
	}
	repo := repoRoot(t)
	src := openSymbolSource(t, repo)
	fastTags := os.Getenv("GOFASTR_UPGRADE_FAST_TAGS") == "1"
	if fastTags {
		reg = filterUntaggedReleases(reg, src)
	}
	trees := sharedTypedTrees(t, repo)
	failures, checked := checkRegistryShapes(reg, src, trees)
	for _, f := range failures {
		t.Errorf("registry shapes gate: %s", f)
	}
	if checked == 0 && !fastTags {
		t.Fatal("the shapes gate checked no entry: the registry lost every shapes matcher, or the walk broke")
	}
	t.Logf("checked %d shapes entries", checked)
}

// TestShapesGateCatchesWrongRegex proves the gate fails on a regex that
// misses the old shape (a parameter name the release never spelled) and
// on one that still matches the shape the release shipped, and passes
// the registry's own spelling of the same change.
func TestShapesGateCatchesWrongRegex(t *testing.T) {
	if os.Getenv("GOFASTR_UPGRADE_FIXTURES") != "1" {
		t.Skip("set GOFASTR_UPGRADE_FIXTURES=1 to run the registry shapes gate (reads git history, type-checks old releases)")
	}
	t.Parallel()
	// v0.86.0 gave app.NewLayout its spec and build arguments; v0.85.0's
	// was func(name string) *app.Layout.
	const doc = `through: v0.86.0
releases:
  - version: v0.86.0
    title: t
    notes:
      - change: right
        breaking: true
        hits: edit
        guidance: g
        find:
          shapes:
            - symbol: gofastr/core-ui/app.NewLayout
              type: '^func\(name string\) \*app\.Layout$'
      - change: misses the old shape
        breaking: true
        hits: edit
        guidance: g
        find:
          shapes:
            - symbol: gofastr/core-ui/app.NewLayout
              type: '^func\(layoutName string\) \*app\.Layout$'
      - change: matches the new shape too
        breaking: true
        hits: edit
        guidance: g
        find:
          shapes:
            - symbol: gofastr/core-ui/app.NewLayout
              type: '^func\(name string'
`
	reg, err := upgrade.Parse(doc)
	if err != nil {
		t.Fatal(err)
	}
	repo := repoRoot(t)
	failures, checked := checkRegistryShapes(reg, openSymbolSource(t, repo), sharedTypedTrees(t, repo))
	if checked != 3 {
		t.Errorf("checked %d entries, want 3", checked)
	}
	for _, want := range []string{"layoutName", `^func\(name string'`} {
		if !slices.ContainsFunc(failures, func(f string) bool { return strings.Contains(f, want) }) {
			t.Errorf("gate failures do not mention %q:\n%s", want, strings.Join(failures, "\n"))
		}
	}
	for _, f := range failures {
		if strings.Contains(f, "(right)") {
			t.Errorf("gate refused the correct regex: %s", f)
		}
	}
}

// checkRegistryShapes returns one failure per shapes entry whose regex
// does not match the symbol's type at the tag below its release, or
// still matches the type the symbol has at the release. checked counts
// the entries it could judge.
func checkRegistryShapes(reg *upgrade.Registry, src *symbolSource, trees *typedTrees) (failures []string, checked int) {
	// Preload every (ref, dir) needed across the registry in one batched
	// packages.Load per git ref, concurrently across refs.
	byRef := map[string]map[string]struct{}{}
	addNeed := func(ref, dir string) {
		if byRef[ref] == nil {
			byRef[ref] = map[string]struct{}{}
		}
		byRef[ref][dir] = struct{}{}
	}
	for _, rel := range reg.Releases {
		prior, ok := src.priorTag(rel.Version)
		if !ok {
			continue
		}
		own := rel.Version
		if !src.hasTag(own) {
			own = ""
		}
		for _, note := range rel.Notes {
			for _, sm := range note.Find.Shapes {
				if dir, inModule := pkgDirInModule(sm.Symbol.Pkg); inModule {
					addNeed(prior, dir)
					addNeed(own, dir)
				}
			}
		}
	}
	trees.preload(byRef)

	for _, rel := range reg.Releases {
		prior, ok := src.priorTag(rel.Version)
		own := rel.Version
		if !src.hasTag(own) {
			own = "" // untagged: the working tree is the release
		}
		for _, note := range rel.Notes {
			for _, sm := range note.Find.Shapes {
				where := fmt.Sprintf("%s:%d (%s, %s)", note.File, note.Line, rel.Version, note.Change)
				dir, inModule := pkgDirInModule(sm.Symbol.Pkg)
				if !inModule {
					failures = append(failures, fmt.Sprintf("%s: shapes symbol %s is outside the gofastr module; the gate cannot type-check it", where, sm.Symbol))
					continue
				}
				if !ok {
					failures = append(failures, fmt.Sprintf("%s: no tag below %s to read the old shape of %s from", where, rel.Version, sm.Symbol))
					continue
				}
				checked++
				old, err := trees.typeOf(prior, dir, sm.Symbol)
				switch {
				case err != nil:
					failures = append(failures, fmt.Sprintf("%s: %s at %s: %v", where, sm.Symbol, prior, err))
				case !sm.Type.MatchString(old):
					failures = append(failures, fmt.Sprintf("%s: shapes regex '%s' does not match %s at %s, whose shape is %q: the entry matches nothing an app on the old release wrote",
						where, sm.Type, sm.Symbol, prior, old))
				}
				ownName := own
				if ownName == "" {
					ownName = "the working tree"
				}
				now, err := trees.typeOf(own, dir, sm.Symbol)
				if err != nil {
					continue // gone at the release: no ported spelling to stay silent on
				}
				if sm.Type.MatchString(now) {
					failures = append(failures, fmt.Sprintf("%s: shapes regex '%s' still matches %s at %s (%q): a ported app never goes clean",
						where, sm.Type, sm.Symbol, ownName, now))
				}
			}
		}
	}
	return failures, checked
}

// typedTrees type-checks packages of the gofastr module at a git ref:
// a tag is extracted with git archive into a temporary directory once,
// "" is the working tree. Safe for concurrent use across tests.
type typedTrees struct {
	repo    string
	mu      sync.Mutex
	tmpDirs []string
	dirs    map[string]string         // ref → extracted tree
	pkgs    map[refDir]*types.Package // nil: the package did not load
	errs    map[refDir]error
}

var (
	sharedTreesMu  sync.Mutex
	sharedTreesMap = map[string]*typedTrees{}
)

func sharedTypedTrees(t *testing.T, repo string) *typedTrees {
	t.Helper()
	sharedTreesMu.Lock()
	defer sharedTreesMu.Unlock()
	if tt, ok := sharedTreesMap[repo]; ok {
		return tt
	}
	tt := &typedTrees{repo: repo, dirs: map[string]string{}, pkgs: map[refDir]*types.Package{}, errs: map[refDir]error{}}
	sharedTreesMap[repo] = tt
	return tt
}

func cleanupSharedTypedTrees() {
	sharedTreesMu.Lock()
	defer sharedTreesMu.Unlock()
	for _, tt := range sharedTreesMap {
		tt.mu.Lock()
		for _, d := range tt.tmpDirs {
			_ = os.RemoveAll(d)
		}
		tt.tmpDirs = nil
		tt.mu.Unlock()
	}
}

// preload extracts and batch-loads every requested package per git ref in
// parallel so packages.Load runs once per ref instead of once per package.
func (tt *typedTrees) preload(byRef map[string]map[string]struct{}) {
	if len(byRef) == 0 {
		return
	}
	type job struct {
		ref  string
		dirs []string
	}
	jobs := make([]job, 0, len(byRef))
	tt.mu.Lock()
	for ref, set := range byRef {
		dirs := make([]string, 0, len(set))
		for d := range set {
			key := refDir{ref, d}
			if _, ok := tt.pkgs[key]; ok {
				continue
			}
			if _, ok := tt.errs[key]; ok {
				continue
			}
			dirs = append(dirs, d)
		}
		if len(dirs) == 0 {
			continue
		}
		slices.Sort(dirs)
		jobs = append(jobs, job{ref: ref, dirs: dirs})
	}
	tt.mu.Unlock()
	if len(jobs) == 0 {
		return
	}
	workers := min(len(jobs), max(2, runtime.GOMAXPROCS(0)))
	ch := make(chan job, len(jobs))
	for _, j := range jobs {
		ch <- j
	}
	close(ch)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range ch {
				tt.loadBatch(j.ref, j.dirs)
			}
		}()
	}
	wg.Wait()
}

func (tt *typedTrees) loadBatch(ref string, dirs []string) {
	root, err := tt.tree(ref)
	if err != nil {
		tt.mu.Lock()
		for _, d := range dirs {
			key := refDir{ref, d}
			tt.pkgs[key], tt.errs[key] = nil, err
		}
		tt.mu.Unlock()
		return
	}
	// Separate dirs that actually exist at ref from removed/nonexistent dirs
	// so one missing directory never aborts a multi-package packages.Load.
	var existing []string
	missing := make([]string, 0)
	for _, d := range dirs {
		if info, statErr := os.Stat(filepath.Join(root, filepath.FromSlash(d))); statErr == nil && info.IsDir() {
			existing = append(existing, d)
		} else {
			missing = append(missing, d)
		}
	}
	if len(missing) > 0 {
		tt.mu.Lock()
		for _, d := range missing {
			key := refDir{ref, d}
			tt.pkgs[key], tt.errs[key] = nil, fmt.Errorf("package %s did not load", d)
		}
		tt.mu.Unlock()
	}
	if len(existing) == 0 {
		return
	}
	patterns := make([]string, len(existing))
	for i, d := range existing {
		patterns[i] = "./" + d
	}
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedTypes | packages.NeedFiles,
		Dir:  root,
		// The extracted tree is a module of its own; its go.sum pins
		// what it needs, and a stray GOFLAGS=-mod=vendor or go.work
		// must not redirect it.
		Env: append(os.Environ(), "GOFLAGS=-mod=mod", "GOWORK=off"),
	}
	loaded, loadErr := packages.Load(cfg, patterns...)
	if loadErr != nil {
		// Fall back to individual loads so one bad package does not poison peers.
		for _, d := range existing {
			_, _ = tt.pkg(ref, d)
		}
		return
	}
	byDir := make(map[string]*packages.Package, len(loaded))
	for _, p := range loaded {
		var pkgDir string
		if len(p.GoFiles) > 0 {
			pkgDir = filepath.Dir(p.GoFiles[0])
		} else if len(p.CompiledGoFiles) > 0 {
			pkgDir = filepath.Dir(p.CompiledGoFiles[0])
		} else if len(p.IgnoredFiles) > 0 {
			pkgDir = filepath.Dir(p.IgnoredFiles[0])
		}
		if pkgDir != "" {
			if rel, relErr := filepath.Rel(root, pkgDir); relErr == nil {
				byDir[filepath.ToSlash(rel)] = p
			}
		}
		if after, ok := strings.CutPrefix(p.PkgPath, upgrade.ModulePath+"/"); ok {
			if _, exists := byDir[after]; !exists {
				byDir[after] = p
			}
		} else if p.PkgPath == upgrade.ModulePath {
			if _, exists := byDir["."]; !exists {
				byDir["."] = p
			}
		}
	}
	tt.mu.Lock()
	for _, d := range existing {
		key := refDir{ref, d}
		p, ok := byDir[d]
		var typ *types.Package
		var perr error
		switch {
		case !ok || p == nil || p.Types == nil:
			perr = fmt.Errorf("package %s did not load", d)
		case len(p.Errors) > 0 && p.Types.Scope().Len() == 0:
			perr = fmt.Errorf("package %s: %v", d, p.Errors[0])
		default:
			typ = p.Types
		}
		tt.pkgs[key], tt.errs[key] = typ, perr
	}
	tt.mu.Unlock()
}

// tree returns the directory holding the module source at ref.
func (tt *typedTrees) tree(ref string) (string, error) {
	if ref == "" {
		return tt.repo, nil
	}
	tt.mu.Lock()
	if d, ok := tt.dirs[ref]; ok {
		tt.mu.Unlock()
		return d, nil
	}
	tt.mu.Unlock()
	dir, err := os.MkdirTemp("", "upgrade-tree-*")
	if err != nil {
		return "", err
	}
	tarDir, err := os.MkdirTemp("", "upgrade-tar-*")
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	defer os.RemoveAll(tarDir)
	tarball := filepath.Join(tarDir, "src.tar")
	if _, err := gitOut(tt.repo, "archive", "--format=tar", "-o", tarball, ref); err != nil {
		_ = os.RemoveAll(dir)
		return "", fmt.Errorf("git archive %s: %w", ref, err)
	}
	cmd := exec.Command("tar", "-xf", tarball, "-C", dir)
	cmd.WaitDelay = 10 * time.Second
	if out, err := cmd.CombinedOutput(); err != nil {
		_ = os.RemoveAll(dir)
		return "", fmt.Errorf("extract %s: %v: %s", ref, err, out)
	}
	tt.mu.Lock()
	if existing, ok := tt.dirs[ref]; ok {
		tt.mu.Unlock()
		_ = os.RemoveAll(dir)
		return existing, nil
	}
	tt.dirs[ref] = dir
	tt.tmpDirs = append(tt.tmpDirs, dir)
	tt.mu.Unlock()
	return dir, nil
}

// pkg type-checks the package in dir at ref.
func (tt *typedTrees) pkg(ref, dir string) (*types.Package, error) {
	key := refDir{ref, dir}
	tt.mu.Lock()
	if p, ok := tt.pkgs[key]; ok {
		err := tt.errs[key]
		tt.mu.Unlock()
		return p, err
	}
	tt.mu.Unlock()
	root, err := tt.tree(ref)
	if err != nil {
		return nil, err
	}
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedTypes,
		Dir:  root,
		// The extracted tree is a module of its own; its go.sum pins
		// what it needs, and a stray GOFLAGS=-mod=vendor or go.work
		// must not redirect it.
		Env: append(os.Environ(), "GOFLAGS=-mod=mod", "GOWORK=off"),
	}
	pkgs, err := packages.Load(cfg, "./"+dir)
	var p *types.Package
	switch {
	case err != nil:
	case len(pkgs) != 1 || pkgs[0].Types == nil:
		err = fmt.Errorf("package %s did not load", dir)
	case len(pkgs[0].Errors) > 0 && pkgs[0].Types.Scope().Len() == 0:
		err = fmt.Errorf("package %s: %v", dir, pkgs[0].Errors[0])
	default:
		p = pkgs[0].Types
	}
	tt.mu.Lock()
	tt.pkgs[key], tt.errs[key] = p, err
	tt.mu.Unlock()
	return p, err
}

// typeOf returns the shapes string of sym at ref: the package-level
// object's type, or the type of Member looked up on the named type
// (fields and methods, pointer receivers included).
func (tt *typedTrees) typeOf(ref, dir string, sym upgrade.Symbol) (string, error) {
	p, err := tt.pkg(ref, dir)
	if err != nil {
		return "", err
	}
	obj := p.Scope().Lookup(sym.Name)
	if obj == nil {
		return "", fmt.Errorf("no package-level %s", sym.Name)
	}
	if sym.Member == "" {
		return scan.ShapeString(obj.Type()), nil
	}
	tn, ok := obj.(*types.TypeName)
	if !ok {
		return "", fmt.Errorf("%s is not a type", sym.Name)
	}
	m, _, _ := types.LookupFieldOrMethod(tn.Type(), true, p, sym.Member)
	if m == nil {
		return "", fmt.Errorf("no member %s on %s", sym.Member, sym.Name)
	}
	return scan.ShapeString(m.Type()), nil
}
