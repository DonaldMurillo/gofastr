package localfirst

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

var (
	errRestore = errors.New("localfirst: the server has deleted this record, so only the server can restore it; put the page that does in Config.Online")
	errLeft    = errors.New("localfirst: this was started by somebody who is not signed in here any more")
	errPurge   = errors.New("localfirst: a purge in the browser does not reach the server; put the page that does it in Config.Online")
)

// watchWrites notes the moves the person makes, which a row alone does not
// tell, and refuses the writes a sync cannot carry.
func (d *device) watchWrites(e *replicated) {
	hooks, name := d.app.HookRegistry(e.name), e.name
	// An entity with BeforeUpdate hooks refuses UpsertOne, so this comes after.
	hooks.RegisterHook(hook.AfterUpdate, func(ctx context.Context, _ any) error {
		id, _ := crud.AuditRecordIDFor(ctx, name)
		what, k := crud.AuditOperationFor(ctx, name, id), key{name, id}
		move, moved := strings.CutPrefix(what, "transition:")
		switch {
		case what == "restore":
			return d.refuseRestore(ctx, k)
		case !moved:
			return nil
		}
		from, _ := crud.AuditPreImageFromContext(ctx)[e.stateWire()].(string)
		return inWrite(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO _localfirst_moves (entity, id, move, state, seq)
				SELECT $1, $2, $3, $4, CAST(value AS INTEGER) FROM _localfirst_state WHERE key = 'seq'`, name, id, move, from)
			return err
		})
	})
	hooks.RegisterHook(hook.BeforeDelete, func(ctx context.Context, data any) error {
		id, ok := data.(string)
		if !ok {
			return fmt.Errorf("localfirst: a delete of %s names a %T, not an id", name, data)
		}
		if crud.AuditOperationFor(ctx, name, id) == "purge" {
			return d.refusePurge(ctx, key{name, id})
		}
		return nil
	})
}

// watchWho refuses writes of somebody who left to every entity with rows of theirs.
func (d *device) watchWho() {
	for _, e := range d.app.Registry.All() {
		if !d.isPersonal(e) {
			continue
		}
		hooks := d.app.HookRegistry(e.GetName())
		for _, at := range []hook.HookType{hook.AfterCreate, hook.AfterUpdate, hook.AfterDelete} {
			hooks.RegisterHook(at, func(ctx context.Context, _ any) error { return d.refuseLeft(ctx) })
		}
	}
}

func inWrite(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, ok := db.TxFromContext(ctx)
	if !ok {
		return errors.New("localfirst: a write ran its hooks outside a transaction")
	}
	return fn(tx)
}

// refuseLeft refuses a write in the name of somebody else than whose copy this
// is. What an app starts beside a request can run on after its person left.
func (d *device) refuseLeft(ctx context.Context) error {
	u, _ := handler.GetUser(ctx)
	who, ok := u.(interface{ GetID() string })
	if !ok {
		return nil
	}
	return inWrite(ctx, func(tx *sql.Tx) error {
		s, err := readSession(ctx, tx)
		if err != nil {
			return err
		}
		in := tenant.GetTenantID(ctx)
		if s.User == nil || s.User.ID != who.GetID() || in != "" && in != s.Tenant {
			return errLeft
		}
		return nil
	})
}

// refuseRestore refuses to bring back a row whose deletion is not waiting
// here any more: the restore's own mark is then its first.
func (d *device) refuseRestore(ctx context.Context, k key) error {
	return inWrite(ctx, func(tx *sql.Tx) error {
		var waits bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM _localfirst_dirty WHERE entity = $1 AND id = $2 AND first < last)
			AND NOT EXISTS (SELECT 1 FROM _localfirst_sent WHERE entity = $1 AND id = $2)`, k.entity, k.id).Scan(&waits)
		if err == nil && !waits {
			return errRestore
		}
		return err
	})
}

// refusePurge refuses to purge a row the server has or had.
func (d *device) refusePurge(ctx context.Context, k key) error {
	return inWrite(ctx, func(tx *sql.Tx) error {
		var ours bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM _localfirst_dirty WHERE entity = $1 AND id = $2)
			AND NOT EXISTS (SELECT 1 FROM _localfirst_base WHERE entity = $1 AND id = $2)
			AND NOT EXISTS (SELECT 1 FROM _localfirst_sent WHERE entity = $1 AND id = $2)`, k.entity, k.id).Scan(&ours)
		if err == nil && !ours {
			return errPurge
		}
		return err
	})
}

// readMoves is the moves of a row that the server has not confirmed, and the
// number of the last one.
func readMoves(ctx context.Context, tx *sql.Tx, k key) (moves []move, last int64, err error) {
	moves, err = scan(ctx, tx, func(rs *sql.Rows) (m move, err error) { err = rs.Scan(&last, &m.Key, &m.From); return },
		`SELECT n, move, state FROM _localfirst_moves WHERE entity = $1 AND id = $2 ORDER BY n`, k.entity, k.id)
	return moves, last, err
}

func dropMoves(ctx context.Context, tx *sql.Tx, k key, last int64) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM _localfirst_moves WHERE entity = $1 AND id = $2 AND n <= $3`, k.entity, k.id, last)
	return err
}
