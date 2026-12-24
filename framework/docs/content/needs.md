# Handlers that list what they need (experimental)

> **Experimental:** this is a trial. It covers three hooks and pages, one app in this repository uses it, and the API may change or go away.

With `framework/experimental/needs`, a hook or a page takes a struct as its second parameter. Each field is one thing the function may do: run one query, write a few columns, read one entity as the caller. The Go compiler refuses the rest, because the function has nothing to call it on.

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

| Field | What it lets the function do |
|---|---|
| `needs.Query[R]` | Run the one `SELECT` that `R`'s `SQL` method returns, with `One` or `All`. It runs as the server: no owner, tenant or access rule applies, and it sees soft-deleted rows and `Hidden` columns. |
| `needs.Set[C]` with `of:"entity"` | Write the columns `C` names on one row with `Row`, or hold the row's lock with `Lock`. It runs no hook and publishes no event. |
| `needs.Read[T]` with `of:"entity"` | Read one row with `One`, as `GET` would show it to the caller. `with:"items"` adds a relation. |
| a struct of these | Share a list of needs between functions. |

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

## What `Check` refuses

`Check` asks the database which tables each query opens, on SQLite and on Postgres. The app does not start when:

- a query is not a single `SELECT`, or its columns and the struct's fields do not match;
- a `Set` names a column that clients can write too (declare it `ReadOnly`);
- two `Set` types write the same column;
- a decimal column is held in anything but a string;
- a page's struct holds a `Set`;
- a page runs a `Query` on a table that not every caller may read, or that no entity owns (use `Read`);
- a field is anything else, such as a `*sql.DB`.

Until `Check` passes, every hook and page registered here returns an error.

What a function was given stops working when the function returns, so a goroutine it leaves behind gets `needs.ErrOver`.

## See what each function can reach

`n.Sites()` lists each hook and page with the tables it reads and the columns it writes. `n.AddTool(app.MCP)` adds the same list to the app's [MCP server](mcp.md) as `app_needs`. Everyone who can call that server's tools can read it. Compare the list in a test, and a change to what a hook can reach shows up in review.

## What it does not stop

- **Other code in the package.** Go lets any function use a package variable or import `os`. Put these functions in a package of their own and call `needstest.Sealed(t)` in its test. The test fails when the package imports `database/sql`, `net/http`, `os` or anything else outside a short list.
- **Stored functions.** `SELECT my_function()` shows no table that the function's body reads or writes.
- **Code that does not use `needs`.** An ordinary hook can still write a column that a `Set` claims.

There is no field yet for email, jobs, network calls, environment variables or bulk writes, and no way to register a route that writes.

## Common mistakes

- **Leaving `Check` out.** Every write to an entity with a hook registered here then fails with `has not passed Check`. Give `n.Check` to `app.WithSeed`.
- **Reading before `Lock`.** On Postgres, two writes to one order at the same time can each sum the lines without the other's. Call `Lock` first, then read.
- **Registering a page after the app has started.** `Check` has already run, so the page returns an error. Register pages where you register screens.
- **Using `Query` for something the caller owns.** A page is refused for it. In a hook it runs as the server, so do not put what it returns into an error message.
