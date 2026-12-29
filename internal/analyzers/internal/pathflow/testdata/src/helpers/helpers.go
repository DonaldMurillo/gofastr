// Package helpers pins how a sink is followed through same-package
// helpers: the parameter a helper writes through is a sink of its
// callers, unless the helper resolves the path itself.
package helpers

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

var errEscape = errors.New("escapes the root")

const sep = string(filepath.Separator)

type store struct{ root string }

func writeAt(p string, data []byte) error { return os.WriteFile(p, data, 0o600) }

func writeVia(mode int, p string) error { return writeAt(p, nil) }

func writeGeneric[T any](p string, v T) error { return os.WriteFile(p, nil, 0o600) }

func (s *store) put(p string) error { return os.WriteFile(p, nil, 0o600) }

func makeThenWrite(p string) error {
	if err := os.Mkdir(p, 0o700); err != nil {
		return err
	}
	return os.WriteFile(p, nil, 0o600)
}

func writeThenMake(p string) error {
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		return err
	}
	return os.Mkdir(p, 0o700)
}

func writeChecked(p string) error {
	info, err := os.Lstat(p)
	if err == nil && info.Mode()&os.ModeSymlink != 0 {
		return errEscape
	}
	return os.WriteFile(p, nil, 0o600)
}

func writeFixed() error { return os.WriteFile("fixed", nil, 0o600) }

func writeLocal(n int) error {
	p := filepath.Join("spool", "fixed")
	return os.WriteFile(p, nil, 0o600)
}

func direct(root, name string) error {
	return os.Remove(filepath.Join(root, name)) // want `^escapes$`
}

func directConst(root string) error {
	return os.Remove(filepath.Join(root, "fixed"))
}

func throughHelper(root, name string) error {
	return writeAt(filepath.Join(root, name), nil) // want `^escapes \(the write happens in writeAt\)$`
}

func throughTwoHelpers(root, name string) error {
	return writeVia(0, filepath.Join(root, name)) // want `^escapes \(the write happens in writeVia\)$`
}

func throughGeneric(root, name string) error {
	return writeGeneric(filepath.Join(root, name), 1) // want `^escapes \(the write happens in writeGeneric\)$`
}

func (s *store) throughMethod(name string) error {
	return s.put(filepath.Join(s.root, name)) // want `^escapes \(the write happens in put\)$`
}

func throughCheckedHelper(root, name string) error {
	return writeChecked(filepath.Join(root, name))
}

func throughParamlessHelper(root, name string) error {
	return writeFixed()
}

func helperOtherArgument(root, name string) error {
	return writeVia(len(filepath.Join(root, name)), "fixed")
}

func containedCaller(root, name string) error {
	real, _ := filepath.EvalSymlinks(filepath.Join(root, name))
	if !strings.HasPrefix(real, root+sep) {
		return errEscape
	}
	return writeAt(real, nil)
}

func leafCheckedCaller(root, name string) error {
	p := filepath.Join(root, name)
	info, err := os.Lstat(p)
	if err == nil && info.Mode()&os.ModeSymlink != 0 {
		return errEscape
	}
	return writeAt(p, nil)
}

func leafCheckBeforeMkdirHelper(root, name string) error {
	p := filepath.Join(root, name)
	info, err := os.Lstat(p)
	if err == nil && info.Mode()&os.ModeSymlink != 0 {
		return errEscape
	}
	return makeThenWrite(p) // want `^escapes \(the write happens in makeThenWrite\)$`
}

func leafCheckBeforeWriteThenMake(root, name string) error {
	p := filepath.Join(root, name)
	info, err := os.Lstat(p)
	if err == nil && info.Mode()&os.ModeSymlink != 0 {
		return errEscape
	}
	return writeThenMake(p) // want `^escapes \(the write happens in writeThenMake\)$`
}

func foreignCallee(root, name string) string {
	return strings.TrimSpace(filepath.Join(root, name))
}
