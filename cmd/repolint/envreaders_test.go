package main

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const getenvX = "package p\n\nimport \"os\"\n\nfunc Read() string { return os.Getenv(\"GOFASTR_X\") }\n"

func envFindings(t *testing.T, files map[string]string) []string {
	t.Helper()
	root := t.TempDir()
	writeTestFile(t, root, "go.mod", "module example.test/m\n")
	for _, rel := range slices.Sorted(maps.Keys(files)) {
		writeTestFile(t, root, filepath.FromSlash(rel), files[rel])
	}
	findings, err := lintEnvReaders(root)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range findings {
		if f.Rule != "env-second-reader" || !strings.Contains(f.Message, "GOFASTR_X") {
			t.Errorf("unexpected finding %+v", f)
		}
		out = append(out, fmt.Sprintf("%s:%d", f.File, f.Line))
	}
	slices.Sort(out)
	return out
}

func TestSecondEnvReader(t *testing.T) {
	for name, tc := range map[string]struct {
		second string
		want   []string
	}{
		"literal":                 {getenvX, []string{"b/b.go:5"}},
		"LookupEnv":               {"package b\n\nimport \"os\"\n\nvar x, _ = os.LookupEnv(\"GOFASTR_X\")\n", []string{"b/b.go:5"}},
		"renamed os":              {"package b\n\nimport env \"os\"\n\nvar x = env.Getenv(\"GOFASTR_X\")\n", []string{"b/b.go:5"}},
		"own constant":            {"package b\n\nimport \"os\"\n\nconst name = \"GOFASTR_X\"\n\nvar x = os.Getenv(name)\n", []string{"b/b.go:7"}},
		"far constant":            {"package b\n\nimport (\n\t\"os\"\n\n\t\"example.test/m/names\"\n)\n\nvar x = os.Getenv(names.X)\n", []string{"b/b.go:9"}},
		"constant of a constant":  {"package b\n\nimport \"os\"\n\nconst alias = original\nconst original = \"GOFASTR_X\"\n\nvar x = os.Getenv(alias)\n", []string{"b/b.go:8"}},
		"far constant renamed":    {"package b\n\nimport (\n\t\"os\"\n\n\t\"example.test/m/names\"\n)\n\nconst x = names.X\n\nvar y = os.Getenv(x)\n", []string{"b/b.go:11"}},
		"owner's name renamed":    {"package b\n\nimport \"example.test/m/a\"\n\nconst x = a.X\n\nvar y = a.Get(x)\n", nil},
		"constants in a ring":     {"package b\n\nimport \"os\"\n\nconst x = y\nconst y = x\n\nvar z = os.Getenv(x)\n", nil},
		"helper":                  {"package b\n\nimport \"example.test/m/names\"\n\nvar x = names.Bool(\"GOFASTR_X\")\n", []string{"b/b.go:5"}},
		"helper's":                {"package b\n\nimport \"example.test/m/names\"\n\nvar x = names.On(1, names.X)\n", []string{"b/b.go:5"}},
		"loop":                    {"package b\n\nimport \"os\"\n\nfunc f() {\n\tfor _, k := range []string{\"GOFASTR_Z\", \"GOFASTR_X\"} {\n\t\tos.Getenv(k)\n\t}\n}\n", []string{"b/b.go:7"}},
		"list":                    {"package b\n\nimport (\n\t\"os\"\n\n\t\"example.test/m/names\"\n)\n\nvar keys = []string{names.X}\n\nfunc f() {\n\tfor _, k := range keys {\n\t\tos.Getenv(k)\n\t}\n}\n", []string{"b/b.go:13"}},
		"variadic":                {"package b\n\nimport \"example.test/m/names\"\n\nvar x = names.First(\"GOFASTR_Z\", names.X)\n", []string{"b/b.go:5"}},
		"spread list":             {"package b\n\nimport \"example.test/m/names\"\n\nvar keys = []string{names.X}\n\nvar x = names.First(keys...)\n", []string{"b/b.go:7"}},
		"its owner's reader":      {"package b\n\nimport \"example.test/m/a\"\n\nvar x = a.Get(a.X)\n", nil},
		"other setting":           {strings.ReplaceAll(getenvX, "GOFASTR_X", "GOFASTR_Y"), nil},
		"only a write":            {"package b\n\nimport \"os\"\n\nfunc init() { os.Setenv(\"GOFASTR_X\", \"1\") }\n", nil},
		"two locals of one name":  {"package b\n\nimport \"os\"\n\nfunc f() string {\n\tconst key = \"GOFASTR_Z\"\n\treturn os.Getenv(key)\n}\n\nfunc g() string {\n\tconst key = \"GOFASTR_X\"\n\treturn key\n}\n", nil},
		"a local constant":        {"package b\n\nimport \"os\"\n\nfunc f() string {\n\tconst key = \"GOFASTR_X\"\n\treturn os.Getenv(key)\n}\n\nfunc g() string {\n\tconst key = \"GOFASTR_Z\"\n\treturn key\n}\n", []string{"b/b.go:7"}},
		"a local in a list":       {"package b\n\nimport \"os\"\n\nfunc f() {\n\tkey := \"GOFASTR_X\"\n\tfor _, k := range []string{key} {\n\t\tos.Getenv(k)\n\t}\n}\n", []string{"b/b.go:8"}},
		"after its loop":          {"package b\n\nimport \"os\"\n\nconst key = \"GOFASTR_Z\"\n\nfunc f() string {\n\tfor _, key := range []string{\"GOFASTR_X\"} {\n\t\t_ = key\n\t}\n\treturn os.Getenv(key)\n}\n", nil},
		"after an inner loop":     {"package b\n\nimport \"os\"\n\nfunc f() {\n\tfor _, k := range []string{\"GOFASTR_X\"} {\n\t\tfor _, k := range []string{\"GOFASTR_Z\"} {\n\t\t\t_ = k\n\t\t}\n\t\tos.Getenv(k)\n\t}\n}\n", []string{"b/b.go:10"}},
		"a parameter of its name": {"package b\n\nimport \"os\"\n\nconst key = \"GOFASTR_X\"\n\nfunc f(key string) string { return os.Getenv(key) }\n", nil},
		"a closure's own name":    {"package b\n\nimport \"os\"\n\nconst key = \"GOFASTR_X\"\n\nfunc f() any {\n\treturn func(key string) string { return os.Getenv(key) }\n}\n", nil},
		"a closure in a name":     {"package b\n\nimport \"os\"\n\nconst key = \"GOFASTR_X\"\n\nfunc f() any {\n\tread := func(key string) string { return os.Getenv(key) }\n\treturn read\n}\n", nil},
		"into its own name":       {"package b\n\nimport \"os\"\n\nconst key = \"GOFASTR_X\"\n\nfunc f() string {\n\tkey := os.Getenv(key)\n\treturn key\n}\n", []string{"b/b.go:8"}},
		"helper's second":         {"package b\n\nimport \"example.test/m/names\"\n\nvar x = names.Both(\"GOFASTR_Z\", \"GOFASTR_X\")\n", []string{"b/b.go:5"}},
		"an index assigned to":    {"package b\n\nimport \"os\"\n\nvar m = map[string]int{}\n\nfunc f() { m[os.Getenv(\"GOFASTR_X\")] = 1 }\n", []string{"b/b.go:7"}},
		"an index ranged into":    {"package b\n\nimport \"os\"\n\nvar m = map[string]int{}\n\nfunc f() {\n\tfor m[os.Getenv(\"GOFASTR_X\")] = range 3 {\n\t}\n}\n", []string{"b/b.go:8"}},
		"a helper's name reused":  {"package b\n\nimport \"os\"\n\nfunc read(key string) string { return os.Getenv(key) }\n\nfunc f(read func(string) string) string { return read(\"GOFASTR_X\") }\n", nil},
		"a package's name reused": {"package b\n\nimport \"example.test/m/names\"\n\nvar _ = names.X\n\nfunc f(names interface{ Bool(string) bool }) bool { return names.Bool(\"GOFASTR_X\") }\n", nil},
		"only a name":             {"package b\n\nvar secrets = map[string]bool{\"GOFASTR_X\": true}\n", nil},
	} {
		got := envFindings(t, map[string]string{
			"a/a.go": getenvX + "\nconst X = \"GOFASTR_X\"\n\nfunc Get(key string) string { return os.Getenv(key) }\n",
			"b/b.go": tc.second,
			"names/names.go": "package names\n\nimport \"os\"\n\nconst X = \"GOFASTR_X\"\n\n" +
				"func On(_ int, key string) bool { return Bool(key) }\n\n" +
				"func First(keys ...string) string {\n\tfor _, key := range keys {\n\t\tif v := os.Getenv(key); v != \"\" {\n\t\t\treturn v\n\t\t}\n\t}\n\treturn \"\"\n}\n\nfunc Bool(key string) bool { return os.Getenv(key) == \"1\" }\n\nfunc Both(a, b string) string { return os.Getenv(a) + os.Getenv(b) }\n",
		})
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}
}

func TestEnvReadersOfOnePackageAreOneReader(t *testing.T) {
	if got := envFindings(t, map[string]string{"a/unix.go": getenvX, "a/windows.go": getenvX}); got != nil {
		t.Errorf("got %v, want none", got)
	}
}

func TestEnvReadersArePerProgram(t *testing.T) {
	for name, tc := range map[string]struct {
		files, want []string
	}{
		"two apps":                             {[]string{"examples/one/main.go", "internal/testapps/two/main.go"}, nil},
		"two packages of one app":              {[]string{"examples/one/a/a.go", "examples/one/b/b.go"}, []string{"examples/one/b/b.go:5"}},
		"an app and a later framework package": {[]string{"examples/one/main.go", "framework/x.go"}, []string{"examples/one/main.go:5"}},
	} {
		files := map[string]string{}
		for _, f := range tc.files {
			files[f] = getenvX
		}
		if got := envFindings(t, files); !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}
}

func TestEnvReadersSkipWhatDoesNotShip(t *testing.T) {
	for _, second := range []string{"b/b_test.go", "b/testdata/src/b.go", "tmp/b.go", "_scratch/b.go"} {
		if got := envFindings(t, map[string]string{"a/a.go": getenvX, second: getenvX}); got != nil {
			t.Errorf("%s: got %v, want none", second, got)
		}
	}
	if got := envFindings(t, map[string]string{"a/a.go": getenvX, "nested/go.mod": "module other\n", "nested/b.go": getenvX}); got != nil {
		t.Errorf("nested module: got %v, want none", got)
	}
}

func TestLintRepoReportsASecondEnvReader(t *testing.T) {
	t.Parallel()
	root := writeRepo(t, "a/a.go", getenvX)
	writeTestFile(t, root, filepath.FromSlash("b/b.go"), getenvX)
	findings, err := lintRepo(root)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(findings, func(f finding) bool { return f.Rule == "env-second-reader" && f.File == "b/b.go" }) {
		t.Errorf("lintRepo misses the second reader: %v", findings)
	}
}
