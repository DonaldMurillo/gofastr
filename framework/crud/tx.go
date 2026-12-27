package crud

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/hook"
)

// runCreate runs fn inside inTx unless canSkipCreateTx allows a standalone
// single-statement create directly on the pool.
func (ch *CrudHandler) runCreate(ctx context.Context, body map[string]any, fn func(ctx context.Context, ch *CrudHandler) error) error {
	if !ch.canSkipCreateTx(ctx, body) {
		return ch.inTx(ctx, fn)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	unhooked := *ch
	if ch.Hooks != nil {
		unhooked.Hooks = &hook.HookRegistry{}
	}
	settled, stop := outliveCancel(withoutAuditOperation(ctx), createSettleTime)
	defer stop()
	return fn(settled, &unhooked)
}

// createSettleTime is how long a create without a transaction may run on
// after its caller cancels.
const createSettleTime = 5 * time.Second

// outliveCancel is ctx, canceled grace after ctx is or by the returned stop.
func outliveCancel(ctx context.Context, grace time.Duration) (context.Context, context.CancelFunc) {
	out, cancel := context.WithCancel(context.WithoutCancel(ctx))
	unwatch := context.AfterFunc(ctx, func() {
		select {
		case <-out.Done():
		case <-time.After(grace):
			cancel()
		}
	})
	return out, func() {
		unwatch()
		cancel()
	}
}

// canSkipCreateTx reports whether a single-row create needs no enclosing
// transaction: no ambient tx, no BeforeCreate/AfterCreate hooks (audit logs
// register AfterCreate), no cascade writes, no belongs_to reference lookups,
// no uploaded files (whose cleanup relies on rollback if scanning the insert
// fails), no transactional outbox or live change sink, no owner/tenant
// row-stamping or read-scope re-query after INSERT, and every key column is
// Go-generated (non-AutoIncrement) so refuseNullKey cannot roll back after
// INSERT.
func (ch *CrudHandler) canSkipCreateTx(ctx context.Context, body map[string]any) bool {
	if ch.inTransaction(ctx) || ch.hasTxCreateExtras() || ch.hasCreateHooks() {
		return false
	}
	if len(uploadedKeys(ctx)) > 0 || ch.hasCascadeWrites(body) || !ch.snapshot().autoKeys {
		return false
	}
	return !ch.needsCreateScopeReads(ctx)
}

func (ch *CrudHandler) hasTxCreateExtras() bool {
	if ch.Outbox != nil || ch.changes != nil || ch.Entity == nil {
		return true
	}
	sc := ch.Entity.Config.Scope
	return sc != nil && (sc.OwnerField != "" || sc.MultiTenant)
}

func (ch *CrudHandler) hasCreateHooks() bool {
	if ch.Hooks == nil {
		return false
	}
	return len(ch.Hooks.HooksFor(hook.BeforeCreate)) > 0 || len(ch.Hooks.HooksFor(hook.AfterCreate)) > 0
}

func (ch *CrudHandler) needsCreateScopeReads(ctx context.Context) bool {
	if serverWrites(ctx) {
		return false
	}
	if ch.Registry != nil && len(ch.referenceRelations()) > 0 {
		return true
	}
	return len(readScopeFilters(ctx, ch.Entity, ch.Registry)) > 0
}

// conn is the transaction ctx carries, else ch.DB, through the cache.
func (ch *CrudHandler) conn(ctx context.Context) DBExecutor {
	ex := ch.DB
	if tx, ok := db.TxFromContext(ctx); ok {
		ex = tx
	}
	return ch.stmts.On(ex)
}

// pool is ch.DB through the handler's statement cache.
func (ch *CrudHandler) pool() DBExecutor { return ch.stmts.On(ch.DB) }

// inTx runs fn in a transaction, or in a savepoint of the one ctx or
// ch.DB already holds, with a handler bound to it.
func (ch *CrudHandler) inTx(ctx context.Context, fn func(ctx context.Context, ch *CrudHandler) error) error {
	ctx = withoutAuditOperation(ctx)
	if tx, ok := db.TxFromContext(ctx); ok {
		opCtx, held := holdCascadeEmits(ctx)
		if err := db.InSavepoint(opCtx, tx, func(ctx context.Context, tx *sql.Tx) error {
			txCh := *ch
			txCh.root = ch.dialectHandle()
			txCh.DB = tx
			return fn(ctx, &txCh)
		}); err != nil {
			return err
		}
		held.release(ctx, ch.DB)
		return nil
	}
	if tx, ok := ch.DB.(*sql.Tx); ok {
		opCtx, held := holdCascadeEmits(ctx)
		if err := db.InSavepoint(opCtx, tx, func(ctx context.Context, _ *sql.Tx) error {
			return fn(ctx, ch)
		}); err != nil {
			return err
		}
		held.release(ctx, ch.DB)
		return nil
	}
	starter, ok := ch.DB.(db.Beginner)
	if !ok {
		opCtx, held := holdCascadeEmits(ctx)
		if err := fn(opCtx, ch); err != nil {
			return err
		}
		held.release(ctx, ch.DB)
		return nil
	}
	tx, err := starter.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	txCh := *ch
	txCh.root = ch.dialectHandle()
	txCh.DB = tx
	txCtx, queue := db.WithTxQueue(ctx, tx)
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	if err := fn(txCtx, &txCh); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	committed = true
	queue.RunAfterCommit()
	return nil
}

// cascadeEmits holds a cascade's child events until the operation succeeds.
type cascadeEmits struct {
	mu      sync.Mutex
	pending []cascadeEmit
}

type cascadeEmit struct {
	ch        *CrudHandler
	ctx       context.Context
	eventType string
	record    any
}

type cascadeEmitsKey struct{}

func holdCascadeEmits(ctx context.Context) (context.Context, *cascadeEmits) {
	held := &cascadeEmits{}
	return context.WithValue(ctx, cascadeEmitsKey{}, held), held
}

func (ch *CrudHandler) emitCascade(ctx context.Context, eventType string, record any) {
	if _, queued := db.CommitQueueFromContext(ctx); !queued {
		if held, ok := ctx.Value(cascadeEmitsKey{}).(*cascadeEmits); ok {
			child := *ch
			held.mu.Lock()
			held.pending = append(held.pending, cascadeEmit{ch: &child, ctx: ctx, eventType: eventType, record: record})
			held.mu.Unlock()
			return
		}
	}
	ch.EmitEvent(ctx, eventType, record)
}

func (held *cascadeEmits) release(ctx context.Context, base DBExecutor) {
	if held == nil {
		return
	}
	held.mu.Lock()
	pending := held.pending
	held.pending = nil
	held.mu.Unlock()
	if outer, ok := ctx.Value(cascadeEmitsKey{}).(*cascadeEmits); ok {
		outer.mu.Lock()
		outer.pending = append(outer.pending, pending...)
		outer.mu.Unlock()
		return
	}
	for _, e := range pending {
		e.ch.DB = base
		e.ch.EmitEvent(e.ctx, e.eventType, e.record)
	}
}
