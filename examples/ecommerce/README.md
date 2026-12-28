# ShopFront: the declaration-driven flagship

This is the largest example in the repo and the proof of the framework's
thesis: a complete storefront described **once** in
[`gofastr.yml`](gofastr.yml): 5 related entities (categories, products,
orders, order_items, reviews), a themed 8-screen UI, custom endpoints,
seed data, middleware, and a plugin, all emitted as runnable Go by a
single command. Nothing under `app/` is hand-written.

## What it proves

One app spec fans out into every surface: auto-migrated SQL schema,
REST CRUD with validation and cursor pagination, OpenAPI, 25 MCP tools
for agents, and a server-rendered themed storefront. All of it is
asserted live by [`flagship_test.go`](flagship_test.go), which
regenerates `app/` from the app spec, builds the binary, boots it, and
hits each surface, so the proof never depends on a stale checkout.

## Secure by default

The app generator ships with auth enabled (`app.auth.enabled: true`) and the
customer-PII entities, `orders` and `order_items`, owner-scoped via
`owner_field: user_id`. The framework stamps the owner on create and
scopes every list/get/update/delete (REST *and* MCP) to the requesting
user, failing closed with 401 when no owner can be derived.
`TestOrdersOwnerScoped` pins this. (The first cut shipped insecure;
git history has the full story of the fix.)

## Regenerate and run

```sh
cd examples/ecommerce
gofastr generate app gofastr.yml --force   # re-emits app/ from the app spec (output_dir: app)
gofastr dev --dir app                         # hot-reload dev server on localhost:8080
```

`app/` is committed, owned Go. `output_dir: app` in the app spec puts the
app in a subpackage so the example also hosts its own test files.

## Read next

- [`flagship_test.go`](flagship_test.go): the end-to-end proof.
- [`gofastr.yml`](gofastr.yml): the entire input.

## Verify before pushing

Run `gofastr verify examples/ecommerce/app` from the repository root. See
[the example checks](../README.md#check-an-example) for coverage and production requirements.
