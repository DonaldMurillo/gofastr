package profile

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
)

const minimalHeader = "schema_version = 1\nname = \"x\"\ndefault_model = \"m\"\n"

func mustParse(t *testing.T, src string) *Profile {
	t.Helper()
	p, err := Parse(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestEmbeddedDefault(t *testing.T) {
	if p, err := Embedded("default"); err != nil || p.Name == "" {
		t.Fatalf("Embedded(default) = %+v, %v", p, err)
	}
}

func TestEmbeddedFramework(t *testing.T) {
	if p, err := Embedded("framework"); err != nil || p.Name == "" {
		t.Fatalf("Embedded(framework) = %+v, %v", p, err)
	}
}

func TestEmbeddedUnknown(t *testing.T) {
	if _, err := Embedded("nope"); err == nil {
		t.Fatal("expected error for unknown embedded profile")
	}
}

func TestLoadFrameworkPreset(t *testing.T) {
	p, err := Load("framework.toml")
	if err != nil || p.Name != "framework" || p.SchemaVersion != 1 || p.DefaultModel != "openrouter:anthropic/claude-sonnet-4" ||
		!slices.Contains(p.ContextSources, "AGENTS.md") || !slices.Contains(p.ContextSources, "CLAUDE.md") ||
		len(p.MCPServers) != 1 || p.MCPServers[0].Name != "gofastr-introspection" || p.AllowProjectHooks {
		t.Fatalf("framework preset = %+v, err=%v", p, err)
	}
}

func TestLoadDefaultPreset(t *testing.T) {
	if p, err := Load("default.toml"); err != nil || p.Name != "default" || p.DefaultModel != "zai:glm-5.1" {
		t.Fatalf("default preset = %+v, err=%v", p, err)
	}
}

func TestParseRejectsUnsupportedSchemaVersion(t *testing.T) {
	if _, err := Parse(strings.NewReader("schema_version = 99\nname = \"x\"\ndefault_model = \"m\"\n")); err == nil || !strings.Contains(err.Error(), "schema_version") {
		t.Fatalf("err = %v", err)
	}
}

func TestParseRejectsUnknownKey(t *testing.T) {
	if _, err := Parse(strings.NewReader(minimalHeader + "mystery_field = \"nope\"\n")); err == nil || !strings.Contains(err.Error(), "mystery_field") {
		t.Fatalf("err = %v", err)
	}
}

func TestParseTripleQuoted(t *testing.T) {
	if p := mustParse(t, minimalHeader+"prompt_header = \"\"\"\nmulti\nline\n\"\"\"\n"); !strings.Contains(p.PromptHeader, "multi") || !strings.Contains(p.PromptHeader, "line") {
		t.Errorf("prompt_header = %q", p.PromptHeader)
	}
}

func TestParseMCPServersWithArgs(t *testing.T) {
	p := mustParse(t, minimalHeader+`mcp_servers = [{ name = "kiln", cmd = "kiln", args = ["mcp", "--debug"], discovery = "lazy" }]`)
	if len(p.MCPServers) != 1 || p.MCPServers[0].Discovery != "lazy" || !slices.Equal(p.MCPServers[0].Args, []string{"mcp", "--debug"}) {
		t.Fatalf("mcp_servers = %+v", p.MCPServers)
	}
}

func TestParseRejectsUnknownInlineTableKey(t *testing.T) {
	if _, err := Parse(strings.NewReader(minimalHeader + `mcp_servers = [{ name = "a", cmd = "a", sha265 = "ab" }]` + "\n")); err == nil || !strings.Contains(err.Error(), "sha265") {
		t.Fatalf("err = %v, want unknown-key error naming sha265", err)
	}
}

func TestParseRejectsTableHeader(t *testing.T) {
	if _, err := Parse(strings.NewReader(minimalHeader + "[extra]\n")); err == nil {
		t.Fatal("Parse accepted a [table] header")
	}
}

func TestParseRejectsTrailingContentAfterValue(t *testing.T) {
	const tail = "name = \"x\"\ndefault_model = \"m\"\n"
	for _, line := range []string{"schema_version = 1.5\n", "schema_version = 1 2\n", "schema_version = 1\nname = \"x\" extra\ndefault_model = \"m\"\n", "schema_version = 1\nallow_project_hooks = truex\n", "schema_version = 1\ntool_packs = [\"a\"] b\n"} {
		if _, err := Parse(strings.NewReader(line + tail)); err == nil {
			t.Errorf("Parse accepted trailing content in %q", line)
		}
	}
	if p := mustParse(t, "schema_version = 1 # c\nname = \"x\"\t# n\ndefault_model = \"m\"   \ntool_packs = [\"a\"] # t\n"); p.SchemaVersion != 1 || p.Name != "x" || len(p.ToolPacks) != 1 {
		t.Fatalf("parsed %+v", p)
	}
}

func TestParseRejectsMCPServerKeyOfWrongType(t *testing.T) {
	for _, tc := range []struct{ key, base, val string }{
		{"name", `cmd = "a"`, `["a"]`}, {"cmd", `name = "a"`, `["a"]`}, {"sha256", `name = "a", cmd = "a"`, `["a"]`},
		{"discovery", `name = "a", cmd = "a"`, `["eager"]`}, {"args", `name = "a", cmd = "a"`, `"x"`},
	} {
		src := minimalHeader + "mcp_servers = [{ " + tc.base + ", " + tc.key + " = " + tc.val + " }]\n"
		if _, err := Parse(strings.NewReader(src)); err == nil || !strings.Contains(err.Error(), `mcp_servers key "`+tc.key+`" must be`) {
			t.Errorf("%s = %s: err = %v", tc.key, tc.val, err)
		}
	}
}

func TestParseNamesTheLineAndTheFault(t *testing.T) {
	for _, tc := range []struct{ src, want string }{
		{"schema_version = 1\nname = \"x\"\n", "profile: name and default_model are required"},
		{minimalHeader + `mcp_servers = [{ name = "a" }]`, "profile: mcp_server entry needs name and cmd"},
		{minimalHeader + `mcp_servers = [{ name = "a", cmd = "c", discovery = "soon" }]`, `profile: mcp_server "a" discovery="soon" (want eager or lazy)`},
		{minimalHeader + `mcp_servers = [{ name "a" }]`, `line 4: expected '=' after key "name"`},
		{minimalHeader + "allow_project_hooks = yes", "line 4: expected true or false"},
		{minimalHeader + `tool_packs = "a"`, "line 4: expected '['"},
		{minimalHeader + `tool_packs = ["a",`, "line 4: unterminated ]"},
		{"schema_version = one", "line 1: expected integer"},
		{"schema_version = 99999999999999999999", "value out of range"},
		{"= 1", "line 1: empty key"},
		{`na.me = "x"`, "line 1: invalid key character '.'"},
		{`name "x"`, `line 1: expected '=' after key "name"`},
		{"name =", `line 1: missing value for "name"`},
		{"name = x", "line 1: expected string"},
		{`name = "x`, "line 1: unterminated string"},
		{"name = \"x\ny\"", "line 1: unterminated string"},
		{`prompt_header = """abc`, "line 1: unterminated triple-quoted string"},
		{"prompt_header = \"\"\"\na\nb\n\"\"\"\nmystery = 1", `line 5: profile: unknown key "mystery"`},
	} {
		if p, err := Parse(strings.NewReader(tc.src)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Parse(%q) = %+v, %v; want an error containing %q", tc.src, p, err, tc.want)
		}
	}
	boom := errors.New("disk gone")
	if _, err := Parse(iotest.ErrReader(boom)); !errors.Is(err, boom) {
		t.Errorf("Parse of an unreadable source = %v, want the read error", err)
	}
	missing := filepath.Join(t.TempDir(), "none.toml")
	if _, err := Load(missing); !errors.Is(err, os.ErrNotExist) || !strings.HasPrefix(err.Error(), "profile: open "+missing) {
		t.Errorf("Load of a missing file = %v", err)
	}
}

func TestParseDecodesEscapesBooleansAndComments(t *testing.T) {
	p := mustParse(t, "# preset\n"+minimalHeader+`prompt_header = "tab\there\nquote\"back\\slash\q" # trailing
allow_project_hooks = true
skill_packs = [
  "a", # first
  "b"
]
`)
	if p.PromptHeader != "tab\there\nquote\"back\\slashq" || !p.AllowProjectHooks || !slices.Equal(p.SkillPacks, []string{"a", "b"}) {
		t.Fatalf("parsed %+v", p)
	}
	if q := mustParse(t, minimalHeader+"allow_project_hooks = false\r\n"); q.AllowProjectHooks {
		t.Fatalf("allow_project_hooks = false parsed as true")
	}
}
