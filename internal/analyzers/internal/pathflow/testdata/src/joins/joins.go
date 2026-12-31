// Package joins pins which path expressions count as a caller-chosen
// segment joined under a root.
package joins

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type store struct {
	root string
	name string
}

func joinParam(root, name string) {
	os.WriteFile(filepath.Join(root, name), nil, 0o600) // want `<joins>`
}

func joinConstLeaf(root string) {
	os.WriteFile(filepath.Join(root, "fixed"), nil, 0o600) // want `<>`
}

func joinNumericParam(root string, n int, ok bool) {
	os.WriteFile(filepath.Join(root, string(rune(n))), nil, 0o600) // want `<>`
}

func joinNoRoot(prefix, name string) {
	os.WriteFile(filepath.Join(prefix, name), nil, 0o600) // want `<>`
}

func joinOneArg(root string) {
	os.WriteFile(filepath.Join(root), nil, 0o600) // want `<>`
}

func concatParam(root, name string) {
	os.WriteFile(root+"/"+name, nil, 0o600) // want `<joins>`
}

func concatConst(root string) {
	os.WriteFile(root+"/fixed", nil, 0o600) // want `<>`
}

func bareParam(name string) {
	os.WriteFile(name, nil, 0o600) // want `<param>`
}

func bareLiteral() {
	os.WriteFile("fixed", nil, 0o600) // want `<>`
}

func localChain(root, name string) {
	leaf := name + ".json"
	p := filepath.Join(root, leaf)
	os.WriteFile(p, nil, 0o600) // want `<joins>`
}

func nestedJoin(root, name string) {
	p := filepath.Join(filepath.Join(root, "sub"), name)
	os.WriteFile(p, nil, 0o600) // want `<joins>`
}

func rejoined(root, name string) {
	p := filepath.Join(root, "sub")
	p = filepath.Join(p, name)
	os.WriteFile(p, nil, 0o600) // want `<joins>`
}

func rejoinedElsewhere(root, name string) {
	p := filepath.Join(root, "sub")
	p = filepath.Join("other", name)
	os.WriteFile(p, nil, 0o600) // want `<>`
}

func cleanedRoot(root, name string) {
	base := filepath.Clean(root)
	os.WriteFile(filepath.Join(base, name), nil, 0o600) // want `<joins,clean>`
}

func aliasedRoot(root, name string) {
	base := root
	os.WriteFile(filepath.Join(base, name), nil, 0o600) // want `<joins>`
}

func unboundLocalRoot(name string) {
	var base string
	os.WriteFile(filepath.Join(base, name), nil, 0o600) // want `<>`
}

func localFromLiteral(name string) {
	base := "/srv"
	os.WriteFile(filepath.Join(base, name), nil, 0o600) // want `<>`
}

func (s *store) fieldRoot(name string) {
	os.WriteFile(filepath.Join(s.root, name), nil, 0o600) // want `<joins>`
}

func (s *store) fieldAlias(name string) {
	dir := s.root
	os.WriteFile(filepath.Join(dir, name), nil, 0o600) // want `<joins>`
}

func (s *store) nonRootField(name string) {
	os.WriteFile(filepath.Join(s.name, name), nil, 0o600) // want `<>`
}

func tempRoot(dir, name string) {
	dir, _ = os.MkdirTemp("", "x")
	os.WriteFile(filepath.Join(dir, name), nil, 0o600) // want `<>`
}

func testTempRoot(t *testing.T, dir, name string) {
	dir = t.TempDir()
	os.WriteFile(filepath.Join(dir, name), nil, 0o600) // want `<>`
}

func rebuiltRoot(dir, name string) {
	dir = filepath.Clean(dir)
	os.WriteFile(filepath.Join(dir, name), nil, 0o600) // want `<joins,clean>`
}

func dirOfJoin(root, name string) {
	p := filepath.Join(root, name)
	os.Mkdir(filepath.Dir(p), 0o700) // want `<joins>`
}

func evalOfJoin(root, name string) {
	p, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	os.WriteFile(p, nil, 0o600) // want `<joins>`
}

func rejoinBase(root, name string) {
	p := filepath.Join(root, name)
	os.WriteFile(filepath.Join(filepath.Dir(p), filepath.Base(p)), nil, 0o600) // want `<joins>`
}

func rejoinOtherBase(root, name, other string) {
	p := filepath.Join(root, name)
	os.WriteFile(filepath.Join(filepath.Dir(p), filepath.Base(other)), nil, 0o600) // want `<>`
}

func rangeOverParam(root string, names []string) {
	for _, n := range names {
		os.WriteFile(filepath.Join(root, n), nil, 0o600) // want `<joins>`
	}
}

func rangeOverLocal(root string) {
	fixed := []string{"a", "b"}
	for _, n := range fixed {
		os.WriteFile(filepath.Join(root, n), nil, 0o600) // want `<>`
	}
}

func closureParam(root string) func(string) {
	return func(name string) {
		os.WriteFile(filepath.Join(root, name), nil, 0o600) // want `<joins>`
	}
}

func readOnlyOpen(root, name string) {
	os.OpenFile(filepath.Join(root, name), os.O_RDONLY, 0)
}

func writeOpen(root, name string) {
	flags := os.O_WRONLY | os.O_CREATE
	os.OpenFile(filepath.Join(root, name), flags, 0o600)
}

func under(root, name string) string { return filepath.Join(root, name) }

func leafOnly(name string) string { return filepath.Join("fixed", name) }

func (s *store) path(name string) string { return filepath.Join(s.root, name) }

func (s *store) label(name string) string { return s.name + name }

func viaHelper(root, name string) {
	os.WriteFile(under(root, name), nil, 0o600) // want `<joins>`
}

func viaHelperConst(root string) {
	os.WriteFile(under(root, "fixed"), nil, 0o600) // want `<>`
}

func viaHelperRootOnly(name string) {
	os.WriteFile(under(name, "fixed"), nil, 0o600) // want `<>`
}

func viaRootlessHelper(name string) {
	os.WriteFile(leafOnly(name), nil, 0o600) // want `<>`
}

func (s *store) viaMethod(name string) {
	os.WriteFile(s.path(name), nil, 0o600) // want `<joins>`
}

func (s *store) viaLabel(name string) {
	os.WriteFile(s.label(name), nil, 0o600) // want `<>`
}

func viaForeignCall(name string) {
	os.WriteFile(filepath.Clean(name), nil, 0o600) // want `<clean>`
}

func viaFuncValue(root, name string, f func(string, string) string) {
	os.WriteFile(f(root, name), nil, 0o600) // want `<>`
}

func dirSixDeep(root, name string) {
	p := filepath.Join(root, name)
	os.Mkdir(filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(p)))))), 0o700) // want `<joins>`
}

func dirSevenDeep(root, name string) {
	p := filepath.Join(root, name)
	os.Mkdir(filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(p))))))), 0o700) // want `<>`
}

func (s *store) locate(name string) (string, error) {
	real, err := filepath.EvalSymlinks(filepath.Join(s.root, name))
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(real, s.root+string(filepath.Separator)) {
		return "", errors.New("escapes the root")
	}
	return real, nil
}

func refuseLink(p string) error {
	info, err := os.Lstat(p)
	if err == nil && info.Mode()&os.ModeSymlink != 0 {
		return errors.New("is a symlink")
	}
	return err
}

func vetted(root, name string) (string, error) {
	p := filepath.Join(root, name)
	if err := refuseLink(p); err != nil {
		return "", err
	}
	return p, nil
}

func early(root, name string) string {
	if name == "" {
		return ""
	}
	return filepath.Join(root, name)
}

func (s *store) viaResolvingMethod(name string) {
	p, _ := s.locate(name)
	os.WriteFile(p, nil, 0o600) // want `<>`
}

func viaGuardingHelper(root, name string) {
	p, _ := vetted(root, name)
	os.WriteFile(p, nil, 0o600) // want `<>`
}

func viaEarlyReturnHelper(root, name string) {
	os.WriteFile(early(root, name), nil, 0o600) // want `<joins>`
}
