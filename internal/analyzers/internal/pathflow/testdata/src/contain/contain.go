// Package contain pins which resolved paths count as contained: the
// sink goes through the filepath.EvalSymlinks result and a refusal of
// every path outside the root dominates it.
package contain

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

var errEscape = errors.New("escapes the root")

const sep = string(filepath.Separator)

type config struct{ root string }

type vault struct {
	root   string
	strict bool
	cfg    config
}

func fill(*string) {}

func other() error { return nil }

func unresolved(root, name string) error {
	p := filepath.Join(root, name)
	if !strings.HasPrefix(p, root+sep) {
		return errEscape
	}
	return os.WriteFile(p, nil, 0o600) // want `<joins>`
}

func unchecked(root, name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	return os.WriteFile(real, nil, 0o600) // want `<joins>`
}

func prefixRefused(root, name string) error {
	realRoot, _ := filepath.EvalSymlinks(root)
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	if !strings.HasPrefix(real, realRoot+sep) {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins,resolved>`
}

func prefixInline(root, name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	if !strings.HasPrefix(real, root+string(filepath.Separator)) {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins,resolved>`
}

func prefixLocal(root, name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	prefix := filepath.Clean(root) + sep
	if !strings.HasPrefix(real, prefix) {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins,resolved>`
}

func prefixNoSeparator(root, name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	if !strings.HasPrefix(real, root) {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins>`
}

func prefixWrongSuffix(root, name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	if !strings.HasPrefix(real, root+"-") {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins>`
}

func prefixOtherRoot(root, elsewhere, name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	if !strings.HasPrefix(real, elsewhere+sep) {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins>`
}

func prefixOtherTarget(root, name, second string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	if !strings.HasPrefix(second, root+sep) {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins>`
}

func prefixPanics(root, name string) {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	if !strings.HasPrefix(real, root+sep) {
		panic(errEscape)
	}
	os.WriteFile(real, nil, 0o600) // want `<joins,resolved>`
}

func prefixOnlyNotes(root, name string, note func(string)) {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	if !strings.HasPrefix(real, root+sep) {
		note("outside")
	}
	os.WriteFile(real, nil, 0o600) // want `<joins>`
}

func prefixEmptyBranch(root, name string) {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	if !strings.HasPrefix(real, root+sep) {
	}
	os.WriteFile(real, nil, 0o600) // want `<joins>`
}

func writeInsideBranch(root, name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	if strings.HasPrefix(real, root+sep) {
		return os.WriteFile(real, nil, 0o600) // want `<joins,resolved>`
	}
	return errEscape
}

func writeOutsideBranch(root, name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	if !strings.HasPrefix(real, root+sep) {
		return os.WriteFile(real, nil, 0o600) // want `<joins>`
	}
	return nil
}

func insideReturnsEarly(root, name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	if strings.HasPrefix(real, root+sep) {
		return nil
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins>`
}

func elseRefuses(root, name string, data []byte) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	if strings.HasPrefix(real, root+sep) {
		data = append(data, '\n')
	} else {
		return errEscape
	}
	return os.WriteFile(real, data, 0o600) // want `<joins,resolved>`
}

func elseIfDoesNotRefuse(root, name string, data []byte) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	if strings.HasPrefix(real, root+sep) {
		data = append(data, '\n')
	} else if len(data) == 0 {
		return errEscape
	}
	return os.WriteFile(real, data, 0o600) // want `<joins>`
}

func boolInside(root, name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	inside := strings.HasPrefix(real, root+sep)
	if !inside {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins,resolved>`
}

func boolCutPrefix(root, name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	_, inside := strings.CutPrefix(real, root+sep)
	if !inside {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins,resolved>`
}

func boolUnrelated(root, name string, strict bool) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	if !strict {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins>`
}

func onlyWhenStrict(root, name string, strict bool) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	if strict && !strings.HasPrefix(real, root+sep) {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins>`
}

func insideAndReady(root, name string, ready bool) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	if strings.HasPrefix(real, root+sep) && ready {
		return os.WriteFile(real, nil, 0o600) // want `<joins,resolved>`
	}
	return errEscape
}

func outsideBothSpellings(root, name string) error {
	realRoot, _ := filepath.EvalSymlinks(root)
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	if !strings.HasPrefix(real, realRoot+sep) && !strings.HasPrefix(real, root+sep) {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins,resolved>`
}

func insideEitherSpelling(root, name string) error {
	realRoot, _ := filepath.EvalSymlinks(root)
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	if strings.HasPrefix(real, realRoot+sep) || strings.HasPrefix(real, root+sep) {
		return os.WriteFile(real, nil, 0o600) // want `<joins,resolved>`
	}
	return errEscape
}

func outsideOrEmpty(root, name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	if name == "" || !strings.HasPrefix(real, root+sep) {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins,resolved>`
}

func relThreeWay(root, name string) error {
	realRoot, _ := filepath.Abs(root)
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	rel, err := filepath.Rel(realRoot, real)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+sep) {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins,resolved>`
}

func relReversedOperands(root, name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	rel, err := filepath.Rel(root, real)
	if nil != err || ".." == rel || strings.HasPrefix(rel, ".."+sep) {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins,resolved>`
}

func relDotDotPrefix(root, name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	rel, err := filepath.Rel(root, real)
	if err != nil || strings.HasPrefix(rel, "..") {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins,resolved>`
}

func relErrCheckedFirst(root, name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	rel, err := filepath.Rel(root, real)
	if err != nil {
		return err
	}
	if strings.HasPrefix(rel, "..") {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins,resolved>`
}

func relErrDropped(root, name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	rel, _ := filepath.Rel(root, real)
	if strings.HasPrefix(rel, "..") {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins>`
}

func relErrOverwritten(root, name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	rel, err := filepath.Rel(root, real)
	err = other()
	if err != nil || strings.HasPrefix(rel, "..") {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins>`
}

func relErrOnly(root, name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	_, err := filepath.Rel(root, real)
	if err != nil {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins>`
}

func relParentOnly(root, name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	rel, err := filepath.Rel(root, real)
	if err != nil || strings.HasPrefix(rel, ".."+sep) {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins>`
}

func relOtherPrefix(root, name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	rel, err := filepath.Rel(root, real)
	if err != nil || strings.HasPrefix(rel, "..blocked") {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins>`
}

func relIsLocal(root, name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	rel, err := filepath.Rel(root, real)
	if err != nil || !filepath.IsLocal(rel) {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins,resolved>`
}

func relRebound(root, name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	rel, err := filepath.Rel(root, real)
	rel, err = filepath.Rel(filepath.Dir(root), real)
	if err != nil || !filepath.IsLocal(rel) {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins>`
}

func relOfOtherRoot(root, elsewhere, name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	rel, err := filepath.Rel(elsewhere, real)
	if err != nil || !filepath.IsLocal(rel) {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins>`
}

func rootRebound(root, elsewhere, name string) error {
	realRoot, _ := filepath.EvalSymlinks(root)
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	realRoot = elsewhere
	if !strings.HasPrefix(real, realRoot+sep) {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins>`
}

func rootAddressTaken(root, name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	fill(&root)
	if !strings.HasPrefix(real, root+sep) {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins>`
}

func rootAddressDiscarded(root, name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	_ = &root
	if !strings.HasPrefix(real, root+sep) {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins,resolved>`
}

func resolvedAddressTaken(root, name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	fill(&real)
	if !strings.HasPrefix(real, root+sep) {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins>`
}

func (v *vault) fieldRoot(name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(v.root, name))
	if !strings.HasPrefix(real, v.root+sep) {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins,resolved>`
}

func (v *vault) fieldRootRewritten(name, elsewhere string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(v.root, name))
	v.root = elsewhere
	if !strings.HasPrefix(real, v.root+sep) {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins>`
}

func (v *vault) fieldAddressTaken(name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(v.root, name))
	fill(&v.root)
	if !strings.HasPrefix(real, v.root+sep) {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins>`
}

func aliasOfResolved(root, name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	p := real
	if !strings.HasPrefix(p, root+sep) {
		return errEscape
	}
	return os.WriteFile(p, nil, 0o600) // want `<joins,resolved>`
}

func aliasRebound(root, name, second string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	p := second
	p = real
	if !strings.HasPrefix(p, root+sep) {
		return errEscape
	}
	return os.WriteFile(p, nil, 0o600) // want `<joins>`
}

func resolvedInPlace(root, name string) error {
	p := filepath.Join(root, name)
	p, _ = filepath.EvalSymlinks(p)
	if !strings.HasPrefix(p, root+sep) {
		return errEscape
	}
	return os.WriteFile(p, nil, 0o600) // want `<joins,resolved>`
}

func checkedBeforeResolve(root, name string) error {
	p := filepath.Join(root, name)
	if !strings.HasPrefix(p, root+sep) {
		return errEscape
	}
	p, _ = filepath.EvalSymlinks(p)
	return os.WriteFile(p, nil, 0o600) // want `<joins>`
}

func resolvedAfterWrite(root, name string) error {
	p := filepath.Join(root, name)
	err := os.WriteFile(p, nil, 0o600) // want `<joins>`
	p, _ = filepath.EvalSymlinks(p)
	if !strings.HasPrefix(p, root+sep) {
		return errEscape
	}
	return err
}

func concatTarget(root, name string) error {
	real, _ := filepath.EvalSymlinks(root + sep + name)
	if !strings.HasPrefix(real, root+sep) {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins,resolved>`
}

func constLeafTarget(root string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, "fixed"))
	if !strings.HasPrefix(real, root+sep) {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<>`
}

func skipsOutsideNames(root string, names []string) {
	for _, name := range names {
		real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
		if !strings.HasPrefix(real, root+sep) {
			continue
		}
		os.WriteFile(real, nil, 0o600) // want `<joins,resolved>`
	}
}

func breaksToLabel(root string, names []string) {
outer:
	for _, name := range names {
		real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
		if !strings.HasPrefix(real, root+sep) {
			break outer
		}
		os.WriteFile(real, nil, 0o600) // want `<joins>`
	}
}

func rootMovesInLoop(root, name string, roots []string) {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	for i := 0; i < len(roots); i++ {
		if !strings.HasPrefix(real, root+sep) {
			return
		}
		os.WriteFile(real, nil, 0o600) // want `<joins>`
		root = roots[i]
	}
}

func parentChecked(root, name string) error {
	p := filepath.Join(root, name)
	dir, _ := filepath.EvalSymlinks(filepath.Dir(p))
	if !strings.HasPrefix(dir, root+sep) {
		return errEscape
	}
	return os.Mkdir(filepath.Join(dir, filepath.Base(p)), 0o700) // want `<joins,parent>`
}

func parentUnchecked(root, name string) error {
	p := filepath.Join(root, name)
	dir, _ := filepath.EvalSymlinks(filepath.Dir(p))
	return os.Mkdir(filepath.Join(dir, filepath.Base(p)), 0o700) // want `<joins>`
}

func parentWithoutBase(root, name string) error {
	p := filepath.Join(root, name)
	dir, _ := filepath.EvalSymlinks(filepath.Dir(p))
	if !strings.HasPrefix(dir, root+sep) {
		return errEscape
	}
	return os.Mkdir(filepath.Join(dir, name), 0o700) // want `<>`
}

func lstatRefusesLink(root, name string) error {
	p := filepath.Join(root, name)
	info, err := os.Lstat(p)
	if err == nil && info.Mode()&os.ModeSymlink != 0 {
		return errEscape
	}
	return os.WriteFile(p, nil, 0o600) // want `<joins,lstat>`
}

func lstatModeAlias(root, name string) error {
	p := filepath.Join(root, name)
	var info, err = os.Lstat(p)
	if err != nil {
		return err
	}
	mode := info.Mode()
	if mode&os.ModeSymlink != 0 {
		return errEscape
	}
	return os.WriteFile(p, nil, 0o600) // want `<joins,lstat>`
}

func lstatIgnoresMode(root, name string) error {
	p := filepath.Join(root, name)
	if _, err := os.Lstat(p); err != nil {
		return err
	}
	return os.WriteFile(p, nil, 0o600) // want `<joins>`
}

func lstatOfOtherPath(root, name, second string) error {
	p := filepath.Join(root, name)
	info, _ := os.Lstat(second)
	if info.Mode()&os.ModeSymlink != 0 {
		return errEscape
	}
	return os.WriteFile(p, nil, 0o600) // want `<joins>`
}

func lstatOfParentDir(root, name string) error {
	p := filepath.Join(root, name)
	info, err := os.Lstat(filepath.Dir(p))
	if err == nil && info.Mode()&os.ModeSymlink != 0 {
		return errEscape
	}
	return os.WriteFile(p, nil, 0o600) // want `<joins>`
}

func lstatOfLocalParentDir(root, name string) error {
	p := filepath.Join(root, name)
	dir := filepath.Dir(p)
	info, err := os.Lstat(dir)
	if err == nil && info.Mode()&os.ModeSymlink != 0 {
		return errEscape
	}
	return os.WriteFile(p, nil, 0o600) // want `<joins>`
}

func lstatAfterWrite(root, name string) error {
	p := filepath.Join(root, name)
	err := os.WriteFile(p, nil, 0o600) // want `<joins>`
	info, _ := os.Lstat(p)
	if info.Mode()&os.ModeSymlink != 0 {
		return errEscape
	}
	return err
}

func lstatModeOfOtherInfo(root, name, second string) error {
	p := filepath.Join(root, name)
	_, _ = os.Lstat(p)
	info, _ := os.Stat(second)
	if info.Mode()&os.ModeSymlink != 0 {
		return errEscape
	}
	return os.WriteFile(p, nil, 0o600) // want `<joins>`
}

func relErrBehindOtherChecks(root, name string, ready bool) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	rel, err := filepath.Rel(root, real)
	if !ready {
		return errEscape
	}
	if rel == "" {
		return errEscape
	}
	if err != nil || strings.HasPrefix(rel, "..") {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins,resolved>`
}

func prefixWaitsInBranch(root, name string, done chan struct{}) {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	if !strings.HasPrefix(real, root+sep) {
		<-done
	}
	os.WriteFile(real, nil, 0o600) // want `<joins>`
}

func prefixClearsInBranch(root, name string) {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	if !strings.HasPrefix(real, root+sep) {
		name = ""
	}
	os.WriteFile(real, nil, 0o600) // want `<joins>`
}

func prefixVarSpec(root, name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	var prefix = root + sep
	if !strings.HasPrefix(real, prefix) {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins,resolved>`
}

func rootRewrittenAfterWrite(root, name string, tries int) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	for range tries {
	}
	if !strings.HasPrefix(real, root+sep) {
		return errEscape
	}
	err := os.WriteFile(real, nil, 0o600) // want `<joins,resolved>`
	root = ""
	return err
}

func (v *vault) fieldAddressDiscarded(name string, names []string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(v.root, name))
	_ = &v.root
	_ = &names[0]
	if !strings.HasPrefix(real, v.root+sep) {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins,resolved>`
}

func (v *vault) nestedFieldRoot(name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(v.cfg.root, name))
	if !strings.HasPrefix(real, v.cfg.root+sep) {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins,resolved>`
}

func (v *vault) fieldFlagOnly(name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(v.root, name))
	if v.strict {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins>`
}

func checkOnOneBranch(root, name string, strict bool) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	if strict {
		if !strings.HasPrefix(real, root+sep) {
			return errEscape
		}
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins>`
}

func negatedFiveDeep(root, name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	if !(!(!(!(!strings.HasPrefix(real, root+sep))))) {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins,resolved>`
}

func negatedSevenDeep(root, name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	if !(!(!(!(!(!(!strings.HasPrefix(real, root+sep))))))) {
		return errEscape
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins>`
}

func laterAliasOfParam(root, name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	label := name
	if !strings.HasPrefix(real, root+sep) {
		return errors.New(label)
	}
	return os.WriteFile(real, nil, 0o600) // want `<joins,resolved>`
}
