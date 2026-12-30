// Package bare pins what a sink report sees with no function index, no
// local bindings and no helper table: only a path spelled at the sink,
// from the declared parameters.
package bare

import (
	"os"
	"path/filepath"
)

func removeAt(p string) error { return os.Remove(p) } // want `^sink helper$`

func removeVia(p string) error { return removeAt(p) }

func removeFixed() error { return os.Remove("fixed") }

func inline(root, name string) error {
	return os.Remove(filepath.Join(root, name)) // want `^escapes$`
}

func throughLocal(root, name string) error {
	p := filepath.Join(root, name)
	return os.Remove(p)
}

func throughHelper(root, name string) error {
	return removeAt(filepath.Join(root, name))
}

func closureParam(root string) func(string) error {
	return func(name string) error {
		return os.Remove(filepath.Join(root, name))
	}
}
