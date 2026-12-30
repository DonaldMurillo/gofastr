package resources

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/auth"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/engine"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider/openrouter"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/skill/skillmd"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/slash"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
	"github.com/DonaldMurillo/gofastr/internal/scrubtest"
)

type partialModelsProvider struct{ provider.Provider }

func (partialModelsProvider) Name() string { return "partial" }
func (partialModelsProvider) Models(context.Context) ([]provider.Model, error) {
	return []provider.Model{{ID: "half-listed"}}, errors.New("listing failed mid-page")
}

func TestListProvidersClearsPartialModelsOnError(t *testing.T) {
	cat := NewCatalog()
	cat.Providers = []provider.Provider{partialModelsProvider{}}
	if out := cat.ListProviders(context.Background()); len(out) != 1 || out[0].Name != "partial" || len(out[0].Models) != 0 {
		t.Fatalf("ListProviders = %+v, want 1 provider with empty models", out)
	}
}

func TestProviderErrRedScrubbed(t *testing.T) {
	const hostile = "pwn\u202eRLO \u009bCSI \x1b]0;injected\x07tail"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" {
			t.Errorf("fetched %q, want /models", r.URL.Path)
			w.WriteHeader(404)
			return
		}
		w.WriteHeader(500)
		_, _ = w.Write([]byte(hostile))
	}))
	defer srv.Close()
	sink := &scrubtest.Sink{}
	scrubtest.InstallDefault(t, sink)
	cat := NewCatalog()
	cat.Providers = []provider.Provider{&openrouter.Provider{BaseURL: srv.URL, APIKey: "k"}}
	if out := cat.ListProviders(context.Background()); len(out) != 1 || out[0].Name != "openrouter" {
		t.Fatalf("ListProviders did not degrade: %+v", out)
	}
	got := sink.Get("error")
	if got == "" || !strings.Contains(got, "500") {
		t.Fatalf("unexpected slog error %q", got)
	}
	for _, bad := range []string{"\u202E", "\u009B", "\x1b"} {
		if strings.Contains(got, bad) {
			t.Errorf("SECURITY: raw peer-response bytes %q reached slog: %q", bad, got)
		}
	}
}

type (
	namedProvider struct{ provider.Provider }
	catalogTool   struct{ name string }
	catalogSource []tool.Tool
)

func (namedProvider) Name() string        { return "stub" }
func (t catalogTool) Name() string        { return t.name }
func (t catalogTool) Description() string { return "does " + t.name }
func (catalogTool) InputSchema() []byte   { return []byte(`{"type":"object"}`) }
func (t catalogTool) Mutating() bool      { return t.name == "write" }
func (catalogTool) Run(context.Context, tool.ToolCall, tool.EventSink) (*tool.ToolResult, error) {
	return nil, nil
}
func (catalogSource) Name() string                                 { return "builtin" }
func (s catalogSource) Tools(context.Context) ([]tool.Tool, error) { return s, nil }

func TestCatalogListsSessionsSortedWithAssistantTurnsCounted(t *testing.T) {
	cat := NewCatalog()
	for _, id := range []ids.SessionID{"s2", "s1", "s3"} {
		e := engine.NewEngine(id, nil, namedProvider{}, "model-"+string(id), nil)
		e.History = []provider.Message{{Role: provider.RoleUser}, {Role: provider.RoleAssistant}, {Role: provider.RoleAssistant}}
		cat.RegisterEngine(e)
	}
	cat.UnregisterEngine("s3")
	want := []SessionInfo{
		{SessionID: "s1", Model: "model-s1", Provider: "stub", Turns: 2},
		{SessionID: "s2", Model: "model-s2", Provider: "stub", Turns: 2},
	}
	got := cat.ListSessions()
	if !slices.Equal(got, want) {
		t.Fatalf("ListSessions = %+v, want %+v", got, want)
	}
	if only := SessionsAllowed(slices.Clone(got), auth.Claims{Sessions: []ids.SessionID{"s2"}}); !slices.Equal(only, want[1:]) {
		t.Errorf("SessionsAllowed for a token scoped to s2 = %+v", only)
	}
	if all := SessionsAllowed(slices.Clone(got), auth.Claims{}); !slices.Equal(all, want) {
		t.Errorf("SessionsAllowed for an unscoped token = %+v, want every session", all)
	}
}

func TestCatalogListsToolsSkillsAndProfiles(t *testing.T) {
	cat := NewCatalog()
	if cat.ListTools() != nil || cat.ListSkills() != nil {
		t.Fatal("an empty catalog lists tools or skills")
	}
	cat.Tools = tool.NewRegistry()
	if err := cat.Tools.Register(context.Background(), catalogSource{catalogTool{"write"}, catalogTool{"read"}}); err != nil {
		t.Fatal(err)
	}
	tools := cat.ListTools()
	if len(tools) != 2 || tools[0].Name != "read" || tools[0].Mutating || tools[1].Name != "write" || !tools[1].Mutating ||
		tools[1].Description != "does write" || tools[1].Source != "builtin" || string(tools[1].Schema) != `{"type":"object"}` {
		t.Errorf("ListTools = %+v", tools)
	}
	cat.Skills = func() []skillmd.Tier1 { return []skillmd.Tier1{{Name: "deploy"}} }
	if sk := cat.ListSkills(); len(sk) != 1 || sk[0].Name != "deploy" {
		t.Errorf("ListSkills = %+v", sk)
	}
	if !slices.Equal(cat.ListProfiles(), []string{"framework", "default"}) {
		t.Errorf("ListProfiles = %v", cat.ListProfiles())
	}
}

func TestCatalogListsSlashCommandsAndHandshake(t *testing.T) {
	cat := NewCatalog()
	cat.ClaimNamespace("acme")
	cmds := cat.ListSlashCommands()
	builtins, namespaces := slash.AllBuiltins(), slash.AllNamespaces()
	if len(cmds) != len(builtins)+len(namespaces)+1 {
		t.Fatalf("ListSlashCommands lists %d commands, want %d builtins, %d namespaces and 1 plugin namespace", len(cmds), len(builtins), len(namespaces))
	}
	first, reserved, plugin := cmds[0], cmds[len(builtins)], cmds[len(cmds)-1]
	if !first.IsBuiltin || first.Name != builtins[0].Name || first.Description != builtins[0].Description || first.Namespace != "" {
		t.Errorf("first command = %+v, want the first builtin", first)
	}
	if reserved.IsBuiltin || reserved.Namespace != namespaces[0] || reserved.Name != "*" {
		t.Errorf("first namespace entry = %+v", reserved)
	}
	if plugin != (SlashCommandInfo{Namespace: "acme", Name: "*", Description: "plugin-claimed namespace"}) {
		t.Errorf("plugin namespace entry = %+v", plugin)
	}

	hs := cat.Handshake([]string{"resume"})
	if !slices.Equal(hs.Features, []string{"resume"}) || hs.ProtocolVersion != control.ProtocolVersion {
		t.Errorf("Handshake = %+v, want the current protocol with the given features", hs)
	}
}
