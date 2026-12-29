//gofastr:test-reads cmd/gofastr/internal/**/*.go cmd/primitives/ internal/primitives/ /go.mod /go.sum

package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/internal/primitives"
)

type jsonParityCase struct {
	name  string
	args  []string
	code  int
	setup func(*testing.T)
}

func TestJSONStdoutParity(t *testing.T) {
	fixtures := map[string][]jsonParityCase{
		"generate": {
			{name: "failure", args: []string{"--json", "--unknown-json-parity"}, code: 2},
			{name: "success", args: []string{"--json", "--dry-run"}, setup: jsonParityProject},
			{name: "unknown", args: []string{"frobnicate", "--json"}, code: 2},
			{name: "removed-ts", args: []string{"ts", "--json"}, code: 2},
			{name: "removed-typescript", args: []string{"typescript", "--json"}, code: 2},
			{name: "openapi-success", args: []string{"cli", "--from-openapi=spec.json", "--json", "--dry-run"}, setup: jsonParityProject},
		},
		"primitives": {
			{name: "no-project", args: []string{"check", "--json"}, code: 2},
			{name: "success", args: []string{"assurance", "--json"}, setup: jsonParityPrimitives},
			{name: "plan-success", args: []string{"plan", "--json", "inspect", "app"}, setup: jsonParityPrimitives},
			{name: "plan-failure", args: []string{"plan", "--json"}, code: 2, setup: jsonParityPrimitives},
			{name: "compile-rule-success", args: []string{"compile-rule", "--json", "--primitive", "app", "never call fmt.Println"}, setup: jsonParityPrimitives},
			{name: "compile-rule-failure", args: []string{"compile-rule", "--json", "--primitive", "missing", "never call fmt.Println"}, code: 2, setup: jsonParityPrimitives},
		},
		"defer": {
			{name: "list", args: []string{"--list", "--json"}},
			{name: "bad-mode", args: []string{"--clean", "--json"}, code: 2},
		},
		"verify": {
			{name: "failure", args: []string{"--json", "--unknown-json-parity"}, code: 2},
			{name: "success", args: []string{"--json", "--list"}},
			{name: "explain-success", args: []string{"--json", "--explain", "GOFASTR1002"}},
			{name: "explain-failure", args: []string{"--json", "--explain", "GOFASTR0000"}, code: 2},
			{name: "deferred", args: []string{"--deferred", "--json"}},
			{name: "report", args: []string{"--json", "--report", "--no-vet"}, setup: jsonParityProject},
		},
		"semantic": {
			{name: "failure", args: []string{"query", "--json"}, code: 2},
			{name: "success", args: []string{"query", "needle"}},
			{name: "alias-success", args: []string{"q", "needle"}},
			{name: "stats-success", args: []string{"stats", "--json"}},
			{name: "stats-failure", args: []string{"stats", "--json"}, code: 1, setup: jsonParityBadHome},
		},
		"plugin": {
			{name: "list-success", args: []string{"list", "--json"}},
			{name: "doctor-success", args: []string{"doctor", "--json"}},
			{name: "unknown-subcommand", args: []string{"frobnicate", "--json"}, code: 2},
			{name: "list-unknown-flag", args: []string{"list", "--json", "--unknown-json-parity"}, code: 2},
			{name: "doctor-missing", args: []string{"doctor", "missing-plugin", "--json"}, code: 1},
		},
		"audit": {
			{name: "seo-bad-flag", args: []string{"seo", "--invalid", "--json"}, code: 2},
			{name: "code-recipes-success", args: []string{"code", "recipes", "--json"}},
			{name: "code-unknown-flag", args: []string{"code", "--json", "--unknown-json-parity"}, code: 2},
			{name: "taste-profile-success", args: []string{"taste", "profile", "--json"}},
			{name: "ui-unknown-flag", args: []string{"ui", "--json", "--unknown-json-parity"}, code: 2},
		},
	}
	skipped := map[string]string{
		"dev": "dev stays alive after emitting readiness; devcmd.TestPreviewJSONReadiness covers its output and TestDevJSONStartupFailure its failures",
	}
	seen := map[string]bool{}
	for index := range commands {
		command := &commands[index]
		if command.json == nil {
			continue
		}
		name := command.names[0]
		seen[name] = true
		t.Run(name, func(t *testing.T) {
			if reason, ok := skipped[name]; ok {
				if reason == "" {
					t.Fatal("JSON parity skip needs a reason")
				}
				t.Skip(reason)
			}
			testJSONCommandParity(t, command, fixtures[name])
		})
	}
	checkJSONParityFixtures(t, seen, fixtures, skipped)
	t.Run("generators", testJSONGeneratorParity)
}

func TestDevJSONStartupFailure(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	free := ln.Addr().String()
	ln.Close()
	for _, tc := range []struct {
		name, want string
		args       []string
		code       int
	}{
		{"unknown mode", "unknown --share mode", []string{"--json", "--share=bogus"}, 2},
		{"cloudflare port 0", "fixed host:port", []string{"--json", "--share=cloudflare", "--addr=127.0.0.1:0"}, 2},
		{"cloudflared missing", "install cloudflared", []string{"--json", "--share=cloudflare", "--addr=" + free}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			jsonParitySandbox(t)
			t.Setenv("PATH", t.TempDir())
			stdout, _ := runJSONDocument(t, append([]string{"dev"}, tc.args...), tc.code)
			var document map[string]string
			if err := json.Unmarshal([]byte(stdout), &document); err != nil || !strings.Contains(document["error"], tc.want) || len(document) != 1 {
				t.Fatalf("stdout is not one {\"error\": ...} document: %q", stdout)
			}
		})
	}
}

func checkJSONParityFixtures(t *testing.T, seen map[string]bool, fixtures map[string][]jsonParityCase, skipped map[string]string) {
	t.Helper()
	for name := range fixtures {
		if !seen[name] {
			t.Errorf("stale JSON command fixtures: %s", name)
		}
	}
	for name := range skipped {
		if !seen[name] {
			t.Errorf("stale JSON command skip: %s", name)
		}
	}
}

func testJSONCommandParity(t *testing.T, command *commandSpec, cases []jsonParityCase) {
	t.Helper()
	if len(cases) == 0 {
		t.Fatal("new JSON command needs failure and success fixtures, or a skip reason")
	}
	var success, failure bool
	for _, fixture := range cases {
		success = success || fixture.code == 0
		failure = failure || fixture.code != 0
	}
	if !success || !failure {
		t.Fatal("JSON command fixtures must cover both success and failure")
	}
	for _, alias := range command.names {
		for _, fixture := range cases {
			t.Run(alias+"/"+fixture.name, func(t *testing.T) {
				testJSONCommandFixture(t, command, alias, fixture)
			})
		}
	}
	t.Run("prose-is-stderr", func(t *testing.T) {
		testJSONProgressStderr(t, command, cases[0])
	})
}

func testJSONCommandFixture(t *testing.T, command *commandSpec, alias string, fixture jsonParityCase) {
	t.Helper()
	jsonParitySandbox(t)
	if fixture.setup != nil {
		fixture.setup(t)
	}
	if !command.json(fixture.args) {
		t.Fatalf("JSON decision rejected fixture %q", fixture.args)
	}
	runJSONParity(t, append([]string{alias}, fixture.args...), fixture.code)
}

func testJSONProgressStderr(t *testing.T, command *commandSpec, fixture jsonParityCase) {
	t.Helper()
	jsonParitySandbox(t)
	original := command.run
	command.run = func(args []string) {
		fmt.Print("raw progress from a command\n")
		cli.Success("helper progress from a command")
		original(args)
	}
	defer func() { command.run = original }()
	stderr := runJSONParity(t, append([]string{command.names[0]}, fixture.args...), fixture.code)
	for _, prose := range []string{"raw progress from a command", "helper progress from a command"} {
		if !strings.Contains(stderr, prose) {
			t.Errorf("stderr missing %q: %q", prose, stderr)
		}
	}
}

func testJSONGeneratorParity(t *testing.T) {
	t.Helper()
	successArgs := map[string][]string{
		"app":    {"gofastr.yml", "--force"},
		"entity": {"comments"},
		"screen": {"about"},
	}
	noJSONSuccess := map[string]string{
		"package": "package intentionally refuses --json; its refusal is covered",
		"styles":  "styles intentionally refuses --json; its refusal is covered",
	}
	generatorSeen := map[string]bool{}
	for _, generator := range appgen.Generators {
		name := generator.Name
		generatorSeen[name] = true
		t.Run(name, func(t *testing.T) {
			testJSONGenerator(t, name, successArgs[name], noJSONSuccess[name])
		})
	}
	for name := range noJSONSuccess {
		if !generatorSeen[name] {
			t.Errorf("stale generator skip: %s", name)
		}
	}
	for name := range successArgs {
		if !generatorSeen[name] {
			t.Errorf("stale generator fixture: %s", name)
		}
	}
}

func testJSONGenerator(t *testing.T, name string, successArgs []string, skipReason string) {
	t.Helper()
	t.Run("failure", func(t *testing.T) {
		jsonParitySandbox(t)
		runJSONParity(t, []string{"generate", name, "--json", "--unknown-json-parity"}, 2)
	})
	t.Run("success", func(t *testing.T) {
		if skipReason != "" {
			t.Skip(skipReason)
		}
		jsonParitySandbox(t)
		jsonParityProject(t)
		args := append([]string{"generate", name}, successArgs...)
		args = append(args, "--json", "--dry-run")
		runJSONParity(t, args, 0)
	})
}

func jsonParitySandbox(t *testing.T) {
	t.Helper()
	clitest.CovT_chdir(t, t.TempDir())
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("GOFASTR_PLUGIN_CONFIG", "")
	t.Setenv("GOFASTR_URL", "")
	t.Setenv("SEMANTIC_BACKEND", "stub")
	t.Setenv("EMBED_BACKEND", "")
}

func jsonParityBadHome(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", "")
	if runtime.GOOS == "windows" {
		// Windows answers "not found" for a path under a regular file, which
		// reads as no snapshot; an unset home is what fails the lookup here.
		t.Setenv("HOME", "")
		t.Setenv("USERPROFILE", "")
		return
	}
	path := filepath.Join(t.TempDir(), "not-a-directory")
	clitest.WriteTestFile(t, path, "file")
	t.Setenv("HOME", path)
	t.Setenv("USERPROFILE", path)
}

func jsonParityPrimitives(t *testing.T) {
	t.Helper()
	t.Setenv("GOPATH", build.Default.GOPATH)
	clitest.WriteTestFile(t, "go.mod", "module example.test/checks\n\ngo 1.27\n\ntool "+primitives.ToolPath+"\n")
	clitest.WriteFileAll(t, "primitives/app/primitive.yml", "primitive: app\nsummary: App.\ncode: [go.mod]\n")
	clitest.UseLocalGoFastr(t, ".")
}

func jsonParityProject(t *testing.T) {
	t.Helper()
	t.Setenv("GOFASTR_SEMANTIC_COVERAGE_DIR", "")
	t.Setenv("GOFASTR_AXE_COVERAGE_DIR", "")
	clitest.WriteTestFile(t, "go.mod", "module example.com/jsonparity\n\ngo 1.26\n")
	clitest.WriteTestFile(t, "gofastr.yml", `app:
  name: JSONParity
  module: example.com/jsonparity
  db:
    driver: sqlite
    url: file:test.db
entities:
  - name: posts
    fields:
      - name: title
        type: string
`)
	clitest.WriteTestFile(t, "spec.json", `{"openapi":"3.1.0","info":{"title":"Parity","version":"1"},"paths":{"/posts":{"get":{"operationId":"listPosts","responses":{"200":{"description":"ok"}}}}}}`)
	runJSONParity(t, []string{"generate", "app", "gofastr.yml", "--json"}, 0)
}

func runJSONParity(t *testing.T, args []string, wantCode int) string {
	t.Helper()
	_, stderr := runJSONDocument(t, args, wantCode)
	return stderr
}

// runJSONDocument dispatches args, checks the exit code and that stdout is
// one JSON document, and returns stdout and stderr.
func runJSONDocument(t *testing.T, args []string, wantCode int) (string, string) {
	t.Helper()
	var code int
	var stderr string
	output := clitest.CovT_capStdout(t, func() {
		stderr = clitest.CovT_capStderr(t, func() {
			stdout := os.Stdout
			code = clitest.CovT_capExit(t, func() { dispatch(args) })
			if os.Stdout != stdout {
				t.Fatal("dispatch did not restore stdout after returning or exiting")
			}
		})
	})
	if code == -1 {
		code = 0
	}
	if code != wantCode {
		t.Errorf("%q: exit = %d, want %d; stdout = %q", args, code, wantCode, output)
	}
	assertOneJSON(t, output)
	return output, stderr
}

func TestJSONHelpIsUsage(t *testing.T) {
	for _, args := range jsonHelpCases() {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			checkJSONHelpIsUsage(t, args)
		})
	}
}

// jsonHelpCases lists every --json command line that also asks for help:
// the fixed ones, each generator, and each generate alias under --watch.
func jsonHelpCases() [][]string {
	cases := [][]string{
		{"generate", "--json", "--help"},
		{"gen", "--json", "-h"},
		{"verify", "--json", "--help"},
		{"primitives", "check", "--json", "--help"},
		{"dev", "--json", "--help"},
		{"semantic", "query", "--help"},
		{"semantic", "stats", "--json", "--help"},
		{"plugin", "--json", "--help"},
		{"plugin", "list", "--json", "--help"},
		{"plugin", "doctor", "--json", "-h"},
	}
	helps := []string{"--help", "-h"}
	for _, generator := range appgen.Generators {
		for _, help := range helps {
			cases = append(cases, []string{"generate", generator.Name, "--json", help})
		}
	}
	for _, alias := range findCommand("generate").names {
		for _, help := range helps {
			cases = append(cases, []string{alias, "--watch", "--json", help})
		}
	}
	return cases
}

// checkJSONHelpIsUsage asserts help exits 0 and prints usage only to
// stderr, and that SDK help names its own flags.
func checkJSONHelpIsUsage(t *testing.T, args []string) {
	t.Helper()
	jsonParitySandbox(t)
	var stdout string
	stderr := clitest.CovT_capStderr(t, func() {
		stdout = clitest.CovT_capStdout(t, func() {
			code := clitest.CovT_capExit(t, func() { dispatch(args) })
			if code != -1 && code != 0 {
				t.Errorf("help exit = %d, want 0", code)
			}
		})
	})
	if stdout != "" || !strings.Contains(stderr, "Usage") {
		t.Fatalf("stdout = %q, stderr = %q; want only stderr usage", stdout, stderr)
	}
	if len(args) > 1 && args[1] == "sdk" && !strings.Contains(stderr, "--sdk-version=<semver>") {
		t.Fatalf("SDK help missing its own flags: %q", stderr)
	}
}

func TestJSONLiteralSemanticHelp(t *testing.T) {
	for _, subcommand := range []string{"query", "q"} {
		for _, text := range []string{"--help", "-h"} {
			t.Run(subcommand+"_"+text, func(t *testing.T) {
				jsonParitySandbox(t)
				output := clitest.CovT_capStdout(t, func() {
					code := clitest.CovT_capExit(t, func() {
						dispatch([]string{"semantic", subcommand, "--", text})
					})
					if code != -1 && code != 0 {
						t.Errorf("query exit = %d, want 0", code)
					}
				})
				assertOneJSON(t, output)
				if strings.TrimSpace(output) != "[]" {
					t.Fatalf("empty local index query = %q, want []", output)
				}
			})
		}
	}
}

func TestJSONModeDecisions(t *testing.T) {
	t.Parallel()
	for _, fixture := range []struct {
		command string
		args    []string
		want    bool
	}{
		{"generate", []string{"--json"}, true},
		{"generate", []string{"--watch", "--json"}, false},
		{"generate", []string{"--watch", "--json", "--help"}, true},
		{"generate", []string{"--watch", "--json", "-h"}, true},
		{"generate", []string{"--watch", "--json", "--", "--help"}, false},
		{"generate", []string{"--watch"}, false},
		{"dev", []string{"--share=lan", "--json"}, true},
		{"dev", []string{"--share=cloudflare"}, false},
		{"verify", nil, false},
		{"primitives", []string{"check", "--json"}, true},
		{"primitives", []string{"check", "--staged"}, false},
		{"primitives", []string{"about", "--json"}, false},
		{"primitives", []string{"hook"}, true},
		{"primitives", []string{"stop"}, true},
		{"semantic", []string{"query"}, true},
		{"semantic", []string{"q"}, true},
		{"semantic", []string{"stats"}, true},
		{"semantic", []string{"index", "--json"}, false},
		{"semantic", []string{"watch"}, false},
		{"semantic", []string{"clear"}, false},
		{"plugin", []string{"list", "--json"}, true},
		{"plugin", []string{"doctor", "--json"}, true},
		{"plugin", []string{"list"}, false},
		{"plugin", []string{"add", "tool", "/bin/tool", "--", "--json"}, false},
		{"audit", []string{"seo", "--json"}, true},
		{"audit", []string{"code", "--json"}, true},
		{"audit", []string{"code", "recipes", "--json"}, true},
		{"audit", []string{"code", "hook", "--json"}, false},
		{"audit", []string{"ui", "--json"}, true},
		{"audit", []string{"taste", "profile", "--json"}, true},
		{"audit", []string{"taste", "train", "--json"}, true},
		{"audit", []string{"taste", "label", "--json"}, false},
		{"audit", []string{"deps", "--json"}, false},
		{"audit", []string{"a11y", "--json"}, false},
		{"audit", []string{"model", "status", "--json"}, false},
	} {
		command := findCommand(fixture.command)
		if got := command.json(fixture.args); got != fixture.want {
			t.Errorf("%s %q JSON = %v, want %v", fixture.command, fixture.args, got, fixture.want)
		}
	}
}

func TestJSONFlagOwnersRegistered(t *testing.T) {
	owners := map[string]bool{}
	for _, command := range commands {
		if command.json == nil {
			continue
		}
		function := runtime.FuncForPC(reflect.ValueOf(command.run).Pointer()).Name()
		packagePath, _, _ := strings.Cut(function, ".Run")
		owners[filepath.Base(packagePath)] = true
	}
	exempt := map[string]string{
		"appgen": "generate owns the generator registry and its parsers; TestJSONStdoutParity walks every generator",
	}
	seen := map[string]bool{}
	root := "internal"
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() && entry.Name() == "testdata" {
			return filepath.SkipDir
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(file, func(node ast.Node) bool {
			literal, ok := node.(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING {
				return true
			}
			value, err := strconv.Unquote(literal.Value)
			if err != nil || value != "--json" {
				return true
			}
			owner := filepath.Base(filepath.Dir(path))
			seen[owner] = true
			if !owners[owner] && exempt[owner] == "" {
				t.Errorf("%s parses --json without a registered JSON command or a reason", path)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) == 0 {
		t.Fatal("source scan found no --json parsers")
	}
	for owner := range exempt {
		if !seen[owner] {
			t.Errorf("stale --json parser exemption: %s", owner)
		}
	}
	if command := findCommand("generate"); command == nil || command.json == nil {
		t.Fatal("appgen exemption requires generate's JSON decision")
	}
}

func TestGenerateUnknownJSON(t *testing.T) {
	for _, name := range []string{"frobnicate", "ts", "typescript"} {
		t.Run(name, func(t *testing.T) {
			var code int
			output := clitest.CovT_capStdout(t, func() {
				code = clitest.CovT_capExit(t, func() {
					dispatch([]string{"generate", name, "--json"})
				})
			})
			if code != 2 {
				t.Errorf("exit = %d, want 2", code)
			}
			assertOneJSON(t, output)
		})
	}
}

func assertOneJSON(t *testing.T, output string) {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(output))
	var document any
	if err := decoder.Decode(&document); err != nil {
		t.Fatalf("stdout must contain one JSON document: %v\nstdout: %q", err, output)
	}
	if err := decoder.Decode(&document); err != io.EOF {
		t.Fatalf("stdout after its JSON document: %v\nstdout: %q", err, output)
	}
}
