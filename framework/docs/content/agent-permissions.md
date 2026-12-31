# Agent permissions

Use `battery/agentpermissions` to let people delegate a set of actions to a user-controlled agent. Company policy, the owner's current authority and the owner's explicit consent must all allow the action. An empty policy denies everything.

The package requires SQLite or Postgres, the [auth battery](auth.md), a UI host and a trusted directory of agents and memberships. The application owns registration, agent credentials, and the decision to allow self-management. For example, put credential rotation in the action catalog and call `Check` before rotating. Each agent has one active owner and resource at a time.

## What a user sees

Acme's administrator enables reading builds, starting builds and rotating credentials. Alice owns Atlas Builder and can delegate those three actions for Project Atlas. The permissions page shows a checkbox for each action and marks production deployment as **Blocked by company policy**. Alice can save a selection, allow all available actions, or revoke all access.

A company restriction takes effect on the next authorization check. Narrowing the company policy removes affected grant rows and records who withdrew each permission. Extending the policy later leaves existing approvals unchanged. Every grant is an explicit set, even when the owner uses the **Allow all available actions** button.

## Mount the plugin

In an app with an existing GoFastr UI host, auth manager and SQLite or Postgres database, import `github.com/DonaldMurillo/gofastr/battery/agentpermissions`. For SQLite use the `sqlite3` driver from `github.com/DonaldMurillo/gofastr/sqlite/stdlib`. Register the plugin before initializing the manager. Install middleware once.

```go
access := &agentpermissions.Plugin{
	DB: db, Host: host, Directory: directory,
	Actions: []agentpermissions.Action{
		{Key: "builds:read", Label: "Read build status"},
		{Key: "builds:start", Label: "Start builds"},
		{Key: "credentials:rotate", Label: "Rotate own credentials"},
		{Key: "release:deploy", Label: "Deploy to production"},
	},
}
mgr.Use(access)
if err := mgr.Init(app); err != nil {
	return err
}
app.Use(auth.SessionMiddleware(mgr), auth.CSRF(auth.WithCSRFSecret(csrfKey)))
```

The app implements two `Directory` methods using the supplied transaction. Use company-scoped IDs of 1 to 128 ASCII letters, digits, underscores or hyphens for agents. Start generations at 1. Never reuse a generation after transferring, deleting or recreating an agent.

```go
type Directory interface {
	Viewer(ctx context.Context, tx *sql.Tx, userID string) (agentpermissions.Viewer, error)
	ActiveAgent(ctx context.Context, tx *sql.Tx, company, id string) (agentpermissions.Agent, error)
}
```

- `Viewer` resolves the signed-in person's current company and policy administrator status from trusted membership records.
- `ActiveAgent` resolves a live agent in that company, including its owner, resource, generation and permissions the owner is currently allowed to delegate. Return `sql.ErrNoRows` for an unknown or inactive relationship. Increment the generation whenever an agent changes controller, detaches, or loses authority that must require fresh consent.

Keep the catalog keys stable and never reuse a key for a more powerful action. Changing a display label preserves the existing grant. Every second step the auth manager asks a person for guards the management pages as well: the two-factor plugin, a passkey that `PasskeyConfig.RequiredFor` requires, or your own `TwoFactorChecker`. A session that has not passed it gets 401. The host is responsible for authenticating agent credentials independently and enforcing an authorization check on every action, including queued work.

```go
allowed, err := access.Check(ctx, verifiedPrincipal, "builds:start")
if err != nil || !allowed {
	return errors.New("build access refused")
}
```

Construct `verifiedPrincipal` from verified credentials and the trusted target resource. Never accept a request body, client ID or agent ID alone as proof of identity. Ensure the target passed to the check matches the resource actually used by the operation.

## Optional generated admin CRUD

Both additions are off by default. The company pages work without a registered agent entity. Add the tab only if the app already has an agent profile entity with a single ID matching the directory's ID.

| Screen | What it allows |
|---|---|
| `/admin/agent-policy` | Company administrators with shell access set the maximum delegable actions. Saving a restriction also withdraws affected grants. |
| `/admin/agent-activity` | The same administrators can review company policy, grants, withdrawals and authorization decisions. |
| `/admin/entities/agents/{id}?tab=agent_permissions` | The current owner and company policy administrators can see the responsible account, resource, effective grants and recent activity for this relationship. Only the owner gets a link to change consent. |

The URLs follow the configured admin prefix. The admin gate and company membership are both checked on the two company pages and the policy action. The tab uses the generated app's shared entity extensions, so it also appears on app screens for the same entity. It checks the caller's session and current directory membership independently. Other viewers see an unavailable message.

### Generated apps

For an app generated with auth and admin, add an app-owned Go file. The example assumes the app supplies `directory`, `agentActions` and a function `csrfKey()` that loads a persistent secret. The two generated hooks let you keep the generated files intact.

```go
package main

import (
	"database/sql"

	"github.com/DonaldMurillo/gofastr/battery/agentpermissions"
	"github.com/DonaldMurillo/gofastr/battery/admin"
	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/framework"
)

var agentAccess = &agentpermissions.Plugin{Directory: directory, Actions: agentActions}

func init() {
	agentAccess.AddAgentTab(&appExtensions, "agents") // Optional profile tab.

	var fw *framework.App
	screenRegistrars = append(screenRegistrars, screenRegistrar{
		fn: func(a *framework.App, _ *app.App, _ *sql.DB) { fw = a },
	})
	adminBatteryConfigurators = append(adminBatteryConfigurators, func(cfg *admin.Config) {
		if err := agentAccess.MountGenerated(fw, authMgr, cfg, auth.WithCSRFSecret(csrfKey())); err != nil {
			panic(err)
		}
	})
}
```

Call `agentAccess.Check` in the authorization code for each action.

`MountGenerated` reuses the app's initialized auth manager, mounted UI host and admin database. It mounts the automatic auth routes and scopes CSRF checks to the agent endpoints and admin policy form. Other generated REST and MCP clients keep their current behavior. For multiple UI hosts, set `agentAccess.Host` explicitly.

### Apps already using the plugin

If you registered the plugin with `mgr.Use(access)` and installed CSRF middleware as above, skip `MountGenerated`. Call `access.AddAgentTab(&appExtensions, "agents")` before creating the entity UI and `access.ConfigureAdmin(&adminCfg)` before `admin.New`. These calls are independent.

Keep `agent_allow` and `agent_events` private. Never register them as generic CRUD entities. Limit editable agent fields to profile information. Ownership, generation, resource bindings and credentials require controlled operations. Changing the agent's name must never change who controls it.

## Automatic HTTP routes

The default base path is `/auth`. Both HTML and JSON use the same browser session and CSRF checks.

| Path | Methods | Audience |
|---|---|---|
| `/auth/agents/policy` | GET, POST | Company administrator |
| `/auth/agents/{id}/permissions` | GET, POST | Current user controller |
| `/auth/agents/{id}/activity` | GET | Current user controller |
| `/auth/agents/activity` | GET | Company administrator |

GET with `Accept: application/json` to retrieve a view with `Options`, `Stored` and `Version`. `Stored` includes saved approvals that are temporarily ineligible. Those approvals can become effective again if eligibility returns within the same generation. Saving a selection replaces the entire stored set. Revocation removes all approvals, including those currently unavailable.

Send the returned version back with the form or JSON body and a valid CSRF submission. For JSON, use `Content-Type: application/json`, `Accept: application/json` and the `X-CSRF-Token` header. HTML forms include the CSRF field.

```json
{"version":"<Version from GET>","mode":"custom","actions":["builds:read","builds:start"]}
```

Use `"mode":"all"` or `"mode":"revoke"` without an actions list to select every eligible action or withdraw all. A forbidden or unknown selection returns 400. The JSON parser also rejects duplicate keys, case variants of the same key, unknown fields and trailing values. A stale version returns 409. Reload and review the current selection before resubmitting.

## Audit boundary

Changes and audit events commit together. The database stores the company, agent, owner, generation, target, actor, decision, time and before/after selection for changes. Activity pages show the latest 50 entries, newest first (`TestHistoryBound`). The company view includes policy changes and the effects on individual agents. The owner sees only the current relationship. Checks on resolved principals record allowed and denied decisions. A failed audit write prevents approval.

`App.ExportData` includes the private `agent_allow` and `agent_events` tables. Protect these backups as authorization data. `App.EraseUserData` deletes the user's approvals and replaces matching owner and actor IDs in the history with `[erased]`. The company policy and the decisions themselves remain. Keep agent and resource IDs opaque and handle any personal data in the host directory separately.

For a sensitive database write, call `Check` inside `App.InTx` or a transactional CRUD hook on the same database. Use the context from the callback. The decision and operation share that transaction. A rollback also removes the audit row, so record failed or rolled-back operations separately if you need a durable record of attempts. Only pass contexts with transactions on the configured database.

The host still needs to record authentication failures and operation outcomes, enforce transaction-time checks for sensitive writes, and define audit retention. The built-in routes manage delegation. They do not authenticate agents or grant access to REST or MCP operations automatically.

## Common mistakes

- **Trusting a request's agent ID.** Build the principal from the authenticated credential and bind it to the resource the operation will use. Deny the operation on any error from `Check`.
- **Reusing a generation after a transfer.** Increment the generation in the same transaction that changes the controller. This keeps previous approvals and activity out of the new relationship.
- **Publishing grant or audit rows as CRUD entities.** Use the policy and consent routes. Generic edits would bypass authorization and change history.
- **Mounting the plugin twice.** Use `MountGenerated` once in a generated app, or register the plugin with auth and call `ConfigureAdmin` for the two admin pages.
