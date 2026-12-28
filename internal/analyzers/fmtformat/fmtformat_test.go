package fmtformat_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/analyzers/fmtformat"
	"golang.org/x/tools/go/analysis/analysistest"
)

func TestFmtFormat(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), fmtformat.Analyzer, "a", "n")
}

func TestDeeplyNestedLiteralsAreWalkedOnce(t *testing.T) {
	const depth = 60
	nest := func(open, close, inner string) string {
		return strings.Repeat(open, depth) + inner + strings.Repeat(close, depth)
	}
	src := `package nested

import (
	"fmt"
	"net/url"
)

func clean() string { return ` + nest("func() string { return ", " }()", `"plain %s"`) + ` }

func assigned() string { return ` + nest("func() string { p := ", "; return p }()", `"plain %s"`) + ` }

func encoded(q string) string { return ` + nest("func() string { return ", " }()", "url.QueryEscape(q)") + ` }

func sink(q string) {
	_ = fmt.Sprintf(clean(), "ok")
	_ = fmt.Sprintf(assigned(), "ok")
	_ = fmt.Sprintf(encoded(q), 1) // want ` + "`URL-encoded value`" + `
}
`
	dir := t.TempDir()
	pkg := filepath.Join(dir, "src", "nested")
	if err := os.MkdirAll(pkg, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg, "nested.go"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	analysistest.Run(t, dir, fmtformat.Analyzer, "nested")
}
