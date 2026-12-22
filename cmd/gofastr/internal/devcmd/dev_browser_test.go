package devcmd

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/internal/devstate"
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
func sessionApp(t *testing.T, answers map[string]any) string {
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
	return appAddr(app)
}

func TestBrowserSignsInWithTheAppsSession(t *testing.T) {
	addr := sessionApp(t, map[string]any{
		"ada":  devstate.Session{Name: "sid", Value: "v", Secure: true},
		"eve":  devstate.Refused("no user has the email eve"),
		"odd":  map[string]any{"value": "v"},
		"none": mcp.ToolResult{Content: []mcp.Content{}},
	})
	b := testBridge(t)
	cookie, err := b.signIn(t.Context(), addr, "ada")
	if err != nil || cookie.Name != "sid" || cookie.Value != "v" || !cookie.Secure {
		t.Errorf("ada: %+v, %v", cookie, err)
	}
	for who, want := range map[string]string{"eve": "no user has the email eve", "odd": "answered no session", "none": "answered no session"} {
		if cookie, err := b.signIn(t.Context(), addr, who); err == nil || err.Error() != want && !strings.HasSuffix(err.Error(), want) {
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
}

func TestBridgesHintsSayWhatACallChanges(t *testing.T) {
	want := map[string]effect{
		"dev_status": reads, "dev_output": reads, "browser_page": reads, "browser_screenshot": reads,
		"browser_open": movesBrowser, "browser_audit": movesBrowser,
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
