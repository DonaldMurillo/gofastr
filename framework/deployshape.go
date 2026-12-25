package framework

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/framework/cron"
)

// DeployShape is what the host promises the app: how many copies serve at
// once, whether the disk outlives a deploy, and whether the host stops the
// process when it is idle. The zero value declares nothing, and an app
// that declares nothing gets no deploy shape checks.
type DeployShape = deploy.Shape

// Disk is the lifetime of the disk the app writes to.
type Disk = deploy.Disk

const (
	// DiskPersistent survives restarts and redeploys, and each replica has
	// its own: a server's own disk or a volume mounted on one replica.
	DiskPersistent = deploy.Persistent
	// DiskShared is persistent and the same volume on every replica.
	DiskShared = deploy.Shared
	// DiskEphemeral is wiped on a redeploy, and on some hosts on every
	// restart: a container's own filesystem.
	DiskEphemeral = deploy.Ephemeral
)

// WithDeployShape declares the deploy shape. Each field it sets overrides
// its variable (GOFASTR_REPLICAS, GOFASTR_DISK, GOFASTR_SCALE_TO_ZERO); a
// field left at its zero value is read from the variable. The boot fails on
// a negative replica count or an unknown disk.
func WithDeployShape(s DeployShape) AppOption {
	return func(a *App) {
		a.deployShapeOpt = s
		a.deployShapeSet = true
	}
}

// DeployShape returns the declared deploy shape: WithDeployShape, else the
// GOFASTR_ variables. It is the zero value when they hold a bad value, which
// fails the boot.
func (a *App) DeployShape() DeployShape {
	s, err := resolveDeployShape(a.deployShapeOpt, a.deployShapeSet)
	if err != nil {
		return DeployShape{}
	}
	return s
}

func validateShape(s DeployShape) error {
	if s.Replicas < 0 {
		return fmt.Errorf("framework: deploy shape replicas %d is negative", s.Replicas)
	}
	switch s.Disk {
	case "", DiskPersistent, DiskShared, DiskEphemeral:
		return nil
	}
	return fmt.Errorf("framework: deploy shape disk %q (want persistent, shared or ephemeral)", s.Disk)
}

func resolveDeployShape(opt DeployShape, optSet bool) (DeployShape, error) {
	if !optSet {
		opt = DeployShape{}
	}
	s, err := deployShapeFromEnv(opt)
	if err != nil || !optSet {
		return s, err
	}
	if opt.Replicas != 0 {
		s.Replicas = opt.Replicas
	}
	if opt.Disk != "" {
		s.Disk = opt.Disk
	}
	s.ScaleToZero = s.ScaleToZero || opt.ScaleToZero
	return s, validateShape(s)
}

// deployShapeFromEnv reads each variable whose field the option leaves at
// its zero value, so a bad value in a variable the option overrides is
// ignored.
func deployShapeFromEnv(opt DeployShape) (DeployShape, error) {
	var s DeployShape
	if v := strings.TrimSpace(os.Getenv("GOFASTR_REPLICAS")); v != "" && opt.Replicas == 0 {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return s, fmt.Errorf("framework: invalid GOFASTR_REPLICAS %q (want a whole number)", v)
		}
		s.Replicas = n
	}
	if v := strings.TrimSpace(os.Getenv("GOFASTR_DISK")); v != "" && opt.Disk == "" {
		s.Disk = Disk(strings.ToLower(v))
		if err := validateShape(s); err != nil {
			return s, fmt.Errorf("framework: invalid GOFASTR_DISK %q (want persistent, shared or ephemeral)", v)
		}
	}
	if v := strings.TrimSpace(os.Getenv("GOFASTR_SCALE_TO_ZERO")); v != "" && !opt.ScaleToZero {
		on, err := strconv.ParseBool(v)
		if err != nil {
			return s, fmt.Errorf("framework: invalid GOFASTR_SCALE_TO_ZERO %q (want true or false)", v)
		}
		s.ScaleToZero = on
	}
	return s, nil
}

// DeployFinding is one way the app's setup does not fit its deploy shape.
type DeployFinding = deploy.Finding

// DeployShapeChecker is implemented by a component whose setup depends on
// the deploy shape. When the shape is declared, the app asks each checker
// it holds once, after every plugin and battery Init.
type DeployShapeChecker = deploy.Checker

// AddDeployShapeChecker asks c at boot as it asks a registered plugin or
// battery, for a component the app sets up without registering it. A
// checker that is also registered is asked once.
func (a *App) AddDeployShapeChecker(c DeployShapeChecker) {
	a.shapeCheckers = append(a.shapeCheckers, c)
}

// checkDeployShape refuses the boot when the app's setup does not fit the
// declared shape. The early pass, before migrations, judges only the
// database, which Init cannot change; the final pass, after Init, judges
// everything and logs each finding that only degrades the app.
func (a *App) checkDeployShape(ctx context.Context, final bool) error {
	s, err := resolveDeployShape(a.deployShapeOpt, a.deployShapeSet)
	if err != nil || !s.Declared() {
		return err
	}
	findings := a.sqliteShapeFindings(ctx, s)
	if final {
		if findings, err = a.deployShapeFindings(ctx, s); err != nil {
			return err
		}
	}
	var refused []string
	for _, f := range findings {
		if f.Refuse {
			refused = append(refused, "- "+f.Problem+" "+f.Fix)
		} else if final {
			a.Logger().Warn("deploy shape: "+f.Problem, "fix", f.Fix, "shape", s.String())
		}
	}
	if len(refused) > 0 {
		return fmt.Errorf("the app does not fit its deploy shape (%s):\n%s", s, strings.Join(refused, "\n"))
	}
	if final {
		a.Logger().Info("deploy shape checked", "shape", s.String(), "warnings", len(findings))
	}
	return nil
}

func (a *App) deployShapeFindings(ctx context.Context, s DeployShape) ([]DeployFinding, error) {
	var out []DeployFinding
	out = append(out, a.sqliteShapeFindings(ctx, s)...)
	out = append(out, a.replicaShapeFindings(s)...)
	if a.cronShapeFindingsFn != nil {
		out = append(out, a.cronShapeFindingsFn(s)...)
	}
	out = append(out, a.sharedStateShapeFindings(s)...)
	out = append(out, a.tlsShapeFindings(s)...)
	setup, err := a.setupShapeFindings(ctx, s)
	if err != nil {
		return nil, err
	}
	out = append(out, setup...)
	checkers, err := a.deployShapeCheckers()
	if err != nil {
		return nil, err
	}
	for _, c := range checkers {
		var got []DeployFinding
		err := callModuleSafe(a.Logger(), "deploy shape checker", fmt.Sprintf("%T", c), "check", func() error {
			got = c.CheckDeployShape(s)
			return nil
		})
		if err != nil {
			return nil, err
		}
		out = append(out, got...)
	}
	return uniqueFindings(out), nil
}

// uniqueFindings drops a finding equal to an earlier one, as when a part is
// asked through its holder and on its own.
func uniqueFindings(in []DeployFinding) []DeployFinding {
	var out []DeployFinding
	for _, f := range in {
		if !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

// deployShapeCheckers lists the registered plugins, batteries and mounted
// components that check the shape, then the values the app holds, then the
// added checkers, each once.
func (a *App) deployShapeCheckers() ([]DeployShapeChecker, error) {
	var out []DeployShapeChecker
	add := func(v any) {
		c, ok := v.(DeployShapeChecker)
		if !ok || deploy.NilPointer(c) {
			return
		}
		if slices.ContainsFunc(out, func(o DeployShapeChecker) bool { return deploy.Same(o, c) }) {
			return
		}
		out = append(out, c)
	}
	for _, p := range a.Plugins.All() {
		add(p)
	}
	for _, b := range a.Batteries.registered() {
		add(b)
	}
	if a.role != RoleWorker {
		for _, m := range a.Mountables() {
			add(m)
		}
	}
	held, err := a.heldShapeValues()
	if err != nil {
		return nil, err
	}
	for _, v := range held {
		add(v)
	}
	for _, c := range a.shapeCheckers {
		add(c)
	}
	return out, nil
}

// heldShapeValues lists the stores and workers the app itself holds:
// file storage, the flag store, the embed host and the idempotency and A2A
// stores (left out in a worker, which serves no requests), and the queues.
func (a *App) heldShapeValues() ([]any, error) {
	held := []any{a.Storage, a.currentFlagStore()}
	if a.role != RoleWorker {
		if a.embedHost != nil {
			held = append(held, a.embedHost)
		}
		if a.idempotency != nil {
			held = append(held, a.idempotency.Store)
		}
		if a.a2aCfg != nil && a.resolveA2AStoreFn != nil {
			store, err := a.resolveA2AStoreFn()
			if err != nil {
				return nil, err
			}
			held = append(held, store)
		}
	}
	for _, q := range a.queues {
		held = append(held, q)
	}
	return held, nil
}

// sqliteDatabases reports whether the app's database is SQLite, the first
// non-empty file path among its main or attached databases, and whether the
// main database is in memory. A database that is not SQLite fails the pragma.
func (a *App) sqliteDatabases(ctx context.Context) (isSQLite bool, file string, mainInMemory bool) {
	if a.DB == nil {
		return false, "", false
	}
	rows, err := a.DB.QueryContext(ctx, "PRAGMA database_list")
	if err != nil {
		return false, "", false
	}
	defer rows.Close()
	for rows.Next() {
		var seq int
		var name, f string
		if err := rows.Scan(&seq, &name, &f); err != nil {
			continue
		}
		isSQLite = true
		if name == "main" && f == "" {
			mainInMemory = true
		}
		if file == "" && f != "" {
			file = f
		}
	}
	if rows.Err() != nil {
		return false, "", false
	}
	return isSQLite, file, mainInMemory
}

func (a *App) sqliteShapeFindings(ctx context.Context, s DeployShape) []DeployFinding {
	isSQLite, file, mainInMemory := a.sqliteDatabases(ctx)
	if !isSQLite {
		return nil
	}
	where := "an in-memory SQLite database"
	if file != "" {
		where = "the SQLite file " + file
	}
	var out []DeployFinding
	if s.Replicas > 1 {
		out = append(out, DeployFinding{
			Refuse:  true,
			Problem: fmt.Sprintf("%d replicas cannot share %s: each copy reads and writes its own.", s.Replicas, where),
			Fix:     "Use Postgres, or run 1 replica.",
		})
	}
	if file != "" && s.Disk == DiskEphemeral {
		out = append(out, DeployFinding{
			Refuse:  true,
			Problem: "The data in " + where + " is lost on every redeploy of an ephemeral disk.",
			Fix:     "Use Postgres, or put the file on a persistent volume and declare the disk persistent.",
		})
	}
	if mainInMemory && s.ScaleToZero {
		out = append(out, DeployFinding{
			Problem: "The data in an in-memory SQLite database is lost each time the host stops the idle app.",
			Fix:     "Use Postgres, or a SQLite file on a persistent volume.",
		})
	}
	return out
}

func (a *App) replicaShapeFindings(s DeployShape) []DeployFinding {
	if s.Replicas <= 1 {
		return nil
	}
	var out []DeployFinding
	if len(a.secret) == 0 && a.role != RoleWorker && a.mountsSessionHost() {
		out = append(out, DeployFinding{
			Refuse:  true,
			Problem: "Without an app secret each replica signs UI sessions with its own boot key, so a session from one replica fails on the next.",
			Fix:     "Set GOFASTR_SECRET (or WithSecret) to the same random value of 32 characters or more on every replica.",
		})
	}
	if a.fanout == nil {
		out = append(out, DeployFinding{
			Problem: "Live updates pushed over SSE reach only the browsers connected to the replica that sent them.",
			Fix:     "Attach WithFanout (fanout.NewPostgres or core/fanout.NewRedis), or refresh with data-cui-poll.",
		})
	}
	return out
}

// mountsSessionHost reports whether a mounted host signs sessions with a
// key derived from the app secret.
func (a *App) mountsSessionHost() bool {
	return slices.ContainsFunc(a.Mountables(), func(m Mountable) bool {
		switch m.(type) {
		case interface {
			SetSessionKeys(current []byte, previous ...[]byte)
		}, interface{ SetSessionKey([]byte) }:
			return true
		}
		return false
	})
}

func (a *App) cronShapeFindings(s DeployShape) []DeployFinding {
	if len(a.crons) == 0 {
		return nil
	}
	var out []DeployFinding
	if s.Replicas > 1 && slices.ContainsFunc(a.crons, func(raw any) bool {
		c, ok := raw.(*cron.Scheduler)
		return ok && !c.HasLeaderElection()
	}) {
		out = append(out, DeployFinding{
			Refuse:  true,
			Problem: fmt.Sprintf("Each of the %d replicas fires every cron job, so each job runs %d times.", s.Replicas, s.Replicas),
			Fix:     "Run cron in one GOFASTR_ROLE=worker process that declares GOFASTR_REPLICAS=1, and the replicas as GOFASTR_ROLE=serve, or give the scheduler WithLeaderElection.",
		})
	}
	if s.ScaleToZero {
		out = append(out, DeployFinding{
			Problem: "Cron jobs do not fire while the host has the app stopped.",
			Fix:     "Keep one copy running, or trigger the jobs from the host's own scheduler.",
		})
	}
	return out
}

// sharedStateShapeFindings judges state the app keeps per process unless a
// fanout or database carries it: RBAC grants, module toggles and MCP list
// cursors.
func (a *App) sharedStateShapeFindings(s DeployShape) []DeployFinding {
	if !s.Replicated() {
		return nil
	}
	var out []DeployFinding
	if a.access != nil && a.fanout == nil {
		out = append(out, DeployFinding{
			Refuse:  true,
			Problem: "Without a fanout a Grant or Revoke reaches only the replica that made it, so a revoked permission stays live on the others until they restart.",
			Fix:     "Attach WithFanout (fanout.NewPostgres or core/fanout.NewRedis).",
		})
	}
	if len(a.modules.order) > 0 {
		switch {
		case a.DB == nil:
			out = append(out, DeployFinding{
				Refuse:  true,
				Problem: "Without a database each replica keeps its own module toggles, so enabling a module turns it on in one replica only.",
				Fix:     "Give the app a shared database (WithDB) and a fanout (WithFanout).",
			})
		case a.fanout == nil:
			out = append(out, DeployFinding{
				Problem: "Without a fanout a module enabled or disabled on one replica changes on the others only when they restart.",
				Fix:     "Attach WithFanout (fanout.NewPostgres or core/fanout.NewRedis).",
			})
		}
	}
	if len(a.secret) == 0 && a.mcpAutoMount && a.role != RoleWorker {
		out = append(out, DeployFinding{
			Problem: "Without an app secret each replica signs MCP list cursors with its own key, so a page after the first fails when it reaches another replica.",
			Fix:     "Set GOFASTR_SECRET (or WithSecret) to the same random value of 32 characters or more on every replica.",
		})
	}
	return out
}

func (a *App) tlsShapeFindings(s DeployShape) []DeployFinding {
	tc := a.Config.TLS
	if tc == nil {
		return nil
	}
	var out []DeployFinding
	if tc.AutoCert != nil {
		if s.Replicated() {
			out = append(out, DeployFinding{
				Refuse:  true,
				Problem: "With TLS AutoCert each replica orders its own certificate, and an ACME challenge the load balancer sends to another replica fails.",
				Fix:     "Terminate TLS at the load balancer, or give every replica the same certificate through TLSConfig.Config.",
			})
		}
		if s.Disk == DiskEphemeral {
			out = append(out, DeployFinding{
				Refuse:  true,
				Problem: "TLS AutoCert keeps certificates in " + tc.AutoCert.CacheDir + ", which an ephemeral disk loses, so every redeploy orders new ones and soon hits the issuer's rate limit.",
				Fix:     "Put CacheDir on a persistent volume and declare the disk persistent, or terminate TLS at the host.",
			})
		}
	}
	if tc.LocalCA != nil && (s.Replicated() || s.Disk == DiskEphemeral) {
		out = append(out, DeployFinding{
			Problem: "TLS LocalCA creates its certificate authority in " + tc.LocalCA.Dir + ", so each replica, and each redeploy of an ephemeral disk, has a new one every device must trust again.",
			Fix:     "Use LocalCA on one machine with a persistent disk, or a certificate from a public issuer.",
		})
	}
	return out
}

// setupShapeFindings refuses an unfinished setup wizard on replicas: its
// token and progress live in the process that printed the token.
func (a *App) setupShapeFindings(ctx context.Context, s DeployShape) ([]DeployFinding, error) {
	if !a.servesSetup() {
		return nil, nil
	}
	plan, err := a.planSetup(ctx)
	if err != nil || plan != setupWizard {
		return nil, err
	}
	var out []DeployFinding
	if s.Replicated() {
		out = append(out, DeployFinding{
			Refuse:  true,
			Problem: "The setup wizard keeps its token and progress in one process, so a step that reaches another replica is refused.",
			Fix:     "Finish setup on 1 replica first, or set every required setup value so setup runs headless.",
		})
	}
	if s.ScaleToZero {
		out = append(out, DeployFinding{
			Problem: "The setup wizard loses its token and progress if the host stops the idle app before setup is finished.",
			Fix:     "Set every required setup value so setup runs headless.",
		})
	}
	return out, nil
}

// servesSetup reports whether this run reaches setup: migrate and the
// static export stop before it, and a worker refuses an unfinished setup
// at boot on its own.
func (a *App) servesSetup() bool {
	return !a.migrateOnly && os.Getenv(envExport) == "" && a.role != RoleWorker
}
