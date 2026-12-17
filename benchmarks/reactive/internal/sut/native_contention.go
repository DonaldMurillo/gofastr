package sut

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/fixture"
	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/wire"
	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/live"
)

// contention is the native path's optimistic write: the issue screen
// (/i/{id}) shows an issue's status and priority as live fields, with a
// button per value that posts the live mutation below with the version
// the page shows. It is kept apart from the regions because only the
// optimistic-contention workload uses it.
type contention struct {
	env     *Env
	lv      *live.Live
	project *live.Channel
	fields  map[string]*live.Field
	sets    map[string]*live.Mutation // one per column: a mutation is bound to its field
}

// contentionColumns are the columns a contention write sets, in the order
// the issue screen shows them.
var contentionColumns = []string{"status", "priority"}

func newContention(env *Env, lv *live.Live, project *live.Channel) *contention {
	c := &contention{env: env, lv: lv, project: project, fields: map[string]*live.Field{}, sets: map[string]*live.Mutation{}}
	// Every write to issues raises version, the handlers' and this
	// mutation's, so it orders records where updated_at (seconds) cannot.
	lv.VersionColumn("issues", "version")
	for _, col := range contentionColumns {
		c.fields[col] = lv.Field("issues", col, func(_ context.Context, row map[string]any) render.HTML {
			return render.Text(toString(row[col]))
		})
		c.sets[col] = c.fields[col].Mutation("issue-"+col, c.write)
	}
	return c
}

// bumps counts the project channel's bumps on the issue screen.
var bumps = store.New("bench").Int("issue_bumps", 0)

// statusError answers a mutation with its HTTP status.
type statusError int

func (e statusError) Error() string   { return http.StatusText(int(e)) }
func (e statusError) StatusCode() int { return int(e) }

func validValue(column, value string) bool {
	switch column {
	case "status":
		return slices.Contains(fixture.Statuses, value)
	case "priority":
		return slices.Contains(fixture.Priorities, value)
	}
	return false
}

// claimQuery is the conditional update for a column validValue accepted.
func claimQuery(column string) string {
	if column == "priority" {
		return `UPDATE issues SET priority = ?, version = version + 1, updated_at = ? WHERE id = ? AND version = ?`
	}
	return `UPDATE issues SET status = ?, version = version + 1, updated_at = ? WHERE id = ? AND version = ?`
}

// write sets one column of one issue when the caller saw its current
// version. The mutation runs in the App's transaction as the caller, and
// nothing checks write access for it: the caller's Reader must find the
// row, which the read hooks allow only to a member of its team.
func (c *contention) write(ctx context.Context, ch live.Change) error {
	id, err := strconv.Atoi(ch.ID)
	if err != nil || id < 1 || !validValue(ch.Field, ch.Value) {
		return statusError(http.StatusBadRequest)
	}
	issues, err := c.env.App.Reader(ctx, "issues")
	if err != nil {
		return err
	}
	row, err := issues.Get(ch.ID)
	if err != nil {
		return err
	}
	if c.lv.Version("issues", row) != ch.Version {
		return live.ErrConflict
	}
	tx, ok := db.TxFromContext(ctx)
	if !ok {
		return errors.New("contention: no transaction on the mutation's context")
	}
	// Claim the row: of two writers that read the same version, one
	// moves it and the other updates nothing and gets a 409.
	res, err := tx.ExecContext(ctx, claimQuery(ch.Field), ch.Value, time.Now().Unix(), id, toInt(row["version"]))
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return live.ErrConflict
	}
	affected := []int{id}
	if ch.Field == "status" && fixture.Open(toString(row["status"])) != fixture.Open(ch.Value) {
		blocked, err := blockedBy(ctx, tx, id)
		if err != nil {
			return err
		}
		affected = append(affected, blocked...)
	}
	// Plain SQL: tell live data, on the transaction's context so the
	// marks wait for the commit.
	project := toInt(row["project"])
	for _, a := range affected {
		c.lv.Changed(ctx, "issues", itoa(a), map[string]any{"project": project})
	}
	return nil
}

// screen renders the issue screen: the two fields and a button per value.
func (c *contention) screen(ctx context.Context, id int) render.HTML {
	screen := "i:" + itoa(id)
	issues, err := c.env.App.Reader(ctx, "issues")
	if err != nil {
		return RenderScreenState(screen, "error", 0)
	}
	row, err := issues.Get(itoa(id))
	if err != nil {
		return RenderScreenState(screen, wire.ScreenDenied, 0)
	}
	// The screen follows the issue's project through the channel's bump
	// counter, so its fields hear of writes that name their record.
	follow, err := live.Feed(ctx, c.project, live.Params{"project": toString(row["project"])}, "", bumps)
	if err != nil {
		return RenderScreenState(screen, wire.ScreenDenied, 0)
	}
	parts := []render.HTML{RenderScreenState(screen, wire.ScreenOK, 0), follow}
	for _, col := range contentionColumns {
		values := fixture.Statuses
		if col == "priority" {
			values = fixture.Priorities
		}
		f := c.fields[col]
		buttons := []render.HTML{f.Render(ctx, row)}
		for _, v := range values {
			buttons = append(buttons, render.Tag("button", f.Option(ctx, row, c.sets[col], v), render.Text(v)))
		}
		parts = append(parts, render.Tag("div", map[string]string{"data-column": col}, buttons...))
	}
	return render.Join(parts...)
}
