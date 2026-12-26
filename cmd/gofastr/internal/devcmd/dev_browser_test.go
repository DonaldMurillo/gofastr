package devcmd

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/internal/devstate"
	"github.com/DonaldMurillo/gofastr/internal/uiaudit"
)

func testBridge(t *testing.T) *devBridge {
	t.Helper()
	b, err := newDevBridge(t.TempDir(), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// sessionApp serves an app whose dev_session answers each user as answers says.
func sessionApp(t *testing.T, answers map[string]any) devstate.State {
	t.Helper()
	srv := mcp.NewServer()
	answer := func(_ context.Context, p map[string]any) (any, error) {
		var as string
		err := devstate.Arg(p, "as", &as)
		return answers[as], err
	}
	if err := srv.RegisterTool(devstate.SessionTool, "signs in", map[string]any{"type": "object"}, answer, mcp.WithLaxArgs()); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", srv)
	app := httptest.NewServer(mux)
	t.Cleanup(app.Close)
	return devstate.State{Addr: appAddr(app)}
}

func TestBrowserSignsInWithTheAppsSession(t *testing.T) {
	app := sessionApp(t, map[string]any{
		"ada":  devstate.Session{Name: "sid", Value: "v", Secure: true},
		"eve":  devstate.Refused("no user has the email eve"),
		"odd":  map[string]any{"value": "v"},
		"none": mcp.ToolResult{Content: []mcp.Content{}},
	})
	b := testBridge(t)
	cookie, err := b.signIn(t.Context(), app, "ada")
	if err != nil || cookie.Name != "sid" || cookie.Value != "v" || !cookie.Secure {
		t.Errorf("ada: %+v, %v", cookie, err)
	}
	for who, want := range map[string]string{"eve": "no user has the email eve", "odd": "answered no session", "none": "answered no session"} {
		if cookie, err := b.signIn(t.Context(), app, who); err == nil || err.Error() != want && !strings.HasSuffix(err.Error(), want) {
			t.Errorf("%s: %+v, %v", who, cookie, err)
		}
	}
}

func TestBrowserRefusesWhatItCannotDo(t *testing.T) {
	b := testBridge(t)
	for _, tc := range []struct {
		step any
		want string
	}{
		{"click", "step 1 is not an object"},
		{map[string]any{"do": "fly"}, `unknown step "fly"`},
		{map[string]any{"do": 1.0}, "step 1: "},
		{map[string]any{"do": "click", "target": "h1"}, "browser_open first"},
	} {
		if _, err := b.browserAct(t.Context(), map[string]any{"steps": []any{tc.step}}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: %v, want %q", tc.step, err, tc.want)
		}
	}
	if _, err := b.browserOpen(t.Context(), map[string]any{"path": "/", "as": "ada", "signed_out": true}); err == nil || !strings.Contains(err.Error(), "either as or signed_out") {
		t.Errorf("as and signed_out: %v", err)
	}
	for _, path := range []string{"", "about", "//evil.example", `/\evil.example`, "/%2Fevil.example", "https://evil.example/"} {
		if _, err := b.browserOpen(t.Context(), map[string]any{"path": path}); err == nil || !strings.Contains(err.Error(), "single /") {
			t.Errorf("SECURITY: [foreign-address] path %q: %v", path, err)
		}
	}
}

func TestBrowserHoldsItsBounds(t *testing.T) {
	b := testBridge(t)
	step := map[string]any{"do": "click", "target": "h1"}
	for n, want := range map[int]string{0: "give 1 to 30 steps", 30: "browser_open first", 31: "give 1 to 30 steps"} {
		if _, err := b.browserAct(t.Context(), map[string]any{"steps": slices.Repeat([]any{step}, n)}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%d steps: %v, want %q", n, err, want)
		}
	}
	for size, refused := range map[float64]bool{0: true, 199: true, 200: false, 4000: false, 4001: true} {
		for _, name := range []string{"width", "height"} {
			_, err := b.browserOpen(t.Context(), map[string]any{"path": "/", name: size})
			if got := err != nil && strings.Contains(err.Error(), name+" must be"); got != refused {
				t.Errorf("%s %v: %v, want refused %v", name, size, err, refused)
			}
		}
	}
}

func TestBridgesHintsSayWhatACallChanges(t *testing.T) {
	want := map[string]effect{
		"dev_status": reads, "dev_output": reads, "dev_recipes": reads, "dev_verify": reads,
		"browser_page": reads, "browser_screenshot": reads, "browser_taste_profile": reads,
		"browser_open": movesBrowser, "browser_audit": movesBrowser, "browser_audit_ui": movesBrowser,
		"dev_restart": acts, "dev_call": acts, "browser_act": acts, "browser_eval": acts,
	}
	listed := testBridge(t).srv.ListTools()
	if len(listed) != len(want) {
		t.Errorf("%d tools, want %d", len(listed), len(want))
	}
	for _, tool := range listed {
		e, ok := want[tool.Name]
		h := tool.Annotations
		if !ok || h == nil || *h.ReadOnlyHint != (e == reads) || *h.DestructiveHint != (e == acts) || *h.IdempotentHint != (e != acts) {
			t.Errorf("%s: hints %+v, want those of effect %d", tool.Name, h, e)
		}
	}
}

// The app refuses to add a tool under these names, which the bridge would hide.
func TestBridgesOwnNamesAreReserved(t *testing.T) {
	for name := range testBridge(t).own {
		if !devstate.Reserved(name) {
			t.Errorf("%s is the bridge's own and devstate.Reserved does not know it", name)
		}
	}
	if devstate.Reserved("dev_request") {
		t.Error("dev_request, an app's tool, is reserved")
	}
}

func TestBrowserTasteProfileResolvesFromProjectRoot(t *testing.T) {
	root := t.TempDir()
	profilePath := filepath.Join(root, ".gofastr", "taste-profile.yml")
	if err := os.MkdirAll(filepath.Dir(profilePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profilePath, []byte("name: custom-studio\nextends: swiss-editorial\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := newDevBridge(devstate.Dir(root), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	res, err := b.browserTasteProfile(t.Context(), map[string]any{})
	if err != nil {
		t.Fatalf("browserTasteProfile: %v", err)
	}
	out, ok := res.(map[string]any)
	if !ok {
		t.Fatalf("unexpected result type %T", res)
	}
	if got, _ := out["source"].(string); got != profilePath {
		t.Fatalf("source = %q, want %q", got, profilePath)
	}
	prof, _ := out["profile"].(*uiaudit.TasteProfile)
	if prof == nil || prof.Name != "custom-studio" {
		t.Fatalf("profile = %+v, want custom-studio", prof)
	}
}
