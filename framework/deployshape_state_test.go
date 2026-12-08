package framework

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/framework/access"
)

type wizardSetup struct{ headless bool }

func (wizardSetup) Incomplete(context.Context) (bool, error)       { return true, nil }
func (w wizardSetup) CanRunHeadless(context.Context) (bool, error) { return w.headless, nil }
func (wizardSetup) RunSteps(context.Context) error                 { return nil }
func (wizardSetup) Handler(func(), http.HandlerFunc, http.HandlerFunc) http.Handler {
	return http.NotFoundHandler()
}
func (wizardSetup) SetupURL(string, string) string { return "" }

// shapeVerdict boots app's final deploy shape pass and reports "refuse"
// with the error, "warn" with the log, or "" when nothing was found.
func shapeVerdict(t *testing.T, app *App, logs *bytes.Buffer) (string, string) {
	t.Helper()
	if err := app.checkDeployShape(context.Background(), true); err != nil {
		return "refuse", err.Error()
	}
	if strings.Contains(logs.String(), "level=WARN msg=\"deploy shape:") {
		return "warn", logs.String()
	}
	return "", ""
}

func TestDeployShapeSharedStateAndHostFindings(t *testing.T) {
	clearShapeEnv(t)
	replicas := DeployShape{Replicas: 2}
	cases := []shapeCase{
		{name: "one replica keeps per-process state", shape: DeployShape{Replicas: 1, Disk: DiskPersistent}, want: "", noSecret: true,
			opts: func(*testing.T) []AppOption {
				return []AppOption{WithMCP(), WithGrantStore(access.NewGrantStore(nil, access.NewRolePolicy()))}
			},
			then: func(a *App) { a.RegisterModule(&modStub{name: "reports", init: noopInit}) }},
		{name: "grant store without fanout", shape: replicas, want: "refuse", says: "revoked permission",
			opts: func(t *testing.T) []AppOption {
				return []AppOption{WithGrantStore(access.NewGrantStore(sqliteFileDB(t), access.NewRolePolicy()))}
			}},
		{name: "grant store with fanout", shape: replicas, want: "",
			opts: func(t *testing.T) []AppOption {
				return []AppOption{WithFanout(fanout.NewInProcess()), WithGrantStore(access.NewGrantStore(nil, access.NewRolePolicy()))}
			}},
		{name: "modules without a database", shape: replicas, want: "refuse", says: "module toggles",
			then: func(a *App) { a.RegisterModule(&modStub{name: "reports", init: noopInit}) }},
		{name: "mcp without a secret", shape: replicas, want: "warn", says: "MCP list cursors", noSecret: true,
			opts: func(*testing.T) []AppOption { return []AppOption{WithMCP()} }},
		{name: "autocert on replicas", shape: DeployShape{Replicas: 2, Disk: DiskShared}, want: "refuse", says: "ACME challenge",
			opts: func(*testing.T) []AppOption {
				return []AppOption{WithTLS(TLSConfig{AutoCert: &AutoCertConfig{Domains: []string{"example.com"}, CacheDir: "certs"}})}
			}},
		{name: "autocert on an ephemeral disk", shape: DeployShape{Replicas: 1, Disk: DiskEphemeral}, want: "refuse", says: "rate limit",
			opts: func(*testing.T) []AppOption {
				return []AppOption{WithTLS(TLSConfig{AutoCert: &AutoCertConfig{Domains: []string{"example.com"}, CacheDir: "certs"}})}
			}},
		{name: "autocert on one persistent replica", shape: DeployShape{Replicas: 1, Disk: DiskPersistent}, want: "",
			opts: func(*testing.T) []AppOption {
				return []AppOption{WithTLS(TLSConfig{AutoCert: &AutoCertConfig{Domains: []string{"example.com"}, CacheDir: "certs"}})}
			}},
		{name: "mcp with a secret", shape: replicas, want: "",
			opts: func(*testing.T) []AppOption { return []AppOption{WithFanout(fanout.NewInProcess()), WithMCP()} }},
		{name: "mcp in a worker", shape: replicas, want: "", noSecret: true,
			opts: func(*testing.T) []AppOption {
				return []AppOption{WithRole(RoleWorker), WithFanout(fanout.NewInProcess()), WithMCP()}
			}},
		{name: "local CA on an ephemeral disk", shape: DeployShape{Replicas: 1, Disk: DiskEphemeral}, want: "warn", says: "LocalCA",
			opts: func(*testing.T) []AppOption {
				return []AppOption{WithTLS(TLSConfig{LocalCA: &LocalCAConfig{Dir: "ca"}})}
			}},
		{name: "local CA on replicas", shape: replicas, want: "warn", says: "LocalCA",
			opts: func(*testing.T) []AppOption {
				return []AppOption{WithTLS(TLSConfig{LocalCA: &LocalCAConfig{Dir: "ca"}})}
			}},
		{name: "setup wizard on replicas", shape: replicas, want: "refuse", says: "setup wizard", not: "stops the idle app",
			opts: func(*testing.T) []AppOption { return []AppOption{WithSetup(wizardSetup{})} }},
		{name: "headless setup on replicas", shape: replicas, want: "",
			opts: func(*testing.T) []AppOption {
				return []AppOption{WithFanout(fanout.NewInProcess()), WithSetup(wizardSetup{headless: true})}
			}},
		{name: "setup wizard scaled to zero", shape: DeployShape{Replicas: 1, ScaleToZero: true}, want: "warn", says: "setup wizard",
			opts: func(*testing.T) []AppOption { return []AppOption{WithSetup(wizardSetup{})} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, tc.run)
	}
}

type shapeCase struct {
	name  string
	shape DeployShape
	opts  func(t *testing.T) []AppOption
	then  func(*App)
	want  string
	says  string
	not   string // a finding the logs must not hold

	noSecret bool
}

func (tc shapeCase) run(t *testing.T) {
	var logs bytes.Buffer
	opts := []AppOption{WithDeployShape(tc.shape)}
	if !tc.noSecret {
		opts = append(opts, WithSecret(shapeTestSecret))
	}
	if tc.opts != nil {
		opts = append(opts, tc.opts(t)...)
	}
	app := shapeApp(t, nil, &logs, opts...)
	if tc.then != nil {
		tc.then(app)
	}
	got, text := shapeVerdict(t, app, &logs)
	if got != tc.want || !strings.Contains(text, tc.says) {
		t.Fatalf("got %q, want %q saying %q:\n%s", got, tc.want, tc.says, text)
	}
	if tc.not != "" && strings.Contains(logs.String(), tc.not) {
		t.Fatalf("the logs hold a finding saying %q:\n%s", tc.not, logs.String())
	}
}
