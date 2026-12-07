package framework

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework/cron"
)

// DeployShape is what the host promises the app: how many copies serve at
// once, whether the disk outlives a deploy, and whether the host stops the
// process when it is idle. The zero value declares nothing, and an app
// that declares nothing gets no deploy shape checks.
type DeployShape struct {
	// Replicas is the number of copies of this process that run at once.
	// 0 leaves it undeclared.
	Replicas int
	// Disk says whether files the app writes survive a redeploy. Empty
	// leaves it undeclared.
	Disk Disk
	// ScaleToZero says the host stops the process while no request comes.
	ScaleToZero bool
}

// Disk is the lifetime of the disk the app writes to.
type Disk string

const (
	// DiskPersistent survives restarts and redeploys: a server's own disk
	// or a mounted volume.
	DiskPersistent Disk = "persistent"
	// DiskEphemeral is wiped on a redeploy, and on some hosts on every
	// restart: a container's own filesystem.
	DiskEphemeral Disk = "ephemeral"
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

// Declared reports whether s declares anything.
func (s DeployShape) Declared() bool {
	return s.Replicas != 0 || s.Disk != "" || s.ScaleToZero
}

// String describes s in words, for logs and errors.
func (s DeployShape) String() string {
	var parts []string
	switch {
	case s.Replicas == 1:
		parts = append(parts, "1 replica")
	case s.Replicas > 1:
		parts = append(parts, fmt.Sprintf("%d replicas", s.Replicas))
	}
	if s.Disk != "" {
		parts = append(parts, string(s.Disk)+" disk")
	}
	if s.ScaleToZero {
		parts = append(parts, "scales to zero")
	}
	if len(parts) == 0 {
		return "undeclared"
	}
	return strings.Join(parts, ", ")
}

func (s DeployShape) validate() error {
	if s.Replicas < 0 {
		return fmt.Errorf("framework: deploy shape replicas %d is negative", s.Replicas)
	}
	switch s.Disk {
	case "", DiskPersistent, DiskEphemeral:
		return nil
	}
	return fmt.Errorf("framework: deploy shape disk %q (want persistent or ephemeral)", s.Disk)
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
	return s, s.validate()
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
		if err := s.validate(); err != nil {
			return s, fmt.Errorf("framework: invalid GOFASTR_DISK %q (want persistent or ephemeral)", v)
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
type DeployFinding struct {
	// Refuse stops the boot; otherwise the finding is logged as a warning.
	Refuse bool
	// Problem says what goes wrong on this shape.
	Problem string
	// Fix names the change that makes the setup fit.
	Fix string
}

// DeployShapeChecker is implemented by a plugin or battery whose setup
// depends on the deploy shape. When the shape is declared, the app calls
// CheckDeployShape once, after every plugin and battery Init.
type DeployShapeChecker interface {
	CheckDeployShape(DeployShape) []DeployFinding
}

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
	out = append(out, a.cronShapeFindings(s)...)
	for _, c := range a.deployShapeCheckers() {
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
	return out, nil
}

// deployShapeCheckers lists the registered plugins and batteries that check
// the shape, then the added checkers, each once.
func (a *App) deployShapeCheckers() []DeployShapeChecker {
	var out []DeployShapeChecker
	add := func(v any) {
		c, ok := v.(DeployShapeChecker)
		if !ok {
			return
		}
		if slices.ContainsFunc(out, func(o DeployShapeChecker) bool { return sameChecker(o, c) }) {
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
	for _, c := range a.shapeCheckers {
		add(c)
	}
	return out
}

// sqliteFile reports whether the app's database is SQLite and, when it is
// a file, its path. A database that is not SQLite fails the pragma.
func (a *App) sqliteFile(ctx context.Context) (isSQLite bool, file string) {
	if a.DB == nil {
		return false, ""
	}
	var seq int
	var name string
	err := a.DB.QueryRowContext(ctx, "PRAGMA database_list").Scan(&seq, &name, &file)
	if err != nil {
		return false, ""
	}
	return true, file
}

func (a *App) sqliteShapeFindings(ctx context.Context, s DeployShape) []DeployFinding {
	isSQLite, file := a.sqliteFile(ctx)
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
	if s.Disk == DiskEphemeral {
		out = append(out, DeployFinding{
			Refuse:  true,
			Problem: "The data in " + where + " is lost on every redeploy of an ephemeral disk.",
			Fix:     "Use Postgres, or put the file on a persistent volume and declare the disk persistent.",
		})
	}
	if file == "" && s.ScaleToZero {
		out = append(out, DeployFinding{
			Problem: "The data in an in-memory SQLite database is lost each time the host stops the idle app.",
			Fix:     "Use Postgres, or a SQLite file on a persistent volume.",
		})
	}
	return out
}

// sameChecker reports whether x and y are the same checker. A comparable
// type can still hold a value == panics on, such as a slice in an
// interface field; such a pair counts as different.
func sameChecker(x, y DeployShapeChecker) (same bool) {
	defer func() {
		if recover() != nil {
			same = false
		}
	}()
	return reflect.TypeOf(x) == reflect.TypeOf(y) && reflect.TypeOf(x).Comparable() && x == y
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
	if s.Replicas > 1 && slices.ContainsFunc(a.crons, func(c *cron.Scheduler) bool { return !c.HasLeaderElection() }) {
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
