package framework

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/a2a"
	"github.com/DonaldMurillo/gofastr/core/featureflag"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/upload"
)

// refuses is a finding naming the component that raised it.
func refuses(tag string) []DeployFinding {
	return []DeployFinding{{Refuse: true, Problem: tag + " refuses.", Fix: "Fix " + tag + "."}}
}

type heldStorage struct{ upload.Storage }

func (heldStorage) CheckDeployShape(DeployShape) []DeployFinding { return refuses("storage") }

type heldIdempotency struct{ middleware.IdempotencyStore }

func (heldIdempotency) CheckDeployShape(DeployShape) []DeployFinding { return refuses("idempotency") }

type heldFlags struct{ featureflag.Store }

func (heldFlags) CheckDeployShape(DeployShape) []DeployFinding { return refuses("flags") }

type heldA2A struct{ a2a.Store }

func (heldA2A) CheckDeployShape(DeployShape) []DeployFinding { return refuses("a2a") }

type heldQueue struct{}

func (heldQueue) Start(context.Context)                        {}
func (heldQueue) Close() error                                 { return nil }
func (heldQueue) CheckDeployShape(DeployShape) []DeployFinding { return refuses("queue") }

func TestDeployShapeAsksHeldValues(t *testing.T) {
	clearShapeEnv(t)
	shape := WithDeployShape(DeployShape{Replicas: 2})
	cases := []struct {
		tag  string
		opts []AppOption
		then func(*App)
	}{
		{tag: "storage", opts: []AppOption{WithFileStorage(heldStorage{})}},
		{tag: "idempotency", opts: []AppOption{WithIdempotency(middleware.IdempotencyConfig{Store: heldIdempotency{}})}},
		{tag: "flags", then: func(a *App) { a.SetFlagStore(heldFlags{}) }},
		{tag: "a2a", opts: []AppOption{WithA2A(A2AConfig{Store: heldA2A{}})}},
		{tag: "queue", then: func(a *App) { a.AddQueue(heldQueue{}) }},
	}
	for _, tc := range cases {
		t.Run(tc.tag, func(t *testing.T) {
			var logs bytes.Buffer
			app := shapeApp(t, nil, &logs, append([]AppOption{shape, WithSecret(shapeTestSecret)}, tc.opts...)...)
			if tc.then != nil {
				tc.then(app)
			}
			err := app.checkDeployShape(context.Background(), true)
			if err == nil || !strings.Contains(err.Error(), tc.tag+" refuses.") {
				t.Fatalf("held %s not asked: %v", tc.tag, err)
			}
		})
	}
}

func TestDeployShapeServeRoleSkipsQueues(t *testing.T) {
	clearShapeEnv(t)
	var logs bytes.Buffer
	app := shapeApp(t, nil, &logs, WithDeployShape(DeployShape{Replicas: 2}), WithSecret(shapeTestSecret), WithRole(RoleServe))
	app.AddQueue(heldQueue{})
	if err := app.checkDeployShape(context.Background(), true); err != nil {
		t.Fatalf("a serve process runs no queue, so its queue is not judged: %v", err)
	}
}

func TestDeployShapeDiskShared(t *testing.T) {
	clearShapeEnv(t)
	t.Setenv("GOFASTR_DISK", "Shared")
	var logs bytes.Buffer
	app := shapeApp(t, nil, &logs)
	if got := app.DeployShape(); got.Disk != DiskShared {
		t.Fatalf("GOFASTR_DISK=Shared: got %+v", got)
	}
}

func TestMCPCursorKeyFollowsTheAppSecret(t *testing.T) {
	clearShapeEnv(t)
	register := func(a *App) {
		for i := range 101 {
			if err := a.MCP.RegisterTool(fmt.Sprintf("tool_%03d", i), "a tool", map[string]any{"type": "object"},
				func(context.Context, map[string]any) (any, error) { return nil, nil }); err != nil {
				t.Fatal(err)
			}
		}
	}
	list := func(a *App, cursor string) map[string]any {
		req := mcp.Request{JSONRPC: "2.0", ID: 1, Method: "tools/list"}
		if cursor != "" {
			req.Params = json.RawMessage(`{"cursor":"` + cursor + `"}`)
		}
		resp := a.MCP.HandleRequest(context.Background(), req)
		if resp.Error != nil {
			t.Fatalf("tools/list: %v", resp.Error)
		}
		raw, _ := json.Marshal(resp.Result)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		return m
	}
	var logs bytes.Buffer
	one := shapeApp(t, nil, &logs, WithSecret(shapeTestSecret))
	two := shapeApp(t, nil, &logs, WithSecret(shapeTestSecret))
	register(one)
	register(two)
	next, _ := list(one, "")["nextCursor"].(string)
	if next == "" {
		t.Fatal("no second page")
	}
	if tools, _ := list(two, next)["tools"].([]any); len(tools) != 1 {
		t.Fatalf("replica two served %d tools on page two, want 1", len(tools))
	}

	// Without a secret each server keeps a random key of its own, never
	// one derived from an empty secret that every server would share.
	lone := shapeApp(t, nil, &logs)
	other := shapeApp(t, nil, &logs)
	register(lone)
	register(other)
	next, _ = list(lone, "")["nextCursor"].(string)
	req := mcp.Request{JSONRPC: "2.0", ID: 1, Method: "tools/list", Params: json.RawMessage(`{"cursor":"` + next + `"}`)}
	if resp := other.MCP.HandleRequest(context.Background(), req); resp.Error == nil {
		t.Fatal("a server without a secret accepted another server's cursor")
	}
}

// A worker answers only /healthz and /readyz, so the stores that serve
// requests (idempotency, A2A, the embed host, mounted components) are not
// judged there; the stores a job can use still are.
func TestDeployShapeWorkerSkipsRequestStores(t *testing.T) {
	clearShapeEnv(t)
	base := []AppOption{WithDeployShape(DeployShape{Replicas: 2}), WithSecret(shapeTestSecret), WithRole(RoleWorker)}
	cases := []struct {
		tag   string
		opts  []AppOption
		then  func(*testing.T, *App)
		asked bool
	}{
		{tag: "idempotency", opts: []AppOption{WithIdempotency(middleware.IdempotencyConfig{Store: heldIdempotency{}})}},
		{tag: "a2a", opts: []AppOption{WithA2A(A2AConfig{Store: heldA2A{}})}},
		{tag: "embed burn store", then: func(t *testing.T, a *App) { a.Mount(&embedMountable{host: newTestEmbedHost(t)}) }},
		{tag: "mounted", then: func(_ *testing.T, a *App) { a.Mount(&mountedChecker{}) }},
		{tag: "storage", opts: []AppOption{WithFileStorage(heldStorage{})}, asked: true},
		{tag: "flags", then: func(_ *testing.T, a *App) { a.SetFlagStore(heldFlags{}) }, asked: true},
		{tag: "queue", then: func(_ *testing.T, a *App) { a.AddQueue(heldQueue{}) }, asked: true},
	}
	for _, tc := range cases {
		t.Run(tc.tag, func(t *testing.T) {
			var logs bytes.Buffer
			app := shapeApp(t, nil, &logs, append(append([]AppOption{}, base...), tc.opts...)...)
			if tc.then != nil {
				tc.then(t, app)
			}
			err := app.checkDeployShape(context.Background(), true)
			if asked := err != nil && strings.Contains(err.Error(), tc.tag); asked != tc.asked {
				t.Fatalf("worker asked %s = %v, want %v: %v", tc.tag, asked, tc.asked, err)
			}
		})
	}
}

// The in-memory idempotency, A2A and embed burn stores refuse 3 web
// replicas, and 3 workers with the same setup pass.
func TestDeployShapeWorkersPassWithInMemoryRequestStores(t *testing.T) {
	clearShapeEnv(t)
	if err := requestStoresApp(t, RoleWorker).checkDeployShape(context.Background(), true); err != nil {
		t.Fatalf("3 workers refused for stores no request reaches: %v", err)
	}
	err := requestStoresApp(t, RoleAll).checkDeployShape(context.Background(), true)
	for _, says := range []string{"in-memory idempotency store", "in-memory A2A store", "embed burn store"} {
		if err == nil || !strings.Contains(err.Error(), says) {
			t.Fatalf("3 web replicas not refused for %q: %v", says, err)
		}
	}
}

// requestStoresApp is an app on 3 replicas in role with the default
// in-memory idempotency and A2A stores and an embed host.
func requestStoresApp(t *testing.T, role Role) *App {
	var logs bytes.Buffer
	app := shapeApp(t, nil, &logs, WithDeployShape(DeployShape{Replicas: 3}), WithSecret(shapeTestSecret), WithRole(role),
		WithIdempotency(middleware.IdempotencyConfig{}), WithA2A(A2AConfig{}))
	app.Mount(&embedMountable{host: newTestEmbedHost(t)})
	return app
}

// The stores the framework builds by default are judged too, not only the
// ones an app passes in.
func TestDeployShapeJudgesDefaultStores(t *testing.T) {
	clearShapeEnv(t)
	cases := []struct {
		name string
		opts []AppOption
		then func(*App)
		says string
	}{
		{name: "idempotency", opts: []AppOption{WithIdempotency(middleware.IdempotencyConfig{})}, says: "in-memory idempotency store"},
		{name: "local uploads", opts: []AppOption{WithFileStorage(upload.NewLocalStorage("uploads"))}, says: "Uploads saved under uploads"},
		{name: "a2a without a database", opts: []AppOption{WithA2A(A2AConfig{})}, says: "in-memory A2A store"},
		{name: "flags", then: func(a *App) { a.Flags() }, says: "in-memory flag store"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			opts := append([]AppOption{WithDeployShape(DeployShape{Replicas: 2}), WithSecret(shapeTestSecret)}, tc.opts...)
			app := shapeApp(t, nil, &logs, opts...)
			if tc.then != nil {
				tc.then(app)
			}
			_, text := shapeVerdict(t, app, &logs)
			if !strings.Contains(text, tc.says) {
				t.Fatalf("want a finding saying %q:\n%s", tc.says, text)
			}
		})
	}
}

func TestDeployShapeAsksTheMountedEmbedHost(t *testing.T) {
	clearShapeEnv(t)
	var logs bytes.Buffer
	app := shapeApp(t, nil, &logs, WithDeployShape(DeployShape{Replicas: 2}), WithSecret(shapeTestSecret))
	app.Mount(&embedMountable{host: newTestEmbedHost(t)})
	if got, text := shapeVerdict(t, app, &logs); got != "refuse" || !strings.Contains(text, "embed burn store") {
		t.Fatalf("got %q:\n%s", got, text)
	}
}

// The A2A store is built once, so the store the deploy shape check judges
// is the store the A2A server serves.
func TestA2AStoreIsResolvedOnce(t *testing.T) {
	clearShapeEnv(t)
	var logs bytes.Buffer
	app := shapeApp(t, nil, &logs, WithA2A(A2AConfig{}))
	first, err := app.resolveA2AStore()
	if err != nil || first == nil {
		t.Fatalf("resolveA2AStore = %v, %v", first, err)
	}
	if again, _ := app.resolveA2AStore(); again != first {
		t.Fatal("a second resolveA2AStore built another store")
	}
}
