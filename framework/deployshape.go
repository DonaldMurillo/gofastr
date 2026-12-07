package framework

import (
	"context"
	"fmt"
	"os"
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

// WithDeployShape declares the deploy shape, overriding GOFASTR_REPLICAS,
// GOFASTR_DISK and GOFASTR_SCALE_TO_ZERO. The boot fails on a negative
// replica count or an unknown disk.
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
	if optSet {
		return opt, opt.validate()
	}
	var s DeployShape
	if v := os.Getenv("GOFASTR_REPLICAS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return s, fmt.Errorf("framework: invalid GOFASTR_REPLICAS %q (want a whole number)", v)
		}
		s.Replicas = n
	}
	if v := os.Getenv("GOFASTR_DISK"); v != "" {
		s.Disk = Disk(strings.ToLower(v))
		if err := s.validate(); err != nil {
			return s, fmt.Errorf("framework: invalid GOFASTR_DISK %q (want persistent or ephemeral)", v)
		}
	}
	if v := os.Getenv("GOFASTR_SCALE_TO_ZERO"); v != "" {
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
// depends on the deploy shape. The app calls CheckDeployShape at boot,
// before migrations, when the shape is declared.
type DeployShapeChecker interface {
	CheckDeployShape(DeployShape) []DeployFinding
}

// checkDeployShape refuses the boot when the app's setup does not fit the
// declared shape, and logs each finding that only degrades it.
func (a *App) checkDeployShape(ctx context.Context) error {
	s, err := resolveDeployShape(a.deployShapeOpt, a.deployShapeSet)
	if err != nil {
		return err
	}
	if !s.Declared() {
		return nil
	}
	findings := a.deployShapeFindings(ctx, s)
	var refused []string
	for _, f := range findings {
		if f.Refuse {
			refused = append(refused, "- "+f.Problem+" "+f.Fix)
			continue
		}
		a.Logger().Warn("deploy shape: "+f.Problem, "fix", f.Fix, "shape", s.String())
	}
	if len(refused) > 0 {
		return fmt.Errorf("the app does not fit its deploy shape (%s):\n%s", s, strings.Join(refused, "\n"))
	}
	a.Logger().Info("deploy shape checked", "shape", s.String(), "warnings", len(findings))
	return nil
}

func (a *App) deployShapeFindings(ctx context.Context, s DeployShape) []DeployFinding {
	var out []DeployFinding
	out = append(out, a.sqliteShapeFindings(ctx, s)...)
	out = append(out, a.replicaShapeFindings(s)...)
	out = append(out, a.cronShapeFindings(s)...)
	for _, p := range a.Plugins.All() {
		if c, ok := p.(DeployShapeChecker); ok {
			out = append(out, c.CheckDeployShape(s)...)
		}
	}
	for _, b := range a.Batteries.registered() {
		if c, ok := b.(DeployShapeChecker); ok {
			out = append(out, c.CheckDeployShape(s)...)
		}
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
	return out
}

func (a *App) replicaShapeFindings(s DeployShape) []DeployFinding {
	if s.Replicas <= 1 {
		return nil
	}
	var out []DeployFinding
	if len(a.secret) == 0 {
		out = append(out, DeployFinding{
			Refuse:  true,
			Problem: "Without an app secret each replica signs sessions with its own boot key, so a session from one replica fails on the next.",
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

func (a *App) cronShapeFindings(s DeployShape) []DeployFinding {
	if len(a.crons) == 0 {
		return nil
	}
	var out []DeployFinding
	if s.Replicas > 1 && slices.ContainsFunc(a.crons, func(c *cron.Scheduler) bool { return !c.HasLeaderElection() }) {
		out = append(out, DeployFinding{
			Refuse:  true,
			Problem: fmt.Sprintf("Each of the %d replicas fires every cron job, so each job runs %d times.", s.Replicas, s.Replicas),
			Fix:     "Run cron in one GOFASTR_ROLE=worker process and the replicas as GOFASTR_ROLE=serve, or give the scheduler WithLeaderElection.",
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
