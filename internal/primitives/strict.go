package primitives

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
)

func (l *linter) strict() {
	l.requireCoverage()
	l.requireResolvedTwins()
	l.strictGuides()
}

func (l *linter) requireCoverage() {
	if len(l.c.Primitives) == 0 {
		l.file = Dir
		l.errf(1, "the registry holds no primitive")
	}
	if len(l.c.NorthStars) == 0 {
		l.file = NorthStarsDir
		l.errf(1, "the registry holds no north star")
	}
	for _, p := range l.c.Primitives {
		l.file = p.File
		if len(l.c.NorthStarsOf(p.ID)) == 0 {
			l.errf(p.Line, "%s is covered by no north star: add it or an ancestor to a covers list", p.ID)
		}
	}
}

func (l *linter) requireResolvedTwins() {
	for _, p := range l.c.Primitives {
		l.file = p.File
		for _, twin := range p.Twins {
			if !twin.Apart() {
				l.errf(twin.Line, "twin %q waits to be merged: share one implementation or document why the sites must stay apart and name their parity tests", twin.Job)
			}
		}
	}
}

func (l *linter) strictGuides() {
	l.file = "AGENTS.md"
	data, err := fs.ReadFile(l.c.fsys, l.file)
	if err != nil {
		l.errf(1, "cannot read agent guide: %v", err)
	} else {
		l.guideRefs(string(data))
	}
	l.file = "CLAUDE.md"
	if _, err := l.c.dir.Lstat(l.file); errors.Is(err, fs.ErrNotExist) {
		return
	}
	data, err = fs.ReadFile(l.c.fsys, l.file)
	if err != nil {
		l.errf(1, "cannot read Claude guide: %v", err)
	} else if strings.TrimSpace(string(data)) != "@AGENTS.md" {
		l.errf(1, "keep only @AGENTS.md here and put instructions in AGENTS.md")
	}
}

func (l *linter) guideRefs(guide string) {
	named := false
	lines := strings.Split(guide, "\n")
	for i := 0; i < len(lines); i++ {
		body := strings.TrimSpace(lines[i])
		if !numberedInstruction.MatchString(body) {
			continue
		}
		item := []string{body}
		for i+1 < len(lines) && continuesInstruction(lines[i+1]) {
			i++
			item = append(item, strings.TrimSpace(lines[i]))
		}
		for _, ref := range ruleRefs(strings.Join(item, " ")) {
			named = true
			if !l.c.hasRule(ref[0], ref[1]) {
				l.errf(i+1, "%s/%s does not name an invariant of a primitive or north star", ref[0], ref[1])
			}
		}
	}
	if !named {
		l.errf(1, "AGENTS.md names no invariant: end a numbered rule with a backticked owner/invariant reference")
	}
}

func continuesInstruction(line string) bool {
	body := strings.TrimSpace(line)
	return body != "" && (line[0] == ' ' || line[0] == '\t') && !numberedInstruction.MatchString(body)
}

func (c *Registry) hasRule(owner, id string) bool {
	if ns := c.NorthStar(owner); ns != nil {
		return slices.ContainsFunc(ns.Invariants, func(i Invariant) bool { return i.ID == id })
	}
	return c.Invariant(c.Primitive(owner), id) != nil
}

var numberedInstruction = regexp.MustCompile(`^\d+\. `)
var ruleRef = regexp.MustCompile("(?m)^\\d+\\. .*?((?:`[a-z0-9.-]+/[a-z0-9-]+`(?:, )?)+)\\.?$")
var oneRef = regexp.MustCompile("`([a-z0-9.-]+)/([a-z0-9-]+)`")

func ruleRefs(guide string) [][2]string {
	var refs [][2]string
	for _, m := range ruleRef.FindAllStringSubmatch(guide, -1) {
		for _, r := range oneRef.FindAllStringSubmatch(m[1], -1) {
			refs = append(refs, [2]string{r[1], r[2]})
		}
	}
	return refs
}

func (l *linter) checkGoOwners(owners map[string][]*Primitive) {
	l.file = l.c.config.file
	for _, ref := range l.c.config.ownedGo {
		err := walkGoSources(l.c.fsys, ref.Value, skipProseDir, func(file string) {
			if len(owners[file]) == 0 {
				l.errf(ref.Line, "%s has no owner: add it to a primitive's code list", file)
			}
		})
		if err != nil {
			l.errf(ref.Line, "cannot scan owned_go %q: %v", ref.Value, err)
		}
	}
}

// checkSourceOwners requires an owner for every non-test file a language
// adapter reads below owned_source. A Go file that the owned_go scan
// reads is left to it, so it is not reported twice.
func (l *linter) checkSourceOwners(owners map[string][]*Primitive) {
	l.file = l.c.config.file
	for _, ref := range l.c.config.ownedSource {
		err := walkSources(l.c.fsys, ref.Value, skipOwnedDir, l.c.IsSourceFile, func(file string) {
			if len(owners[file]) == 0 && !l.underOwnedGo(file) {
				l.errf(ref.Line, "%s has no owner: add it to a primitive's code list", file)
			}
		})
		if err != nil {
			l.errf(ref.Line, "cannot scan owned_source %q: %v", ref.Value, err)
		}
	}
}

func (l *linter) underOwnedGo(file string) bool {
	if !strings.HasSuffix(file, ".go") {
		return false
	}
	dir := path.Dir(file)
	return slices.ContainsFunc(l.c.config.ownedGo, func(ref Ref) bool {
		return containsTree(ref.Value, dir) && !goScanSkips(ref.Value, dir)
	})
}

// goScanSkips reports a directory below root that the owned_go scan does
// not read, so a file in it is left to owned_source.
func goScanSkips(root, dir string) bool {
	below := strings.TrimPrefix(strings.TrimPrefix(dir, root), "/")
	if root == "." {
		below = dir
	}
	return below != "." && slices.ContainsFunc(strings.Split(below, "/"), skipProseDir)
}

// skipOwnedDir leaves out what no project writes by hand. A directory that
// starts with an underscore stays in: Go ignores it, other languages do not.
func skipOwnedDir(name string) bool {
	return strings.HasPrefix(name, ".") || name == "testdata" || name == "node_modules" || name == "vendor" || name == "dist"
}

func walkGoSources(tree fs.FS, root string, skip func(string) bool, visit func(string)) error {
	isGo := func(file string) bool { return strings.HasSuffix(file, ".go") && !strings.HasSuffix(file, "_test.go") }
	err := walkSources(tree, root, skip, isGo, visit)
	if errors.Is(err, errNoSource) {
		return fmt.Errorf("%q contains no Go source outside tests", root)
	}
	return err
}

var errNoSource = errors.New("no source")

func walkSources(tree fs.FS, root string, skip func(string) bool, source func(string) bool, visit func(string)) error {
	found := false
	err := fs.WalkDir(tree, root, func(file string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if file != root && skip(d.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if file == root {
			return fmt.Errorf("%q must name a directory", root)
		}
		if source(file) {
			found = true
			visit(file)
		}
		return nil
	})
	if !found && err == nil {
		return fmt.Errorf("%q contains %w outside tests", root, errNoSource)
	}
	return err
}
