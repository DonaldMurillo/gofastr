package main

import (
	"context"
	"database/sql"
	"encoding/base64"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/battery/webhook"
	"github.com/DonaldMurillo/gofastr/battery/webhook/webhookapi"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/event"
)

// Meridian's users register their own webhooks: each one hears about the
// customers, invoices, payments and subscriptions its user owns. The
// JSON routes are webhookapi's under /api/webhooks; the Webhooks screen
// (webhooks_screen.go) is the same thing as pages.

// webhookAPI is the self-service API and webhookMgr the Manager under
// it; both nil without a database. The screen's form handlers call the
// API's operations, so both surfaces apply one set of rules.
var (
	webhookAPI *webhookapi.API
	webhookMgr *webhook.Manager
)

// webhookKeyEnv names the AES key (base64, 16, 24 or 32 bytes) that
// seals webhook secrets at rest.
const webhookKeyEnv = "WEBHOOK_SECRET_KEY"

// The catalog's words. The bridge publishes the entity lifecycle events
// under their bus names, so those are the names users subscribe to.
var (
	webhookEventCreated = i18n.Define("meridian.webhooks.event.created", "A customer, subscription, invoice or payment of yours was created.")
	webhookEventUpdated = i18n.Define("meridian.webhooks.event.updated", "One of them was changed.")
	webhookEventDeleted = i18n.Define("meridian.webhooks.event.deleted", "One of them was deleted.")
)

// webhookCatalog pairs each event users may subscribe to with its words.
var webhookCatalog = []struct {
	name string
	text i18n.Phrase
}{
	{event.EntityCreated, webhookEventCreated},
	{event.EntityUpdated, webhookEventUpdated},
	{event.EntityDeleted, webhookEventDeleted},
}

// setupWebhooks opens the webhook store on the app's database, bridges
// the entity events into it and mounts the self-service routes. The
// delivery workers start with the app and stop with it.
func setupWebhooks(fwApp *framework.App, db *sql.DB) error {
	if db == nil {
		return nil
	}
	codec := webhook.WithSQLAllowPlaintext()
	if raw := os.Getenv(webhookKeyEnv); raw != "" {
		key, err := base64.StdEncoding.DecodeString(raw)
		if err != nil {
			return fmt.Errorf("%s: %w", webhookKeyEnv, err)
		}
		c, err := webhook.NewAESGCMSecretCodec(key)
		if err != nil {
			return fmt.Errorf("%s: %w", webhookKeyEnv, err)
		}
		codec = webhook.WithSQLSecretCodec(c)
	} else {
		// Like the dev-mode JWT secret in app.go: fine on a laptop, not
		// in a deployment.
		log.Printf("WARN: %s is not set: webhook signing secrets are stored in plaintext; set it to a base64 AES key before deploying", webhookKeyEnv)
	}
	store, err := webhook.NewSQLStore(db, codec, webhook.WithSQLScoping())
	if err != nil {
		return fmt.Errorf("webhook store: %w", err)
	}
	mgr := webhook.New(store, webhookOptions(webhookUsers))
	events := make([]webhookapi.Event, len(webhookCatalog))
	for i, e := range webhookCatalog {
		events[i] = webhookapi.Event{Name: e.name, Description: e.text.Text(context.Background())}
	}
	api, err := webhookapi.New(webhookapi.Config{Manager: mgr, Events: events, Prefix: "/" + apiPrefix + "/webhooks"})
	if err != nil {
		return fmt.Errorf("webhook api: %w", err)
	}
	fwApp.RegisterPlugin(api)
	webhookAPI, webhookMgr = api, mgr

	unbridge := webhook.BridgeWithOptions(fwApp.Events(), mgr, nil, webhookBridgeOptions(fwApp, webhookUsers)...)
	fwApp.OnStart(func(context.Context) error {
		mgr.Start()
		return nil
	})
	fwApp.OnStop(func() error {
		unbridge()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return mgr.Stop(ctx)
	})
	return nil
}

// webhookOptions is the Manager's configuration. AutoPauseAfter: an
// endpoint whose last 10 deliveries all died is paused until its owner
// resumes it from the Webhooks screen. AuthorizeScoped: a webhook stops
// the moment the account behind it is gone (deleted or erased).
func webhookOptions(users func() userFinder) webhook.Options {
	return webhook.Options{Scoped: true, AutoPauseAfter: 10, AuthorizeScoped: webhookAccountLive(users)}
}

// webhookBridgeOptions is the bridge's configuration. The projector shows
// a user's subscriber each record the way a GET of it by that user would,
// never the stored row: the viewer signs the subscriber's owner in, as
// the session middleware would.
func webhookBridgeOptions(fwApp *framework.App, users func() userFinder) []webhook.BridgeOption {
	return []webhook.BridgeOption{
		webhook.WithBridgeProjector(fwApp.ProjectEvent),
		webhook.WithBridgeViewer(webhookReader(users)),
	}
}

// userFinder is the part of the auth user store the webhook hooks read.
type userFinder interface {
	FindByID(ctx context.Context, id string) (auth.User, error)
}

// webhookUsers is the app's user store, nil until auth is wired (after
// setupWebhooks) or with no database.
func webhookUsers() userFinder {
	if authMgr == nil || authMgr.UserStore() == nil {
		return nil
	}
	return authMgr.UserStore()
}

func findWebhookUser(ctx context.Context, users func() userFinder, id string) auth.User {
	store := users()
	if store == nil || id == "" {
		return nil
	}
	u, err := store.FindByID(ctx, id)
	if err != nil {
		return nil
	}
	return u
}

// webhookAccountLive is the Manager's AuthorizeScoped: a user's webhook is
// sent only while its owner's account exists, and a tenant webhook only
// while the account that made it does.
func webhookAccountLive(users func() userFinder) func(context.Context, webhook.Subscriber, string) bool {
	return func(ctx context.Context, sub webhook.Subscriber, _ string) bool {
		id := sub.Owner
		if id == "" {
			id = sub.CreatedBy
		}
		return findWebhookUser(ctx, users, id) != nil
	}
}

// webhookReader is the bridge's viewer: the subscriber's owner, signed in
// with their roles, so the projection shows their own records the way
// their GET does. With no such account the reader stays anonymous and
// sees nothing of Meridian's signed-in entities.
func webhookReader(users func() userFinder) webhook.Viewer {
	return func(ctx context.Context, s webhook.Scope) context.Context {
		u := findWebhookUser(ctx, users, s.Owner)
		if u == nil {
			return ctx
		}
		ctx = access.WithRoles(handler.SetUser(ctx, u), u.GetRoles())
		if rolePolicy != nil {
			ctx = access.WithPolicy(ctx, rolePolicy)
		}
		return ctx
	}
}
