package project

import (
	"go/build"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// FirstGoPackageName returns the first package clause in dir's non-test Go files, by file name.
func FirstGoPackageName(dir, skipName string) (string, bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", false, err
	}
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() || n == skipName || !IsNonTestGoFile(n) {
			continue
		}
		f, perr := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, n), nil, parser.PackageClauseOnly)
		if perr == nil && f.Name != nil {
			return f.Name.Name, true, nil
		}
	}
	return "", false, nil
}

// IsNonTestGoFile reports whether name is eligible for Go source discovery.
func IsNonTestGoFile(name string) bool {
	return strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") &&
		!strings.HasPrefix(name, ".") && !strings.HasPrefix(name, "_")
}

func BuiltOnEverySystem(name string) bool {
	noSystem := build.Context{GOOS: "none", GOARCH: "none", Compiler: "gc", OpenFile: func(string) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("package p\n")), nil
	}}
	match, err := noSystem.MatchFile("", name)
	return err == nil && match && IsNonTestGoFile(name)
}
