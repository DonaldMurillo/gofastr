package verifycmd

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/codegen"
	"github.com/DonaldMurillo/gofastr/core/settings"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

const twoFixableRules = `package main

import (
	"net/http"

	"github.com/DonaldMurillo/gofastr/core/router"
)

func wire(r *router.Router) {
	r.Handle("post", "/orders", nil)
}

func login(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: "sid", Value: "x"})
}
`

func TestBaselineJSONKeepsNotices(t *testing.T) {
	output, code := captureVerify(t, []string{"--root", unguardedModule(t), "--no-vet", "--json", "--baseline-write", "--changed"})
	var doc struct {
		Notices []string `json:"notices"`
	}
	if err := json.Unmarshal([]byte(output), &doc); err != nil || code != 0 {
		t.Fatalf("exit=%d err=%v stdout=%s", code, err, output)
	}
	if !strings.Contains(strings.Join(doc.Notices, "\n"), "not a git repository") {
		t.Fatalf("baseline document lost notices: %s", output)
	}
}

func TestBaselineSARIFRefusesBeforeWrites(t *testing.T) {
	for _, jsonMode := range []bool{false, true} {
		dir := unguardedModule(t)
		sarif := filepath.Join(dir, "scan.sarif")
		args := []string{"--root", dir, "--no-vet", "--fix", "--baseline-write", "--sarif", sarif}
		if jsonMode {
			args = append(args, "--json")
		}
		output, code := captureVerify(t, args)
		if code != 2 || (jsonMode && !json.Valid([]byte(output))) {
			t.Errorf("jsonMode=%v exit=%d output=%s", jsonMode, code, output)
		}
		for _, path := range []string{sarif, filepath.Join(dir, contracts.BaselineFileName)} {
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Errorf("refused invocation wrote %s: %v", path, err)
			}
		}
	}
}

func diffGoldenLines(t *testing.T, path, got, want string) {
	t.Helper()
	gotLines, wantLines := strings.Split(got, "\n"), strings.Split(want, "\n")
	for i := 0; i < len(gotLines) && i < len(wantLines); i++ {
		if gotLines[i] != wantLines[i] {
			t.Fatalf("catalog output drifted from %s at line %d:\n got: %q\nwant: %q", path, i+1, gotLines[i], wantLines[i])
		}
	}
	t.Fatalf("catalog output drifted from %s: %d lines, want %d", path, len(gotLines), len(wantLines))
}

func TestVerifyCatalogOutputMatchesGolden(t *testing.T) {
	oldTTY := cli.StdoutIsTTY
	cli.StdoutIsTTY = false
	t.Cleanup(func() { cli.StdoutIsTTY = oldTTY })
	var b strings.Builder
	capture := func(args ...string) {
		out, code := captureVerify(t, args)
		if code != 0 {
			t.Fatalf("verify %v: exit=%d\n%s", args, code, out)
		}
		b.WriteString("=== gofastr verify " + strings.Join(args, " ") + "\n" + out + "\n")
	}
	capture("--list")
	capture("--list", "--json")
	for _, r := range contracts.AllRules() {
		capture("--explain", r.ID)
		capture("--explain", r.ID, "--json")
	}
	path, got := filepath.Join("testdata", "catalog.golden"), b.String()
	if os.Getenv("GOFASTR_UPDATE_GOLDEN") != "" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading catalog golden: %v", err)
	}
	if got != string(want) {
		diffGoldenLines(t, path, got, string(want))
	}
}

func TestVerifyFlagErrorsAreJSON(t *testing.T) {
	for _, args := range [][]string{
		{"--json", "--nope"}, {"--unknown", "--json"}, {"--root", "--json"},
		{"--explain", "BOGUS", "--json"}, {"--json", "--explain", "GOFASTR100"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			output, code := captureVerify(t, args)
			var doc struct {
				Error string `json:"error"`
			}
			if err := json.Unmarshal([]byte(output), &doc); err != nil || doc.Error == "" || code != 2 {
				t.Fatalf("exit=%d err=%v stdout=%s", code, err, output)
			}
		})
	}
}

func TestVetFailureRootIsAbsolute(t *testing.T) {
	dir := clitest.WriteModule(t, map[string]string{"main.go": "package main\nfunc main() { missing() }\n"})
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	want := filepath.ToSlash(dir)
	for _, root := range []string{".", "./nested/.."} {
		output, code := captureVerify(t, []string{"--json", "--root", root})
		var doc struct {
			Root string `json:"root"`
		}
		if err := json.Unmarshal([]byte(output), &doc); err != nil || code != 1 || !filepath.IsAbs(doc.Root) || doc.Root != want {
			t.Fatalf("root=%q exit=%d got=%q want=%q err=%v", root, code, doc.Root, want, err)
		}
	}
}

func TestValuedFlagRefusesFlagValue(t *testing.T) {
	for _, flag := range []string{"--config", "--explain", "--sarif", "--analyzer", "--rule", "--root", "--baseline"} {
		t.Run(flag, func(t *testing.T) {
			for _, args := range [][]string{{flag, "--json"}, {flag}} {
				if _, err := parseVerifyArgs(args); err == nil || !strings.Contains(err.Error(), flag+" needs a value") {
					t.Fatalf("%v: err = %v", args, err)
				}
			}
		})
	}
}

func TestSarifPathBothForms(t *testing.T) {
	for _, args := range [][]string{{"--sarif", "out.sarif", "--json"}, {"--sarif=out.sarif", "--json"}} {
		if opts, err := parseVerifyArgs(args); err != nil || opts.sarifPath != "out.sarif" || !opts.json {
			t.Fatalf("%v: opts=%+v err=%v", args, opts, err)
		}
	}
}

func TestVerifyRuleFixLeavesOtherFixableRules(t *testing.T) {
	dir := clitest.WriteModule(t, map[string]string{"main.go": twoFixableRules})
	out, _ := captureVerify(t, []string{"--root", dir, "--no-vet", "--rule", contracts.RuleNonUppercaseVerb, "--fix"})
	body, err := os.ReadFile(filepath.Join(dir, "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"POST"`) || strings.Contains(string(body), "HttpOnly") {
		t.Fatalf("unexpected fix result:\n%s\n%s", out, body)
	}
}

func TestVerifyFixReportsTheReRun(t *testing.T) {
	dir := clitest.WriteModule(t, map[string]string{"main.go": twoFixableRules})
	out, code := captureVerify(t, []string{"--root", dir, "--no-vet", "--json", "--fix", "routing", "security"})
	var doc struct {
		Diagnostics []struct {
			Rule string `json:"rule"`
		} `json:"diagnostics"`
		Fixed []contracts.FixedDiagnostic `json:"fixed"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil || len(doc.Fixed) != 2 || len(doc.Diagnostics) != 0 || code != 0 {
		t.Fatalf("code=%d err=%v fixed=%d diags=%d out=%s", code, err, len(doc.Fixed), len(doc.Diagnostics), out)
	}
}

func TestVerifyFixReportsFindingsTheFixCaused(t *testing.T) {
	dir := clitest.WriteModule(t, map[string]string{"main.go": "package main\n\nimport \"github.com/DonaldMurillo/gofastr/core/router\"\n\nfunc wire(r *router.Router) {\n\tr.Handle(\"post\", \"/orders\", nil)\n\tr.Handle(\"POST\", \"/orders\", nil)\n}\n"})
	out, code := captureVerify(t, []string{"--root", dir, "--no-vet", "--json", "--fix", "routing"})
	var doc struct {
		Diagnostics []struct {
			Rule string `json:"rule"`
		} `json:"diagnostics"`
		Fixed []contracts.FixedDiagnostic `json:"fixed"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("stdout not JSON: %v\n%s", err, out)
	}
	if len(doc.Fixed) != 1 || doc.Fixed[0].Rule != contracts.RuleNonUppercaseVerb || len(doc.Diagnostics) != 1 || doc.Diagnostics[0].Rule != contracts.RuleDuplicateRoute || code == 0 {
		t.Fatalf("unexpected fix re-run result: code=%d fixed=%+v diags=%+v", code, doc.Fixed, doc.Diagnostics)
	}
}

func TestVerifyJSONCarriesInfoNotices(t *testing.T) {
	stamped, err := codegen.Stamp("app.go", "package main\n", codegen.Marker{Generator: "app", Kind: codegen.KindScaffold})
	if err != nil {
		t.Fatal(err)
	}
	out, _ := captureVerify(t, []string{"--root", clitest.WriteModule(t, map[string]string{"app.go": stamped}), "--no-vet", "--json"})
	var doc struct {
		Notices []string `json:"notices"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil || !strings.Contains(strings.Join(doc.Notices, "\n"), "Generated files: scaffold app") {
		t.Fatalf("notices=%q err=%v", doc.Notices, err)
	}
}

func TestParseVerifyArgsCapabilityBeatsADirectory(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("routing", 0o700); err != nil {
		t.Fatal(err)
	}
	if opts, err := parseVerifyArgs([]string{"routing"}); err != nil || opts.root != "." || len(opts.capabilities) != 1 {
		t.Errorf("opts=%+v err=%v", opts, err)
	}
}

func TestScanProvenanceNormalizesRoot(t *testing.T) {
	root := t.TempDir()
	stamped, err := codegen.Stamp("app.go", "package app\n", codegen.Marker{Generator: "app", Kind: codegen.KindScaffold, Version: "v0.92.0"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, ".app"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{root, filepath.Join(root, ".app")} {
		if err := os.WriteFile(filepath.Join(dir, "app.go"), []byte(stamped), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(root)
	for _, spelling := range []string{".", "./", ".app/"} {
		if entries, err := ScanProvenance(spelling); err != nil || len(entries) != 1 || entries[0].Path != "app.go" || entries[0].Edited {
			t.Errorf("root=%q entries=%v err=%v", spelling, entries, err)
		}
	}
}

func writeStampedFile(t *testing.T, dir, rel, content string, m codegen.Marker) {
	t.Helper()
	stamped, err := codegen.Stamp(rel, content, m)
	if err != nil {
		t.Fatal(err)
	}
	full := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(stamped), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReportProvenance(t *testing.T) {
	dir := t.TempDir()
	writeStampedFile(t, dir, "app.go", "package main\n", codegen.Marker{Generator: "app", Kind: codegen.KindScaffold, Version: "v0.92.0"})
	writeStampedFile(t, dir, "ui/a_style.gen.go", "package ui\n", codegen.Marker{Generator: "styles", Kind: codegen.KindDerived})
	writeStampedFile(t, dir, "testdata/skip.go", "package skip\n", codegen.Marker{Generator: "app", Kind: codegen.KindScaffold})
	for _, rel := range []string{"app.go", "ui/a_style.gen.go"} {
		f, err := os.OpenFile(filepath.Join(dir, rel), os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString("// edit\n")
		f.Close()
	}
	var notes, warns []string
	reportProvenance(dir,
		func(f string, a ...any) { notes = append(notes, strings.TrimSpace(fmt.Sprintf(f, a...))) },
		func(f string, a ...any) { warns = append(warns, strings.TrimSpace(fmt.Sprintf(f, a...))) })
	if len(notes) != 1 || notes[0] != "Generated files: derived styles: 1, scaffold app v0.92.0: 1; 1 scaffold file(s) edited since, which is expected: they are yours" {
		t.Fatalf("notes = %q", notes)
	}
	if len(warns) != 1 || !strings.HasPrefix(warns[0], "ui/a_style.gen.go was edited since `gofastr generate styles`") {
		t.Fatalf("warns = %q", warns)
	}
}

func TestScanProvenanceSkipsFilesOverTheSizeLimit(t *testing.T) {
	root := t.TempDir()
	m := codegen.Marker{Generator: "app", Kind: codegen.KindDerived, Version: "v0.92.0"}
	for name, size := range map[string]int{"at.go": provenanceMaxBytes, "over.go": provenanceMaxBytes + 1} {
		stamped, err := codegen.Stamp(name, "package app\n", m)
		if err != nil {
			t.Fatal(err)
		}
		body := stamped + "//" + strings.Repeat("x", size-len(stamped)-3) + "\n"
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	found, err := ScanProvenance(root)
	if err != nil || len(found) != 1 || found[0].Path != "at.go" {
		t.Fatalf("scanned %v (err=%v), want only at.go", found, err)
	}
}

func TestProvenanceSkipsBuildOutput(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"dist", "bin", "build", "tmp", "vendor", "node_modules", "_scratch", ".cache"} {
		writeStampedFile(t, root, filepath.Join(name, "app.go"), "package app\n", codegen.Marker{Generator: "app", Kind: codegen.KindScaffold})
	}
	if entries, err := ScanProvenance(root); err != nil || len(entries) != 0 {
		t.Fatalf("generated outputs reported: entries=%v err=%v", entries, err)
	}
}

func TestReportUnmountedWarnings(t *testing.T) {
	dir := t.TempDir()
	clitest.WriteTestFile(t, filepath.Join(dir, "go.mod"), "module example.com/app\n\ngo 1.27\n\nrequire "+project.GofastrModule+" v0.92.0\n")
	clitest.WriteUnmountedSettings(t, dir,
		settings.Unmounted{Source: project.GofastrModule + "/core/yaml", Version: "v0.91.0", Path: "unmounted/core/yaml", Date: "2026-10-19"},
		settings.Unmounted{Source: project.GofastrModule + "/core/textsafe", Version: "v0.92.0", Path: "unmounted/core/textsafe", Date: "2026-10-19"},
	)
	if err := os.MkdirAll(filepath.Join(dir, "unmounted", "core", "yaml"), 0o755); err != nil {
		t.Fatal(err)
	}
	clitest.WriteTestFile(t, filepath.Join(dir, "unmounted", "core", "yaml", "yaml.go"), "package yaml\n")
	writeStampedFile(t, dir, "x.go", "package x\n", codegen.Marker{Generator: project.UnmountGenerator, Kind: codegen.KindScaffold, Version: "v0.90.0", Source: project.GofastrModule + "/battery/auth"})
	var notes, warns []string
	marked, err := ScanProvenance(dir)
	if err != nil {
		t.Fatal(err)
	}
	reportUnmounted(dir, marked,
		func(f string, a ...any) { notes = append(notes, fmt.Sprintf(f, a...)) },
		func(f string, a ...any) { warns = append(warns, fmt.Sprintf(f, a...)) })
	all := strings.Join(warns, "\n")
	for _, want := range []string{
		"core/yaml was copied at v0.91.0 and go.mod requires gofastr v0.92.0",
		project.UnmountedCompareURL("v0.91.0", "v0.92.0"),
		"lists " + project.GofastrModule + "/core/textsafe at unmounted/core/textsafe, but that directory holds no files",
		"x.go is marked as an unmounted copy of " + project.GofastrModule + "/battery/auth",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("warnings miss %q:\n%s", want, all)
		}
	}
	if strings.Contains(all, "textsafe was copied") || len(notes) != 2 || !strings.Contains(notes[0], "core/textsafe v0.92.0 at unmounted/core/textsafe (unmounted 2026-10-19)") {
		t.Errorf("unexpected unmounted output: notes=%v warns=%s", notes, all)
	}
}

func TestReportUnmountedNoGoMod(t *testing.T) {
	dir := t.TempDir()
	clitest.WriteUnmountedSettings(t, dir, settings.Unmounted{Source: project.GofastrModule + "/core/yaml", Version: "v0.91.0", Path: "unmounted/core/yaml", Date: "2026-10-19"})
	var warns []string
	reportUnmounted(dir, nil, func(string, ...any) {}, func(f string, a ...any) { warns = append(warns, fmt.Sprintf(f, a...)) })
	if !strings.Contains(strings.Join(warns, "\n"), "cannot tell whether the unmounted copies are behind") {
		t.Errorf("warnings: %v", warns)
	}
}
