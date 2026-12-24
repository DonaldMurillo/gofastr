package needs

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
)

// Queued is a job on its way to the queue.
type Queued struct {
	Name    string
	Payload []byte
	Key     string // the payload's Key, when it has one
	Caller  string // the owner id of whoever asked for it
}

// Keyed is a payload that is queued once: a second one with the Key of one still waiting is dropped.
type Keyed interface{ Key() string }

// Queue is what carries jobs; the app writes it over its own queue.
type Queue interface {
	// Put adds j in tx. A Key that is taken is not an error.
	Put(ctx context.Context, tx *sql.Tx, j Queued) error
	// Run gives the workers the function that runs the jobs of one name.
	Run(name string, fn func(ctx context.Context, payload []byte) error)
}

// UseQueue sets the queue the app's jobs go through. Call it before Check.
func (a *App) UseQueue(q Queue) { a.queue = q }

// Job registers fn as the one function that runs a J, which Enqueue[J] adds
// under name. It runs in a transaction, unless its row can Send; a job that
// fails runs again, so one that sends may send twice.
func (a *App) Job[N, J any](name string, fn func(context.Context, N, J) error) {
	s := a.add(kindJob, name, reflect.TypeFor[N](), fn)
	s.takes = reflect.TypeFor[J]()
	s.work = func(ctx context.Context, payload []byte) error {
		var j J
		if err := jsonexact.Unmarshal(payload, &j); err != nil {
			return fmt.Errorf("needs: job %s: its payload: %w", name, err)
		}
		do := func(ctx context.Context) error {
			_, err := run(a, s, &scope{ctx: ctx}, func(ctx context.Context, n N) (struct{}, error) {
				return struct{}{}, fn(ctx, n, j)
			})
			return err
		}
		if s.sends {
			return do(ctx)
		}
		return a.inTx(ctx, do)
	}
}

// Enqueue adds a J for the job that takes it. J is a struct of exported fields, stored as JSON.
type Enqueue[J any] struct {
	_ [0]*Enqueue[J]
	lent
}

// Put adds j in the call's transaction, so the job runs only if that commits.
func (e Enqueue[J]) Put(ctx context.Context, j J) error {
	return e.write(ctx, func(ctx context.Context, tx *sql.Tx) (err error) {
		q := Queued{Name: e.g.effects[0].To}
		if q.Payload, err = json.Marshal(j); err != nil {
			return err
		}
		if k, ok := any(&j).(Keyed); ok {
			q.Key = k.Key()
		}
		if id, ok := owner.Get(ctx); ok {
			q.Caller = fmt.Sprint(id)
		}
		return e.s.app.queue.Put(ctx, tx, q)
	})
}

type sender struct {
	takes reflect.Type
	to    string
	send  func(context.Context, any) error
}

// Sender registers fn as the one function that delivers an M. It is written
// where the mail server or API client is, outside the package that sends.
func (a *App) Sender[M any](to string, fn func(context.Context, M) error) {
	a.senders = append(a.senders, sender{reflect.TypeFor[M](), to, func(ctx context.Context, m any) error { return fn(ctx, m.(M)) }})
}

// Send hands an M to the Sender that takes it. Only a job may hold one: what
// is sent cannot be undone with a transaction.
type Send[M any] struct {
	_ [0]*Send[M]
	lent
}

// Now sends m.
func (s Send[M]) Now(ctx context.Context, m M) error {
	return s.use(ctx, func(ctx context.Context, _ db.Executor) error { return s.g.send(ctx, m) })
}
