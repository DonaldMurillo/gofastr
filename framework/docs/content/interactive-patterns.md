# Interactive patterns

GoFastr's runtime drives in-page interactivity through `data-cui-*` and `data-hui-*` attributes on regular server-rendered HTML—no hand-written JS required. Use the Go helpers in `core-ui/interactive` and `framework/ui`, or write attributes directly for custom islands.

For the wider reactivity ladder (signals → RPC → polling → SSE), see [Reactivity model](reactivity.md) and [Runtime contract](runtime-contract.md).

## Client-only patterns (no server round-trip)

- **Signals:** Named client values mutated via `interactive.SetLocal`, `IncLocal`, `ToggleLocal` (`data-cui-signal-set="name:val"`, `data-cui-signal-inc="name[:delta]"`, `data-cui-signal-toggle="name"`). Elements with `data-cui-signal="name"` update automatically (add `data-cui-flash-on-update` for a reduced-motion-safe highlight).
- **Controls:**
  - `ui.Counter` (`Slice` or `SignalName`, configurable `Step`).
  - `ui.Tabs` (signal-driven tabs; opt-in `StateAttrs`, `ID`, and `VacateHidden` to keep hidden panels out of DOM—leave `VacateHidden` off if server pushes move tabs before user interaction).
  - `ui.SignalToggle` (`role="switch"` bound to `"true"`/`"false"`).
  - `ui.Collapsible` (native `<details>`, optional `Name` for native exclusive accordions).
  - `ui.CopyButton` (`Target` element ID, clipboard copy + screen-reader status).
  - `ui.PasswordInput` (show/hide toggle, `spellcheck="false"`, `autocapitalize="off"`), `ui.OneTimeCode` (segmented per-digit inputs backed by a canonical `autocomplete="one-time-code"` text input, optional `GroupSize`), `ui.TextArea` (`Autogrow: true`).
  - `preset.ToastStack` (bottom-right auto-dismissing notifications), `ui.ThemeToggle` / `ui.ThemePicker`, `ui.AnchoredRail` / `ui.TableOfContents` (scroll spy + mobile `PhoneSheet`).
- **Dropdowns & panes:** `interactive.Dropdown(trigger, panel)` for click-toggle panels; `interactive.OpenPaneOnClick` / `ClosePaneOnClick` / `SwapPaneOnClick` / `PaneKey` for `ui.PaneHost` (see [pane-host.md](pane-host.md)); `interactive.OpenOnClick` / `ToastOnClick` for widgets and toasts:

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/core-ui/interactive"
import "github.com/DonaldMurillo/gofastr/framework/ui"
-->
```go
interactive.OpenOnClick(ui.Button(ui.ButtonConfig{Label: "Edit"}), "edit-drawer")
interactive.ToastOnClick(ui.Button(ui.ButtonConfig{Label: "Saved!"}),
    interactive.Toast{Variant: "success", Title: "Saved", TTLMs: 5000})
```

## RPC-backed patterns

Build an `interactive.Action` with `Get`, `Post`, `Put`, `Patch`, or `Delete`, then chain modifiers and attach via `OnClick`, `OnSubmit`, `LiveSearch`, or `.Attrs()` (preferred when passing `ExtraAttrs` to `ui.Button`):

<!-- gofastr:compile
stmt: _ = del
import "github.com/DonaldMurillo/gofastr/framework/ui"
import "github.com/DonaldMurillo/gofastr/core-ui/interactive"
-->
```go
del := ui.Button(ui.ButtonConfig{Label: "Delete", Variant: ui.ButtonDanger,
    ExtraAttrs: interactive.Delete("/api/items/42").
        WithConfirm("Delete this item?").
        OnSuccess(interactive.SetSignal("items")).Attrs()})
```

| Helper / modifier | What it does |
|---|---|
| `OnClick(el, action)` | Button click → `fetch()` with CSRF token forwarding |
| `OnSubmit(form, action)` | Intercepts `<form>` submit → JSON (or multipart) `fetch()` |
| `LiveSearch(form, action, debounceMs)` | Debounced `input` trigger (default 250ms) for search & filter forms |
| `.WithBody(json)` | Attaches a validated static JSON body to a non-form RPC |
| `.WithConfirm(msg)` / `.WithConfirmDialog(Confirm{Title, Message, Accept, Danger, If})` | Pre-flight themed confirmation dialog (Cancel focused by default); also `ui.MenuItem.Confirm` |
| `.OnSuccess(interactive.SetSignal(name))` | Writes response into `interactive.BindHTML` / `BindText` / `BindAttr` regions |
| `.OnSuccess(interactive.Navigate(path))` | Cache-bypassing SPA navigation; pair with server-side `ui.InvalidateScreens(w, "/orders")` to evict other cached routes |
| `.OnSuccess(interactive.AfterText(s), interactive.AfterDisable())` | One-shot button text swap + disable after 2xx |
| `.OnSuccess(interactive.ScrollTo(sel))` / `PushState(path)` | Smooth-scroll or `pushState` URL update after 2xx (server `X-Gofastr-Push-State` wins) |
| `.OnSuccessToast(title)` / `.OnSuccessToastAction(label, next)` | Success toast (survives navigation) with optional Undo action (server equivalent: `ui.AddToast` + `interactive.NewToastAction`) |
| `.OnErrorToast(title)` | Shows an error toast with the server's JSON `error` message on non-2xx |
| `interactive.EditToggle` / `CancelEdit` | Signal helpers for click-to-edit forms |
| `ui.OptimisticAction` / `ui.ToggleAction` | Immediate visual commit + background RPC + rollback on failure (see [optimistic-ui.md](optimistic-ui.md)) |

### Themed confirmation modal (`ui.ConfirmAction`)

When a destructive action needs a richer body than `WithConfirmDialog`, `ui.ConfirmAction` returns a `(trigger, modal)` pair—mount `modal` once at startup via `widget.Mount` and register your RPC handler:

```go
trigger, modal := ui.ConfirmAction(ui.ConfirmActionConfig{
    Name: "delete-user-42", TriggerLabel: "Delete",
    Title: "Delete user?", Body: "This permanently removes the user.",
    RPCPath: "/users/42/delete", SuccessSignal: "users-list",
})
```

## Polling (passive freshness)

For counters, statuses, and dashboards that refresh on a cadence without holding an SSE connection:

```html
<div data-cui-poll="30s" data-cui-poll-src="/islands/orders/today">
  …initial SSR content…
</div>
```

- `data-cui-poll` accepts a Go duration (`5s` minimum), jitters automatically, pauses on hidden tabs, and backs off up to 5× on errors. Use read-only endpoints only.
- Widgets use `Builder.Poll(interval)` to refresh `/state` on a cadence (see [widgets.md](widgets.md)).

## Sortable list and Kanban

Drag a row by its grip with a mouse, pen or touch. On a keyboard, press
`Space` to grab, use the arrows to move, then `Space` to drop or `Esc` to
cancel. The same list supports three ways to keep the order.

**Local.** With just a label and items, a drop changes the displayed order
without sending a request. Reloading restores the server-rendered order.

```go
ui.SortableList(ui.SortableListConfig{Label: "Agenda", Items: items})
```

**Save with a form.** Give the list a `Name` and put it inside `ui.Form`.
Drag as many times as you like. Only submitting the form sends the keys.

```go
ui.Form(ui.FormConfig{Ctx: ctx, Action: "/priorities", SubmitLabel: "Save order"},
    ui.SortableList(ui.SortableListConfig{
        Label: "Release priorities", Name: "priorities", Items: items,
    }),
    ui.Button(ui.ButtonConfig{Type: "reset", Label: "Reset"}),
)
```

Each row carries a hidden input. A native POST sends `priorities=export&priorities=retry`
alongside the other fields. After `req.ParseForm()`, read `req.PostForm["priorities"]`
for the ordered slice, not `PostFormValue`, which returns only the first key.
An empty list sends no values. Validate that each allowed key appears exactly
once before saving. Reset restores the rendered order without a request.
After a successful save, render the saved list again to make it the new reset
point. For linked columns, give each list a distinct `Name` inside the same form.

**Autosave.** Set `RPCPath` instead of `Name`. Supplying both panics at render.
Each changed drop POSTs `order=<comma-separated keys>` and reverts on failure.
Use stable, comma-free keys for this wire format. Columns sharing a `Group`
must use the same save mode. Moving across columns also sends `container=<id>`
and `moved=<key>`.

```go
ui.SortableList(ui.SortableListConfig{
    Label:       col.Title,
    Group:       "board-1",        // omit for standalone single-list reorder
    Container:   col.ID,           // unique per column; empty columns still accept drops
    RPCPath:     "/api/board/move",
    Version:     boardVersion,     // optional: enables 409 conflict reconciliation
    ConflictRPC: "/api/board/conflict?container=" + col.ID,
    Items:       col.Items,
})
```

Drag the grip to see a floating preview and a line where the row will land.
By default the preview shows `Label`, even when `Content` renders a rich row.
Set `Preview` to `render.HTML` to design the floating card independently:

```go
ui.SortableItem{
    Key: "retry", Label: "Fix checkout retries",
    Preview: ui.Cluster(ui.ClusterConfig{Align: ui.AlignCenter},
        ui.StatusBadge(ui.StatusBadgeConfig{Label: "Bug", Variant: ui.StatusDanger}),
        render.Text("Fix checkout retries"),
    ),
}
```

Use `render.Text(title)` for a plain, escaped preview. Keep the markup
presentational: the runtime copies the preview template, strips IDs and
keeps the copy inert. Keyboard and screen reader users still get `Label`.

The list keeps its order until release. Rows then slide into place without
waiting for the save. Reduced motion skips the animation, not the preview.

When `Version` is set:
- Call `ui.RenewSortableVersion(w, newVersion)` on 2xx moves and on `ConflictRPC` responses so subsequent moves carry the updated token.
- On `409 Conflict` with the standard JSON error envelope (`{"error":"..."}`), the runtime announces the message, fetches `ConflictRPC` (`ui.SortableListItems`), and reconciles the column instead of a blind rollback. See [optimistic-ui.md](optimistic-ui.md).

### Rows that hold links, buttons or fields

By default the list is a `listbox` and each row is a focusable `option`. An option cannot hold controls: axe reports `nested-interactive`, and a screen reader in a listbox never reaches the card's link. Set `InteractiveItems` when an item's `Content` holds anything a reader can press or type into:

```go
ui.SortableList(ui.SortableListConfig{
    Label:            "Backlog",
    RPCPath:          "/api/backlog/reorder",
    InteractiveItems: true,
    Items: []ui.SortableItem{{
        Key:   issue.ID,
        Label: issue.Title, // names the grip: "Drag <Label>"
        Content: render.Join(
            ui.Link(ui.LinkConfig{Href: "/issues/" + issue.ID, Text: issue.Title}),
            ui.Button(ui.ButtonConfig{Label: "Assign"}),
        ),
    }},
})
```

The list is then a plain `<ol>` of `<li>` rows. Each row starts with a grip `<button>` named from `SortableDragLabel`, and that button is the only thing that moves the row: Space or Enter on it grabs, the arrows move, Space or Enter drops and Escape cancels, with the same announcements as the default list. The grip carries `aria-pressed`, `true` while it holds its row, and a pointer drag starts on it alone. The row is no tab stop. Tab walks grip, then the card's own controls, then the next grip, and Space or Enter on a card's button presses that button. Commits, version renewal and the 409 refresh are unchanged.

Common mistake: setting `InteractiveItems` on the list but not on the `ui.SortableListItems` the `ConflictRPC` returns. The refreshed rows then come back as listbox options inside a plain list. Pass the same config to both.

## Writing a hand-written island, end to end

Four gotchas when writing raw `data-cui-*` attributes yourself:

1. **Register the RPC route yourself.** Only `widget.Mount` auto-registers routes. A hand-written `data-cui-rpc="/islands/products/filter"` needs `app.Router().Post("/islands/products/filter", handler)` or clicks silently 404.
2. **JSON keys come from `name`, not `id`.** Non-multipart RPC forms serialize to JSON using each control's `name` attribute.
3. **`data-cui-rpc-trigger="input"` already covers `<select>`, checkboxes, and radios.** There is no `change` trigger—set `data-cui-rpc-debounce-ms="1"` on a `<select>` for instant firing.
4. **Route params:** `app.Router()` (Go `ServeMux`) requires `{id}`; screen routes (`app.Register` / `ScreenGroup`) accept either `:id` or `{id}`.

## Complex interactive components & presence dots

- **Built-in interactive components:** `ui.Carousel`, `ui.Combobox`, `ui.CommandPalette` (supports server `RPCPath` returning `ui.PaletteResults` or `Search: true` site search; render per-request trigger via `ui.CommandPaletteTrigger`), `ui.DatePicker`, `ui.FileDropzone`, `ui.Gallery` + `ui.Lightbox`, `ui.Menu`, `ui.MultiSelect`, `ui.NotificationBell`, `ui.Popover`, `ui.RangeSlider`, `ui.Slider`, `ui.SortableList`, `ui.TagInput`, `ui.Tree`, `ui.NetworkRetryBanner`.
- **Presence dots:** `ui.Avatar` / `ui.AvatarGroup` render semantic status dots (`AvatarOnline`, `AvatarAway`, `AvatarBusy`, `AvatarOffline`); pair with `core-ui/island` presence topics for live rosters (see [presence.md](presence.md)):

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/framework/ui"
-->
```go
ui.AvatarGroup(ui.AvatarGroupConfig{
    Avatars: []ui.AvatarConfig{
        {Name: "Ada Lovelace", Status: ui.AvatarOnline},
        {Name: "Grace Hopper", Status: ui.AvatarAway},
        {Name: "Alan Turing",  Status: ui.AvatarBusy, StatusLabel: "In a review"},
    },
})
```

## Common mistakes

- **Forgetting to mount a hand-written `data-cui-rpc` endpoint.** Raw RPC URLs aren't auto-registered—check server logs for 404s.
- **Decoding RPC JSON by input `id` instead of `name`.** Browser form serialization uses `name`.
- **Modeling in-page state as routes or `location.href`.** Keep tabs, expands, and embedded table state on the current route (islands or query params).
- **Duplicating sort/filter/pagination math in JS.** Let the server compute and return HTML fragments.
- **Comparing a signal with only one type.** `data-cui-signal-set` stores a string (`"true"`), `-toggle` stores a boolean and `-inc` stores a number. A reducer that reads the signal should accept each form its elements write.
- **Delivering user-action responses over SSE.** Return the result directly in the HTTP RPC response; SSE is push-only for background updates.
