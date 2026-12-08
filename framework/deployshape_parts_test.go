package framework

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/router"
)

type mountedChecker struct{}

func (*mountedChecker) Mount(*router.Router)                         {}
func (*mountedChecker) CheckDeployShape(DeployShape) []DeployFinding { return refuses("mounted") }

// A component mounted with app.Mount is asked even when it is neither a
// plugin nor a battery.
func TestDeployShapeAsksMountedComponents(t *testing.T) {
	clearShapeEnv(t)
	var logs bytes.Buffer
	app := shapeApp(t, nil, &logs, WithSecret(shapeTestSecret), WithDeployShape(DeployShape{Replicas: 2}))
	app.Mount(&mountedChecker{})
	if err := app.checkDeployShape(context.Background(), true); err == nil || !strings.Contains(err.Error(), "mounted") {
		t.Fatalf("a mounted checker was not asked: %v", err)
	}
}

type innerChecker struct{ id int }

func (*innerChecker) CheckDeployShape(DeployShape) []DeployFinding { return refuses("inner") }

type holdingChecker struct{ part *innerChecker }

func (h holdingChecker) CheckDeployShape(s DeployShape) []DeployFinding {
	return h.part.CheckDeployShape(s)
}

// A part asked through its holder and on its own is reported once.
func TestDeployShapeReportsAFindingOnce(t *testing.T) {
	clearShapeEnv(t)
	var logs bytes.Buffer
	app := shapeApp(t, nil, &logs, WithSecret(shapeTestSecret), WithDeployShape(DeployShape{Replicas: 2}))
	part := &innerChecker{}
	app.AddDeployShapeChecker(holdingChecker{part})
	app.AddDeployShapeChecker(part)
	err := app.checkDeployShape(context.Background(), true)
	if err == nil || strings.Count(err.Error(), "- inner refuses") != 1 {
		t.Fatalf("want the part's refusal once: %v", err)
	}
}

// Migrate, the static export and a worker never serve the setup wizard, so
// an unfinished setup does not stop them.
func TestDeployShapeJudgesSetupOnlyWhereItIsServed(t *testing.T) {
	cases := []struct {
		name   string
		opts   []AppOption
		then   func(*testing.T, *App)
		refuse bool
	}{
		{name: "serve", refuse: true},
		{name: "migrate", then: func(_ *testing.T, a *App) { a.migrateOnly = true }},
		{name: "static export", then: func(t *testing.T, _ *App) { t.Setenv(envExport, t.TempDir()) }},
		{name: "worker", opts: []AppOption{WithRole(RoleWorker)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearShapeEnv(t)
			var logs bytes.Buffer
			opts := append([]AppOption{WithSecret(shapeTestSecret), WithDeployShape(DeployShape{Replicas: 2}), WithSetup(wizardSetup{})}, tc.opts...)
			app := shapeApp(t, nil, &logs, opts...)
			if tc.then != nil {
				tc.then(t, app)
			}
			err := app.checkDeployShape(context.Background(), true)
			if refused := err != nil && strings.Contains(err.Error(), "setup wizard"); refused != tc.refuse {
				t.Fatalf("refused = %v, want %v: %v", refused, tc.refuse, err)
			}
			if !tc.refuse && err != nil {
				t.Fatalf("a run that serves no wizard failed: %v", err)
			}
		})
	}
}

// Registered modules with a database but no fanout are warned on replicas:
// a toggle reaches the others only when they restart.
func TestDeployShapeWarnsModulesWithoutAFanout(t *testing.T) {
	clearShapeEnv(t)
	var logs bytes.Buffer
	app := shapeApp(t, sqliteFileDB(t), &logs, WithSecret(shapeTestSecret))
	app.RegisterModule(&modStub{name: "reports", init: noopInit})
	got := app.sharedStateShapeFindings(DeployShape{Replicas: 2})
	if len(got) != 1 || got[0].Refuse || !strings.Contains(got[0].Problem, "module") {
		t.Fatalf("modules with a database, no fanout: %+v", got)
	}
}

// Flags may run on another goroutine while the boot checks the shape.
func TestDeployShapeReadsTheFlagStoreUnderItsLock(t *testing.T) {
	clearShapeEnv(t)
	var logs bytes.Buffer
	app := shapeApp(t, nil, &logs, WithSecret(shapeTestSecret), WithDeployShape(DeployShape{Replicas: 2}))
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		app.Flags()
	}()
	_ = app.checkDeployShape(context.Background(), true)
	wg.Wait()
}
