package appgen

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

func astFuncWindow(t *testing.T, filename, src, fnName string) string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), filename, src, parser.AllErrors)
	if err != nil {
		t.Fatalf("setup broken: emitted %s does not parse: %v\n%s", filename, err, src)
	}
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == fnName && fn.Body != nil {
			return src[fn.Pos()-1 : fn.End()-1]
		}
	}
	t.Fatalf("setup broken: no %s func in emitted %s", fnName, filename)
	return ""
}

func mustFixtureCLISpec(t *testing.T) cliSpec {
	t.Helper()
	spec, err := buildCLISpec(cliFixtureDecls(), defaultCLIOptions(), "example.com/app/entities/client")
	mustNoErr(t, err, "setup broken: buildCLISpec")
	return spec
}

func TestGenCLIRedConfigChmodOnWrite(t *testing.T) {
	t.Parallel()
	window := astFuncWindow(t, "config.go", renderCLIConfig(mustFixtureCLISpec(t)), "saveConfig")
	assertContains(t, window, "0o600")
	if !strings.Contains(window, ".Chmod(") && !strings.Contains(window, "os.Chmod(") {
		t.Errorf("SECURITY: [gencli-config-overwrite-mode] rendered saveConfig writes without Chmod:\n%s", window)
	}
}

func TestGenCLIRedCtxCancellable(t *testing.T) {
	t.Parallel()
	spec := mustFixtureCLISpec(t)
	window := astFuncWindow(t, "output.go", renderCLIOutput(spec), "parseGlobals")
	assertContains(t, window, "context.")
	assertContains(t, renderCLIEntityFile(spec, spec.Entities[0]), "run"+spec.Entities[0].Struct+"List")
	if !strings.Contains(window, "signal.NotifyContext") && !strings.Contains(window, "context.WithTimeout") {
		t.Fatalf("parseGlobals lacks cancellation/timeout:\n%s", window)
	}
}

func TestGenCLIRedNoTokenFlag(t *testing.T) {
	t.Parallel()
	spec := mustFixtureCLISpec(t)
	window := astFuncWindow(t, "output.go", renderCLIOutput(spec), "parseGlobals")
	assertContains(t, window, `os.Getenv(envPrefix + "_TOKEN")`)
	assertContains(t, renderCLIAuth(spec), `fs.Bool("with-token"`, "io.ReadAll(os.Stdin)")
	if strings.Contains(window, `fs.String("token"`) && !strings.Contains(window, `*tokenF != ""`) {
		t.Errorf("SECURITY: [gencli-token-argv] rendered parseGlobals registers fs.String(\"token\", ...):\n%s", window)
	}
}
