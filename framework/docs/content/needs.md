# Handlers that list what they need (experimental)

> **Experimental:** this is a trial. It covers three hooks, pages, routes that write and background jobs. One app in this repository uses it, and the API may change or go away.

With `framework/experimental/needs`, a hook, a page, a route or a job takes a struct as its second parameter. Each field is one thing the function may do: run one query, write a few columns, read one entity as the caller, queue one kind of job, send one kind of message. The Go compiler refuses the rest, because the function has nothing to call it on.

## A hook

This hook keeps an order's total up to date when a line is added:

```go
type lineNeeds struct {
	Lines  needs.Query[amount]
	Totals needs.Set[orderTotals] `of:"orders"`
}

// One field per result column.
type amount struct{ Amount string }

func (amount) SQL() string {
	return `SELECT CAST(amount AS TEXT) AS amount FROM lines WHERE order_id = $1`
}

// One field per column the hook may write.
type orderTotals struct{ Total string }

type line struct {
	OrderID string `json:"orderId"`
}

func lineAdded(ctx context.Context, n lineNeeds, c needs.Change[line]) error {
	if _, err := n.Totals.Lock(ctx, c.Row.OrderID); err != nil {
		return err
	}
	lines, err := n.Lines.All(ctx, c.Row.OrderID)
	if err != nil {
		return err
	}
	return n.Totals.Row(ctx, c.Row.OrderID, orderTotals{Total: sum(lines)})
}
```

Register it, and give `Check` to the app so that a mistake stops the boot:

```go
n := needs.New(app, app.DB, app.Registry)
n.AfterCreate("lines", lineAdded)
app.WithSeed(n.Check)
```

`AfterCreate`, `AfterUpdate` and `AfterDelete` run in the write's transaction, as [other hooks](hooks-and-transactions.md) do. An error rolls the write back. `Change` holds the row's `ID`, the `Row` as written, the row as it `Was`, and the `Move` when the write is a state move.

If the function tries anything else, the build fails:

```text
n.Email undefined (type lineNeeds has no field or method Email)
unknown field Status in struct literal of type orderTotals
```

## What a field can be

| Field | What it lets the function do | Who may hold it |
|---|---|---|
| `needs.Query[R]` | Run the one `SELECT` that `R`'s `SQL` method returns, with `One` or `All`. It runs as the server: no owner, tenant or access rule applies, and it sees soft-deleted rows and `Hidden` columns. | hooks, jobs; pages and actions on tables whose rows look the same to every caller |
| `needs.Set[C]` with `of:"entity"` | Write the columns `C` names on one row with `Row`, or hold the row's lock with `Lock`. A nil pointer writes `NULL`. It runs no hook and publishes no event. | hooks, jobs |
| `needs.Read[T]` with `of:"entity"` | Read one row with `One`, as `GET` would show it to the caller. `with:"items"` adds a relation, which a second query reads. | hooks, pages, actions |
| `needs.Create[T]` with `of:"entity"` | Add a row with `Row`, as `POST` would for the caller: the same access rules, validation, hooks and events. A nil pointer is left out. An API token also needs the `<table>:write` scope. | actions |
| `needs.Update[T]` with `of:"entity"` | Change a row with `Row`, as `PATCH` would for the caller, with the same rules as `Create`. A nil pointer leaves its column as stored. | actions |
| `needs.Enqueue[J]` | Queue a `J` with `Put`, in the transaction the function runs in. | hooks, actions, jobs |
| `needs.Send[M]` | Hand an `M` to the function that delivers it, with `Now`. | jobs |
| a struct of these | Share a list of needs between functions. | all |

When a hook writes its own row through a `Set`, the response shows the new values.

## A page

`Page` returns a function you call from a screen's `Load`, a record tab or an `http.Handler`:

```go
type receiptNeeds struct {
	Order needs.Read[Receipt] `of:"orders" with:"items"`
}

load := n.Page("/orders/:id/receipt", func(ctx context.Context, n receiptNeeds, id string) (Receipt, error) {
	return n.Order.One(ctx, id)
})
```

Keep `load` on the screen and call it in `Load`. Return `app.ErrNotFound` when `crud.IsNotFound(err)` is true. An order the caller may not see gives the same error as one that does not exist.

## A route that writes

`Action` returns a function that a route calls. This one places an order again:

```go
type againNeeds struct {
	Past  needs.Read[pastOrder]  `of:"orders" with:"items"`
	Order needs.Create[newOrder] `of:"orders"`
	Line  needs.Create[newLine]  `of:"order_items"`
}

// One field per column the caller may write.
type newOrder struct{ CustomerName string }

type newLine struct {
	OrderID, ProductID string
	Quantity           int64
}

again := n.Action("order again", func(ctx context.Context, n againNeeds, id string) (string, error) {
	past, err := n.Past.One(ctx, id)
	if err != nil {
		return "", err
	}
	made, err := n.Order.Row(ctx, newOrder{CustomerName: past.CustomerName})
	if err != nil {
		return "", err
	}
	for _, l := range past.Items {
		if _, err := n.Line.Row(ctx, newLine{OrderID: made, ProductID: l.ProductID, Quantity: l.Quantity}); err != nil {
			return "", err
		}
	}
	return made, nil
})
```

Everything the function does is one transaction. If it returns an error, no row, no event and no job is left behind. A write that failed fails the whole action, even when the function ignores the error. The same holds for a hook and for a job.

An action writes only as its caller. The id in a request is the caller's to choose, so an action has no field that writes past what the caller may write. Columns that only the server sets stay the job of a hook, and `Create` runs the entity's hooks.

Call `again` from your own handler, or give it to `handler.HandlerAdapter` when its third parameter is a request struct. A refused write comes back as a `*handler.Error` with the status, text, reason and fields that the entity's own route would send. A row the caller may not see is a 404, and a token without the scope for a read or a write is a 403. Return `needs.Refuse(409, why)` to answer in your own words.

An action does not check where a form post comes from. Wrap its handler in `handler.RefuseCrossSite`, or mount `auth.CSRF`.

## A background job

`Job` registers the one function that runs a payload type. `Enqueue` of that type is the only way to ask for it:

```go
type receiptMail struct{ OrderID string }

// Optional: a second job with the key of one still waiting is dropped.
func (m receiptMail) Key() string { return m.OrderID }

type mailNeeds struct {
	Order needs.Query[mailedOrder]
	Mail  needs.Send[Mail]
}

n.Job("mail receipt", func(ctx context.Context, n mailNeeds, m receiptMail) error {
	order, found, err := n.Order.One(ctx, m.OrderID)
	if err != nil || !found {
		return err
	}
	return n.Mail.Now(ctx, Mail{To: order.Email, Text: "Total: " + order.Total})
})
```

The payload is stored as JSON and runs later, maybe in another process. Put ids in it and read the rest when the job runs.

A job has no caller, so it reads with `Query`, as the server. It runs in a transaction, unless it holds a `Send`: a message cannot be taken back, so a job that sends does not write or queue anything. A job that fails runs again, so a job that sends can send twice.

The app writes the queue as two methods over [the queue it uses](queue.md), and the function that delivers each kind of message. Both live outside the package that holds the jobs:

```go
type jobs struct{ *queue.DBQueue }

func (q jobs) Put(ctx context.Context, tx *sql.Tx, j needs.Queued) error {
	err := q.EnqueueTx(ctx, tx, queue.Job{Type: j.Name, Payload: j.Payload, UniqueKey: j.Key, UserID: j.Caller})
	if errors.Is(err, queue.ErrDuplicateJob) {
		return nil
	}
	return err
}

func (q jobs) Run(name string, fn func(context.Context, []byte) error) {
	q.RegisterHandler(name, func(ctx context.Context, j queue.Job) error { return fn(ctx, j.Payload) })
}

n.UseQueue(jobs{q})
n.Sender("email", func(ctx context.Context, m Mail) error {
	return mailer.Send(ctx, email.Email{From: from, To: []string{m.To}, Subject: m.Subject, TextBody: m.Text})
})
app.AddQueue(q)
```

## What `Check` refuses

`Check` asks the database which tables each query opens, on SQLite and on Postgres. The app does not start when:

- a query is not a single `SELECT`, or its columns and the struct's fields do not match;
- a `Set` names a column that clients can write too (declare it `ReadOnly`);
- two `Set` types write the same column;
- a `Create` or `Update` names a column the caller cannot write, or a `Create` leaves out a required one;
- an `Update` names the key column, or a state that only a [move](states.md) may change;
- a `Create` or `Update` names an entity without CRUD routes that write, or a `Read` names one with neither CRUD routes nor `Exposure.Reader`;
- a `Set`, `Create` or `Update` holds a decimal column in anything but a string. `Check` does not look for this in a `Query` or a `Read`;
- a function holds a field that the table above does not give to its kind, such as a page with a `Set`;
- a page or an action runs a `Query` on a table that no entity owns, or whose rows depend on who reads them: an owner, a tenant, an access rule, a read hook or a masked field (use `Read`);
- a payload has no job or two, a message has no `Sender` or two, or there are jobs and no queue;
- a payload holds something that would not come back from JSON as it went in, such as an unexported field, an `any` or two fields with one name;
- a job holds a `Send` next to a `Set` or an `Enqueue`;
- a field is anything else, such as a `*sql.DB`.

Until `Check` passes, every function registered here returns an error. A read hook that a plugin adds after `Check` closes the table to a page's or an action's `Query`, which then returns an error.

What a function was given stops working when the function returns, so a goroutine it leaves behind gets `needs.ErrOver`. If the goroutine is in the middle of a read or a write, the function waits for it.

## See what each function can reach

`n.Sites()` lists each function with the tables it reads, the columns it writes, the jobs it queues and the messages it sends. `n.AddTool(app.MCP)` adds the same list to the app's [MCP server](mcp.md) as `app_needs`. It is one of the introspection tools: an app without `WithMCPIntrospection` shows it only under `gofastr dev`. Compare the list in a test, and a change to what a function can reach shows up in review.

Each entry also says what it sets off, in `then`. A `Create` names the entity's hooks and an `Enqueue` names its job, so you can follow a request to the end:

```text
action mail receipt
	read as caller orders
	enqueue mail receipt          then job mail receipt
job mail receipt
	read auth_users
	read orders
	send email
```

A hook registered without `needs` is listed by the name of its Go function, because nothing says what it reaches. One registered with `framework.OnAfterCreate` or its siblings shows as `framework.registerEntityHook[...]`, the wrapper around it. What listens to the entity's events is not listed.

## What it does not stop

- **Other code in the package.** Go lets any function use a package variable or import `os`. Put these functions in a package of their own and call `needstest.Sealed(t)` in its test. The test fails when the package imports `database/sql`, `net/http`, `os` or anything else outside a short list. It also fails on `time.LoadLocation` and `time.Local`, which read the server's time zone files. To allow one, name it: `needstest.Sealed(t, "time.LoadLocation")`.
- **Stored functions.** `SELECT my_function()` shows no table that the function's body reads or writes.
- **Code that does not use `needs`.** An ordinary hook can still write a column that a `Set` claims.
- **What a `Sender` does.** The list says that a job sends to `email`. The function behind that name is ordinary Go.

There is no field yet for deleting a row, making a [state move](states.md), a bulk write, a network call whose answer the function needs, or an environment variable.

## Common mistakes

- **Leaving `Check` out.** Every write to an entity with a hook registered here then fails with `has not passed Check`. Give `n.Check` to `app.WithSeed`.
- **Reading before `Lock`.** On Postgres, two writes to one order at the same time can each sum the lines without the other's. Call `Lock` first, then read.
- **Registering a page or an action after the app has started.** `Check` has already run, so it returns an error. Register them where you register screens.
- **Using `Query` for something the caller owns.** A page or an action is refused for it. In a hook it runs as the server, so do not put what it returns into an error message.
- **Trusting the payload of a job.** Check who may ask before `Put`. The job runs as the server and does whatever its payload says.
