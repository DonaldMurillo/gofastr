package framework

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/a2a"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	fembed "github.com/DonaldMurillo/gofastr/framework/embed"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func postA2AWithBearer(t *testing.T, addr, bearer, payload string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, "http://"+addr+"/a2a", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(raw)
}

// Property: a delegated embed grant minted for a third-party framed UI surface
// is refused 403 with Cache-Control no-store on POST /a2a before any skill,
// entity tool, task store call or extended card callback runs, matching /mcp
// and /.debug/*.
func TestA2ARefusesEmbedGrant(t *testing.T) {
	installA2AOwnerExtractor(t)
	var skillRan, cardRan atomic.Bool
	r := router.New()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := req.Context()
			switch req.Header.Get("Authorization") {
			case "Bearer embed-alice":
				ctx = fembed.WithGrant(handler.SetUser(ctx, &a2aTestUser{id: "u-alice"}), fembed.Grant{
					Surface: "widget",
					Subject: "u-alice",
					Scopes:  []string{"notes:read"},
				})
			case "Bearer session-alice":
				ctx = handler.SetUser(ctx, &a2aTestUser{id: "u-alice"})
			}
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	app := NewApp(
		WithDB(sqliteDB(t)),
		WithoutDefaultMiddleware(),
		WithRouter(r),
		WithA2A(A2AConfig{
			Skills: []a2a.Skill{{
				ID: "echo", Name: "Echo", Description: "echo",
				Handler: func(_ context.Context, tc a2a.TaskContext) error {
					skillRan.Store(true)
					return tc.Complete(a2a.TextPart("secret"))
				},
			}},
			ExtendedCard: func(context.Context, string) (map[string]any, error) {
				cardRan.Store(true)
				return map[string]any{"name": "extended"}, nil
			},
		}),
	)
	crudTrue := true
	app.Entity("notes", entity.EntityConfig{
		Table:    "notes",
		Fields:   []schema.Field{{Name: "title", Type: schema.String, Required: true}},
		Exposure: &entity.ExposureConfig{CRUD: &crudTrue, MCP: true},
	}.WithTimestamps(false))
	addr, _ := startOnRandomPort(t, app)

	surfaces := []struct {
		name, payload string
	}{
		{"hand-written skill", `{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{"message":{"role":"ROLE_USER","metadata":{"skill":"echo"},"parts":[{"text":"hi"}]}}}`},
		{"entity skill", a2aSendMessage("list", map[string]any{})},
		{"extended card", `{"jsonrpc":"2.0","id":2,"method":"GetExtendedAgentCard","params":{}}`},
		{"list tasks", `{"jsonrpc":"2.0","id":3,"method":"ListTasks","params":{}}`},
	}
	for _, s := range surfaces {
		t.Run("embed/"+s.name, func(t *testing.T) {
			resp, body := postA2AWithBearer(t, addr, "embed-alice", s.payload)
			if resp.StatusCode != http.StatusForbidden {
				t.Errorf("SECURITY: [audience-embed] %s admitted an embed grant: status=%d body=%s", s.name, resp.StatusCode, body)
			}
			if !strings.Contains(resp.Header.Get("Cache-Control"), "no-store") {
				t.Errorf("%s: Cache-Control = %q, want no-store", s.name, resp.Header.Get("Cache-Control"))
			}
		})
	}
	if skillRan.Load() || cardRan.Load() {
		t.Errorf("SECURITY: [audience-embed] embed grant reached handlers (skillRan=%v cardRan=%v)", skillRan.Load(), cardRan.Load())
	}

	resp, body := postA2AWithBearer(t, addr, "session-alice",
		`{"jsonrpc":"2.0","id":9,"method":"SendMessage","params":{"message":{"role":"ROLE_USER","metadata":{"skill":"echo"},"parts":[{"text":"hi"}]}}}`)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "TASK_STATE_COMPLETED") {
		t.Fatalf("control session caller failed: %d %s", resp.StatusCode, body)
	}
}
