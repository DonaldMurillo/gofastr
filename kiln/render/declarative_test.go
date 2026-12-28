package render_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/kiln/render"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

// --- routes ----------------------------------------------------------

func TestApplyRouteRespondsJSON(t *testing.T) {
	app, _ := newTestApp(t)
	w := world.New()
	w.Routes = append(w.Routes, &world.Route{
		Method: "GET",
		Path:   "/health",
		Action: world.Action{
			Kind: world.ActionRespondJSON,
			Params: map[string]any{
				"status": float64(200),
				"body":   map[string]any{"ok": true},
			},
		},
	})
	if err := render.Apply(app, w); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	res, body := get(t, app.Router(), "/health")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, body = %q", res.StatusCode, body)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("unmarshal: %v body=%q", err, body)
	}
	if got["ok"] != true {
		t.Errorf("body = %v", got)
	}
}

// --- hooks ------------------------------------------------------------

func TestApplyHookValidatesOnCreate(t *testing.T) {
	app, db := newTestApp(t)
	w := world.New()
	w.Entities["posts"] = &world.Entity{
		Name: "posts",
		Fields: []world.Field{
			{Name: "title", Type: "string", Required: true},
		},
	}
	// Refuse posts where title is "spam".
	w.Hooks = append(w.Hooks, &world.Hook{
		ID:     "h1",
		Entity: "posts",
		When:   "before_create",
		Action: world.Action{
			Kind: world.ActionValidate,
			Params: map[string]any{
				"expression": `entity.title != "spam"`,
				"message":    "title cannot be spam",
			},
		},
	})

	if err := render.Apply(app, w); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if err := framework.AutoMigrate(db, app.Registry); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	// Allowed post passes through.
	good := bytes.NewBufferString(`{"title":"hello"}`)
	res := postJSON(t, app.Router(), "/api/posts", good)
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusCreated {
		t.Errorf("good post status = %d", res.StatusCode)
	}

	// Spam post is rejected by the declarative hook.
	bad := bytes.NewBufferString(`{"title":"spam"}`)
	res = postJSON(t, app.Router(), "/api/posts", bad)
	if res.StatusCode < 400 {
		t.Errorf("expected client error for spam, got %d", res.StatusCode)
	}
}

func TestApplyHookConditionGate(t *testing.T) {
	app, db := newTestApp(t)
	w := world.New()
	w.Entities["posts"] = &world.Entity{
		Name: "posts",
		Fields: []world.Field{
			{Name: "title", Type: "string", Required: true},
			{Name: "status", Type: "string"},
		},
	}
	// Validate only when status is "draft".
	w.Hooks = append(w.Hooks, &world.Hook{
		ID:        "h1",
		Entity:    "posts",
		When:      "before_create",
		Condition: `entity.status == "draft"`,
		Action: world.Action{
			Kind: world.ActionValidate,
			Params: map[string]any{
				"expression": `len(entity.title) >= 5`,
				"message":    "draft title too short",
			},
		},
	})
	if err := render.Apply(app, w); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if err := framework.AutoMigrate(db, app.Registry); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	// status != draft → validation skipped.
	body := bytes.NewBufferString(`{"title":"hi","status":"published"}`)
	res := postJSON(t, app.Router(), "/api/posts", body)
	if res.StatusCode >= 400 {
		t.Errorf("non-draft should pass, got %d", res.StatusCode)
	}

	// status == draft + short title → validation runs and fails.
	body = bytes.NewBufferString(`{"title":"hi","status":"draft"}`)
	res = postJSON(t, app.Router(), "/api/posts", body)
	if res.StatusCode < 400 {
		t.Errorf("short draft should fail, got %d", res.StatusCode)
	}
}

// --- helpers ----------------------------------------------------------

func postJSON(t *testing.T, h http.Handler, path string, body io.Reader) *http.Response {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, body)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Result()
}

// Sanity that the framework error path on a validation rejection ends up
// as 4xx in the body.
func TestHookRejectionIncludesMessage(t *testing.T) {
	app, db := newTestApp(t)
	w := world.New()
	w.Entities["posts"] = &world.Entity{
		Name: "posts",
		Fields: []world.Field{
			{Name: "title", Type: "string", Required: true},
		},
	}
	w.Hooks = append(w.Hooks, &world.Hook{
		ID:     "h1",
		Entity: "posts",
		When:   "before_create",
		Action: world.Action{Kind: world.ActionValidate, Params: map[string]any{
			"expression": "false",
			"message":    "always-block-message",
		}},
	})
	if err := render.Apply(app, w); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if err := framework.AutoMigrate(db, app.Registry); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	res := postJSON(t, app.Router(), "/api/posts", bytes.NewBufferString(`{"title":"x"}`))
	out, _ := io.ReadAll(res.Body)
	if !strings.Contains(string(out), "always-block-message") {
		t.Errorf("response missing message: %q", string(out))
	}
}

// --- big integers ------------------------------------------------------

// An integer past 2^53 reaches action params as a json.Number (the
// journal keeps it exact). A respond_json body serves its digits; a
// set_field literal stores them.
func TestActionParamsKeepBigIntegers(t *testing.T) {
	const exact = "9007199254740993"
	app, db := newTestApp(t)
	w := world.New()
	w.Entities["items"] = &world.Entity{Name: "items", Fields: []world.Field{
		{Name: "title", Type: "string"}, {Name: "n", Type: "int"},
	}}
	w.Hooks = append(w.Hooks, &world.Hook{ID: "h1", Entity: "items", When: "before_create", Action: world.Action{
		Kind: world.ActionSetField, Params: map[string]any{"field": "n", "value_literal": json.Number(exact)},
	}})
	w.Routes = append(w.Routes, &world.Route{Method: "GET", Path: "/big", Action: world.Action{
		Kind: world.ActionRespondJSON, Params: map[string]any{"body": map[string]any{"n": json.Number(exact)}},
	}})
	if err := render.Apply(app, w); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if err := framework.AutoMigrate(db, app.Registry); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if _, body := get(t, app.Router(), "/big"); !strings.Contains(body, exact) {
		t.Errorf("GET /big = %s, want n %s", body, exact)
	}
	res := postJSON(t, app.Router(), "/api/items", bytes.NewBufferString(`{"title":"x"}`))
	if out, _ := io.ReadAll(res.Body); res.StatusCode >= 300 {
		t.Fatalf("POST /api/items = %d %s", res.StatusCode, out)
	}
	if _, body := get(t, app.Router(), "/api/items"); !strings.Contains(body, exact) {
		t.Errorf("GET /api/items = %s, want n %s", body, exact)
	}
}

// A respond_json status past 2^53 arrives as a json.Number. It is refused
// like the same status as a float64, never served as a silent 200.
func TestRespondJSONRefusesBigStatus(t *testing.T) {
	app, _ := newTestApp(t)
	w := world.New()
	w.Routes = append(w.Routes, &world.Route{Method: "GET", Path: "/big", Action: world.Action{
		Kind: world.ActionRespondJSON, Params: map[string]any{"status": json.Number("9007199254740993")},
	}})
	if err := render.Apply(app, w); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if res, body := get(t, app.Router(), "/big"); res.StatusCode < 500 {
		t.Errorf("GET /big = %d %q, want a server error", res.StatusCode, body)
	}
}

// Informational 1xx statuses are interim responses, not final JSON
// responses. Over a real HTTP server, writing 103 without a final status
// caused net/http to emit an implicit empty 200 OK.
func TestRespondJSONInformationalStatusOverHTTP(t *testing.T) {
	app, _ := newTestApp(t)
	w := world.New()
	w.Routes = []*world.Route{
		{Method: "GET", Path: "/r100", Action: world.Action{
			Kind: world.ActionRespondJSON, Params: map[string]any{"status": 100, "body": map[string]any{"ok": true}},
		}},
		{Method: "GET", Path: "/r103", Action: world.Action{
			Kind: world.ActionRespondJSON, Params: map[string]any{"status": 103, "body": map[string]any{"ok": true}},
		}},
		{Method: "GET", Path: "/r199", Action: world.Action{
			Kind: world.ActionRespondJSON, Params: map[string]any{"status": 199, "body": map[string]any{"ok": true}},
		}},
		{Method: "GET", Path: "/r201", Action: world.Action{
			Kind: world.ActionRespondJSON, Params: map[string]any{"status": 201, "body": map[string]any{"ok": true}},
		}},
		{Method: "GET", Path: "/r99", Action: world.Action{
			Kind: world.ActionRespondJSON, Params: map[string]any{"status": 99, "body": map[string]any{"ok": true}},
		}},
	}
	if err := render.Apply(app, w); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	srv := httptest.NewServer(app.Router())
	defer srv.Close()

	for _, tc := range []struct {
		path       string
		wantStatus int
		wantBody   string
	}{
		{"/r100", http.StatusInternalServerError, "render failed\n"},
		{"/r103", http.StatusInternalServerError, "render failed\n"},
		{"/r199", http.StatusInternalServerError, "render failed\n"},
		{"/r99", http.StatusInternalServerError, "render failed\n"},
		{"/r201", http.StatusCreated, "{\"ok\":true}\n"},
	} {
		res, err := srv.Client().Get(srv.URL + tc.path)
		if err != nil {
			t.Fatalf("GET %s: %v", tc.path, err)
		}
		raw, err := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if err != nil {
			t.Fatalf("GET %s read body: %v", tc.path, err)
		}
		if res.StatusCode != tc.wantStatus || string(raw) != tc.wantBody {
			t.Errorf("GET %s = %d %q, want %d %q", tc.path, res.StatusCode, string(raw), tc.wantStatus, tc.wantBody)
		}
	}
}

type failingBodyWriter struct {
	header      http.Header
	status      int
	headerCalls int
	writeCalls  int
	writeErr    error
}

func (f *failingBodyWriter) Header() http.Header {
	if f.header == nil {
		f.header = make(http.Header)
	}
	return f.header
}

func (f *failingBodyWriter) WriteHeader(code int) {
	f.headerCalls++
	if f.status == 0 {
		f.status = code
	}
}

func (f *failingBodyWriter) Write([]byte) (int, error) {
	f.writeCalls++
	return 0, f.writeErr
}

// A WriteTo error before headers are written (such as json.Marshal failing
// on an unmarshalable body) must log and answer 500 rather than letting
// net/http emit an implicit empty 200. A WriteTo error after headers are
// written must log without sending a duplicate header or error body.
func TestApplyRouteWriteToErrors(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	app, _ := newTestApp(t)
	w := world.New()
	w.Routes = []*world.Route{
		{Method: "GET", Path: "/bad-chan", Action: world.Action{
			Kind:   world.ActionRespondJSON,
			Params: map[string]any{"status": 201, "body": make(chan int)},
		}},
		{Method: "GET", Path: "/bad-nan", Action: world.Action{
			Kind:   world.ActionRespondJSON,
			Params: map[string]any{"status": 201, "body": math.NaN()},
		}},
		{Method: "GET", Path: "/ok", Action: world.Action{
			Kind:   world.ActionRespondJSON,
			Params: map[string]any{"status": 201, "body": map[string]any{"ok": true}},
		}},
	}
	if err := render.Apply(app, w); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	srv := httptest.NewServer(app.Router())
	defer srv.Close()

	for _, path := range []string{"/bad-chan", "/bad-nan"} {
		logs.Reset()
		res, err := srv.Client().Get(srv.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		raw, err := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if err != nil {
			t.Fatalf("GET %s read body: %v", path, err)
		}
		if res.StatusCode != http.StatusInternalServerError || string(raw) != "render failed\n" {
			t.Errorf("GET %s = %d %q, want 500 %q", path, res.StatusCode, string(raw), "render failed\n")
		}
		logLine := logs.String()
		if !strings.Contains(logLine, "kiln render") || !strings.Contains(logLine, "method=GET") || !strings.Contains(logLine, "path="+path) {
			t.Errorf("GET %s: expected error log with method/path, got %q", path, logLine)
		}
	}

	// Post-header write failure: log the error, do not write a second header or error body.
	// WithoutDefaultMiddleware ensures failingBodyWriter reaches WriteTo directly
	// rather than being buffered by default timeout middleware.
	directApp := framework.NewApp(framework.WithoutDefaultMiddleware())
	directWorld := world.New()
	directWorld.Routes = []*world.Route{
		{Method: "GET", Path: "/ok", Action: world.Action{
			Kind:   world.ActionRespondJSON,
			Params: map[string]any{"status": 201, "body": map[string]any{"ok": true}},
		}},
	}
	if err := render.Apply(directApp, directWorld); err != nil {
		t.Fatalf("Apply direct: %v", err)
	}
	logs.Reset()
	writeErr := errors.New("broken pipe")
	fw := &failingBodyWriter{writeErr: writeErr}
	directApp.Router().ServeHTTP(fw, httptest.NewRequest(http.MethodGet, "/ok", nil))
	if fw.status != http.StatusCreated || fw.headerCalls != 1 {
		t.Errorf("post-header error: status=%d headerCalls=%d, want 201 and 1", fw.status, fw.headerCalls)
	}
	if fw.writeCalls != 1 {
		t.Errorf("post-header error: writeCalls=%d, want 1 (must not append error body)", fw.writeCalls)
	}
	postLog := logs.String()
	if !strings.Contains(postLog, "broken pipe") || !strings.Contains(postLog, "method=GET") || !strings.Contains(postLog, "path=/ok") {
		t.Errorf("post-header error: expected log with broken pipe and method/path, got %q", postLog)
	}
}
