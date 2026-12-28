package main

import (
	"bytes"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

const (
	maxTestFilesPerPkg  = 4
	smallTestFileLines  = 150
	mergeableSuiteLines = 600
)

var osArchTestSuffix = regexp.MustCompile(`_(linux|darwin|windows|unix|bsd|freebsd|openbsd|netbsd|amd64|arm64|386|wasm)_test\.go$`)

type testFileInfo struct {
	name  string
	lines int
}

type pkgTestBucket struct {
	total  int
	groups map[string][]testFileInfo
}

func lintTestFileSprawl(root string) ([]finding, error) {
	buckets, err := collectTestBuckets(root)
	if err != nil {
		return nil, err
	}
	var out []finding
	dirs := make([]string, 0, len(buckets))
	for d := range buckets {
		dirs = append(dirs, d)
	}
	slices.Sort(dirs)
	for _, dir := range dirs {
		out = append(out, checkPkgTestSprawl(dir, buckets[dir])...)
	}
	return out, nil
}

func collectTestBuckets(root string) (map[string]*pkgTestBucket, error) {
	buckets := map[string]*pkgTestBucket{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skipTestSprawlDir(d.Name(), p == root) {
				return fs.SkipDir
			}
			return nil
		}
		return recordTestFile(root, p, d.Name(), buckets)
	})
	return buckets, err
}

func skipTestSprawlDir(name string, isRoot bool) bool {
	if isRoot {
		return false
	}
	return shouldSkipDir(name, false) || name == "testdata" || strings.HasPrefix(name, "_")
}

func recordTestFile(root, full, name string, buckets map[string]*pkgTestBucket) error {
	if !strings.HasSuffix(name, "_test.go") || name == "primitives_imports_test.go" {
		return nil
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return err
	}
	if contracts.IsGeneratedSource(data) {
		return nil
	}
	dir := relSlashDir(root, full)
	b := buckets[dir]
	if b == nil {
		b = &pkgTestBucket{groups: map[string][]testFileInfo{}}
		buckets[dir] = b
	}
	b.total++
	if isConstrainedTestFile(name, data) {
		return nil
	}
	if pkg := testPackageName(full, data); pkg != "" {
		b.groups[pkg] = append(b.groups[pkg], testFileInfo{name: name, lines: countLines(data)})
	}
	return nil
}

func relSlashDir(root, full string) string {
	rel, err := filepath.Rel(root, filepath.Dir(full))
	if err != nil {
		return filepath.ToSlash(filepath.Dir(full))
	}
	return filepath.ToSlash(rel)
}

func isConstrainedTestFile(name string, data []byte) bool {
	if osArchTestSuffix.MatchString(name) {
		return true
	}
	head := data[:min(len(data), 512)]
	return bytes.Contains(head, []byte("//go:build")) || bytes.Contains(head, []byte("// +build"))
}

func testPackageName(full string, data []byte) string {
	f, err := parser.ParseFile(token.NewFileSet(), full, data, parser.PackageClauseOnly)
	if err != nil || f.Name == nil {
		return ""
	}
	return f.Name.Name
}

func countLines(data []byte) int {
	if len(data) == 0 {
		return 0
	}
	n := bytes.Count(data, []byte("\n"))
	if data[len(data)-1] != '\n' {
		n++
	}
	return n
}

func checkPkgTestSprawl(dir string, b *pkgTestBucket) []finding {
	var out []finding
	limit := maxTestFilesPerPkg
	if base, ok := testFileCapBaseline[dir]; ok {
		limit = base
	}
	if b.total > limit {
		out = append(out, finding{
			File: dir,
			Line: 1,
			Rule: "test-file-sprawl",
			Message: fmt.Sprintf("has %d *_test.go files (max %d): append to an existing test suite instead of spawning a new file",
				b.total, limit),
		})
	}
	pkgs := make([]string, 0, len(b.groups))
	for pkg := range b.groups {
		pkgs = append(pkgs, pkg)
	}
	slices.Sort(pkgs)
	for _, pkg := range pkgs {
		if f, ok := checkSmallSiblingSprawl(dir, pkg, b.groups[pkg]); ok {
			out = append(out, f)
		}
	}
	return out
}

func checkSmallSiblingSprawl(dir, pkg string, files []testFileInfo) (finding, bool) {
	if len(files) < 2 {
		return finding{}, false
	}
	mergeable := countMergeableSmall(files)
	limit := smallTestSiblingBaseline[dir+":"+pkg]
	if mergeable <= limit {
		return finding{}, false
	}
	return finding{
		File: dir,
		Line: 1,
		Rule: "test-file-sprawl",
		Message: fmt.Sprintf("package %s has %d small (<%d-line) *_test.go file(s) that fit inside a sibling suite (max %d): append to the existing test file instead of creating a new one",
			pkg, mergeable, smallTestFileLines, limit),
	}, true
}

func countMergeableSmall(files []testFileInfo) int {
	n := 0
	for i, f := range files {
		if f.lines < smallTestFileLines && hasMergeableSibling(files, i) {
			n++
		}
	}
	return n
}

func hasMergeableSibling(files []testFileInfo, idx int) bool {
	for j, other := range files {
		if j != idx && other.lines+files[idx].lines <= mergeableSuiteLines {
			return true
		}
	}
	return false
}

var testFileCapBaseline = map[string]int{
	"battery/admin":                              5,
	"battery/auth":                               22,
	"battery/desktop":                            11,
	"battery/desktop/internal/ffi":               6,
	"battery/desktop/internal/objc":              5,
	"battery/desktop/internal/update":            6,
	"battery/desktop/linux":                      17,
	"battery/localfirst":                         5,
	"battery/print/chromepdf":                    9,
	"battery/queue":                              8,
	"battery/semantic":                           8,
	"battery/telemetry":                          5,
	"battery/telemetry/telemetryui":              6,
	"cmd/affected":                               6,
	"cmd/check-embed/embedcheck":                 13,
	"cmd/gofastr":                                14,
	"cmd/gofastr/internal/appgen":                42,
	"cmd/gofastr/internal/appspec":               11,
	"cmd/gofastr/internal/auditcmd":              6,
	"cmd/gofastr/internal/deploycmd":             6,
	"cmd/gofastr/internal/devcmd":                6,
	"cmd/gofastr/internal/initcmd":               5,
	"cmd/gofastr/internal/packcmd":               6,
	"cmd/gofastr/internal/verifycmd":             6,
	"cmd/mutate":                                 5,
	"cmd/primitives":                             9,
	"cmd/repolint":                               7,
	"core-ui/app":                                6,
	"core-ui/runtime":                            27,
	"core/a2a":                                   9,
	"core/i18n":                                  5,
	"core/mcp":                                   6,
	"core/middleware":                            5,
	"core/static":                                6,
	"core/stream":                                6,
	"evals/backend-adoption/internal/evalrunner": 7,
	"evals/ui-quality/internal/evalrunner":       11,
	"evals/upgrade-fixtures":                     8,
	"examples":                                   5,
	"examples/meridian":                          8,
	"examples/site":                              23,
	"examples/teamwork":                          5,
	"framework":                                  43,
	"framework/contracts/analyzers":              11,
	"framework/crud":                             18,
	"framework/docs":                             7,
	"framework/entityui":                         5,
	"framework/headless":                         15,
	"framework/migrate":                          7,
	"framework/outbox":                           5,
	"framework/static":                           5,
	"framework/ui":                               27,
	"framework/uihost":                           18,
	"framework/uihost/uinoderender":              5,
	"internal/dsnredact":                         6,
	"internal/fileperm":                          6,
	"internal/primitives":                        7,
	"internal/testapps/ecommerce/app":            8,
	"internal/testapps/webmcp-remote-assist":     5,
	"internal/upgrade":                           7,
	"internal/upgrade/scan":                      27,
	"kiln/integration":                           6,
	"sqlite/stdlib":                              5,
}

var smallTestSiblingBaseline = map[string]int{
	"battery/desktop/appstate:appstate":                     1,
	"battery/mdns:mdns":                                     2,
	"battery/print/chromepdf:chromepdf":                     3,
	"battery/telemetry/telemetryui:telemetryui":             1,
	"benchmarks/apps:apps_test":                             2,
	"cmd/affected:main":                                     3,
	"cmd/bench-resources:main":                              3,
	"cmd/check-embed/embedcheck:embedcheck":                 10,
	"cmd/gofastr/internal/appgen:appgen":                    8,
	"cmd/gofastr/internal/appspec:appspec":                  2,
	"cmd/gofastr/internal/auditcmd:auditcmd":                3,
	"cmd/gofastr/internal/cli:cli":                          1,
	"cmd/gofastr/internal/clitest:clitest":                  1,
	"cmd/gofastr/internal/deploycmd:deploycmd":              4,
	"cmd/gofastr/internal/devtoolscmd:devtoolscmd":          1,
	"cmd/gofastr/internal/exportcmd:exportcmd":              1,
	"cmd/gofastr/internal/gates:gates":                      3,
	"cmd/gofastr/internal/projectfs:projectfs":              1,
	"cmd/gofastr/internal/telemetrycmd:telemetrycmd":        1,
	"cmd/gofastr/internal/testcmd:testcmd":                  2,
	"cmd/gofastr/internal/unmountcmd:unmountcmd":            2,
	"cmd/gofastr/internal/verifycmd:verifycmd":              1,
	"cmd/mutate:main":                                       1,
	"cmd/primitives:main":                                   2,
	"core-ui/node:node":                                     2,
	"core-ui/runtime:runtime":                               1,
	"core-ui/runtime/internal/treegate:treegate":            1,
	"core-ui/runtime/minify:minify":                         2,
	"core-ui/widget/theme:theme_test":                       2,
	"core/i18n:i18n":                                        1,
	"core/unmounted:unmounted":                              2,
	"evals/backend-adoption/internal/evalrunner:evalrunner": 6,
	"evals/internal/childenv:childenv":                      2,
	"evals/ui-quality/internal/evalrunner:evalrunner":       9,
	"evals/upgrade-fixtures:upgradefixtures":                1,
	"examples/ai-desktop:main":                              4,
	"examples/extension-lab:main":                           1,
	"examples/meridian:main":                                2,
	"examples/site:main":                                    5,
	"examples/teamwork:main":                                1,
	"framework/contracts/analyzers:analyzers_test":          1,
	"framework/crud:crud":                                   1,
	"framework/docs:docs":                                   3,
	"framework/docs/mcptools:mcptools":                      1,
	"framework/experimental/webmcp:webmcp":                  1,
	"framework/headless:headless":                           2,
	"framework/internal/testdb:testdb":                      1,
	"framework/localapp:localapp":                           1,
	"framework/processmoduletest:processmoduletest":         1,
	"framework/tenant:tenant":                               1,
	"framework/testkit:testkit_test":                        1,
	"framework/testkit/cssweight:cssweight":                 2,
	"framework/ui:ui":                                       1,
	"framework/ui/icons:icons":                              2,
	"framework/ui/icons/internal/generate:main":             1,
	"framework/ui/internal/treegate:treegate":               2,
	"framework/ui/theme:theme":                              1,
	"framework/uihost:uihost":                               1,
	"framework/uihost/uinoderender:uinoderender":            1,
	"internal/analyzers/controlbytes:controlbytes_test":     2,
	"internal/analyzers/internal/astx:astx_test":            2,
	"internal/analyzers/suite:suite":                        1,
	"internal/astbase:astbase":                              2,
	"internal/clientip:clientip":                            1,
	"internal/codeaudit:codeaudit":                          1,
	"internal/dsnredact:dsnredact":                          4,
	"internal/linuxbundle:linuxbundle_test":                 1,
	"internal/mediatype:mediatype":                          3,
	"internal/primitives:primitives":                        4,
	"internal/sourcewalk:sourcewalk":                        1,
	"internal/testapps/ecommerce:ecommerce_test":            1,
	"internal/testapps/ecommerce/app:main":                  2,
	"internal/testapps/hn:main":                             1,
	"internal/testapps/layoutlab:main":                      2,
	"internal/testinputs:testinputs":                        1,
	"internal/upgrade:upgrade":                              5,
	"internal/upgrade/scan:scan":                            15,
	"internal/wasmhost:wasmhost_test":                       1,
	"kiln/acp:acp_test":                                     1,
	"kiln/agent:agent_test":                                 2,
	"kiln/integration:integration_test":                     1,
	"stability:stability":                                   1,
}
