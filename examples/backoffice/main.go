// Command backoffice is a minimal example of battery/admin rendered through
// a UI host: a few entities, a (demo-grade) login, and admin.New(...)
// drawing the whole back office with defaults.
//
// The admin's entity screens are framework/entityui's list and record:
// server-rendered, with sort, filter and paging in the URL. There is no
// bespoke JavaScript or CSS anywhere in this app.
//
// The auth here is a deliberately tiny demo stand-in (a signed-cookie-free
// session) so the example stays focused on the admin. Real apps wire
// battery/auth and pass admin.Config.Authorize a role check.
package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"

	"github.com/DonaldMurillo/gofastr/battery/admin"
	appui "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"

	"github.com/DonaldMurillo/gofastr/framework/isolation"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

const sessionCookie = "bo_session"

func main() {
	app := setupApp(":memory:")
	addr := ":8086"
	addr, err := isolation.ListenAddr(".", addr)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("backoffice on %s; visit /login (any email), then /admin", addr)
	if err := http.ListenAndServe(addr, app.Router()); err != nil {
		log.Fatal(err)
	}
}

// setupApp builds the whole app ready to serve: entities migrated, seed data
// loaded, the admin battery initialized. Returns a *framework.App whose
// Router() can be served directly (main) or via httptest (e2e).
func setupApp(dsn string) *framework.App {
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		log.Fatal(err)
	}
	db.SetMaxOpenConns(1) // in-memory SQLite: single shared connection

	site := appui.NewApp("Backoffice")
	site.WithTheme(createTheme())
	// The public pages share the centered-container shape, the design
	// system's editorial column, so the hero and auth card sit in a
	// comfortable measure without any page CSS.
	public := appui.NewLayout("public", appui.LayoutSpec{}, func(ctx context.Context, l *appui.LayoutTree) render.HTML {
		return ui.Stack(ui.StackConfig{Screen: true, Gap: ui.GapNone},
			// The row (no sidebar) gives main its growth: a page-tall
			// stack without a footer pushes a bare last child down.
			ui.ContentRow(ui.ContentRowConfig{},
				ui.Container(ui.ContainerConfig{Width: ui.ContainerPage, Pad: ui.ContainerPadPage}, l.Primary())))
	})
	site.Register("/", &homeScreen{}, public)
	site.Register("/login", &loginScreen{}, public) // GET sign-in (themed); POST → loginSubmit

	// Zero bespoke CSS: the uihost ships the base typography floor, the
	// admin battery ships the whole back-office shell, and the public
	// screens below compose framework/ui (Hero, AuthCard, Form), all
	// recolored by the theme tokens set in createTheme.
	host := uihost.New(site,
		uihost.WithDescription("Explore the GoFastr back office and sign in to manage demo records."),
		uihost.WithSitemap(uihost.SitemapConfig{BaseURL: "https://backoffice.example", AutoCanonical: true, ExcludePaths: []string{"/login", "/admin"}}),
		uihost.WithRobots(uihost.RobotsConfig{Disallow: []string{"/login", "/admin", "/__gofastr/"}}),
	)
	app := framework.NewUIHostApp(host,
		framework.WithDB(db),
		framework.WithConfig(framework.AppConfig{Name: "backoffice"}),
	)

	// Demo session: a cookie names the signed-in user. Applied to every route
	// (including the host-served admin screens) so the admin's authorize gate
	// sees a non-nil user.
	app.Use(demoSession)
	// A custom auth layer tells the app it signs callers in, so the
	// startup banner does not claim the auth-gated URLs are unreachable.
	app.NoteAuthenticator()

	registerEntities(app)
	// Every admin write lands in the audit log, which the dashboard's
	// recent activity and the Audit log page read.
	app.WithAuditLog(framework.AuditConfig{})

	// Expose every CRUD entity in the admin, the explicit whole-back-office
	// opt-in (an empty Entities list exposes nothing).
	app.RegisterBattery(admin.New(admin.Config{
		Title:       "Backoffice",
		UI:          app.EntityUI(entityui.Extensions{}),
		AllEntities: true,
		SavedViews:  true,
		LoginPath:   "/login",
		SignOutPath: "/logout",
	}))

	// GET /login is the themed host screen registered above. The form posts to a
	// DISTINCT path (/login/submit) so an explicit route doesn't shadow /login
	// and force a 405 on the host-served GET screen.
	//gofastr:allow(GOFASTR1902) the sign-in form posts here before the caller has a session
	app.Router().Post("/login/submit", http.HandlerFunc(loginSubmit))
	//gofastr:allow(GOFASTR1902) signing out clears only the caller's own session cookie
	app.Router().Post("/logout", http.HandlerFunc(logout))

	// Bring the app up without binding a port: migrate, init the battery, seed.
	if err := framework.AutoMigrate(db, app.Registry); err != nil {
		log.Fatal(err)
	}
	if err := framework.EnsureAuditTable(db, ""); err != nil {
		log.Fatal(err)
	}
	if err := app.InitPlugins(); err != nil {
		log.Fatal(err)
	}
	if err := seed(db); err != nil {
		log.Fatal(err)
	}
	return app
}

func registerEntities(app *framework.App) {
	// suppliers is the target of a BelongsTo on products, so the product form
	// renders a supplier relationship picker (a <select> of suppliers).
	app.Entity("suppliers", entity.EntityConfig{
		Fields: []schema.Field{
			{Name: "name", Type: schema.String, Required: true, Max: new(float64(120))},
		},
		SearchFields: []string{"name"},
	})
	app.Entity("products", entity.EntityConfig{
		Fields: []schema.Field{
			{Name: "name", Type: schema.String, Required: true, Max: new(float64(120))},
			{Name: "price", Type: schema.Float},
			{Name: "in_stock", Type: schema.Bool},
			{Name: "category", Type: schema.Enum, Values: []string{"tools", "parts", "accessories"}, Default: "tools"},
			{Name: "description", Type: schema.Text},
			{Name: "photo", Type: schema.Image},                           // shows a thumbnail in list/detail
			{Name: "specs", Type: schema.JSON},                            // shows a code block in detail
			{Name: "launched_on", Type: schema.Date},                      // shows a formatted date
			{Name: "supplier_id", Type: schema.Relation, To: "suppliers"}, // a supplier picker
		},
		Relations: []entity.Relation{
			entity.BelongsTo("supplier", "suppliers", "supplier_id"),
		},
		SearchFields: []string{"name", "description"},
	})
	//gofastr:allow(GOFASTR1901) a back-office customer list is staff-wide by design, every signed-in user here IS staff, so there is no per-user row to scope to. An app where customers own their own record sets Scope.OwnerField instead.
	app.Entity("customers", entity.EntityConfig{
		Fields: []schema.Field{
			{Name: "name", Type: schema.String, Required: true, Max: new(float64(120))},
			{Name: "email", Type: schema.String, Required: true, Max: new(float64(200))},
			{Name: "vip", Type: schema.Bool},
		},
		SearchFields: []string{"name", "email"},
	})
}

func seed(db *sql.DB) error {
	// A small amber square as a self-contained raster data URI demo photo, so
	// the Image field shows a real thumbnail without a storage backend. (An
	// SVG data URI would draw nothing: the image URL policy refuses it.)
	const photo = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAgAAAAICAIAAABLbSncAAAAEUlEQVR4nGP4sEUTK2IYWhIAOitzQdKjHIAAAAAASUVORK5CYII="
	products := []struct {
		name, cat, desc string
		price           float64
		stock           int
	}{
		{"Cordless Drill", "tools", "18V brushless drill/driver with two batteries.", 129.0, 1},
		{"Hex Bit Set", "parts", "40-piece S2 steel bit set in a magnetic case.", 24.5, 1},
		{"Safety Goggles", "accessories", "Anti-fog, scratch-resistant, ANSI Z87.1.", 12.0, 0},
		{"Impact Driver", "tools", "1/4\" hex, 1500 in-lbs torque.", 149.0, 1},
		{"Circular Saw", "tools", "7-1/4\" blade, 5800 RPM.", 99.0, 1},
		{"Tape Measure", "tools", "25 ft, magnetic hook.", 18.0, 1},
		{"Work Gloves", "accessories", "Cut-resistant, touchscreen index finger.", 15.5, 1},
		{"Socket Set", "parts", "46-piece metric + SAE.", 64.0, 0},
		{"Stud Finder", "tools", "Deep-scan, edge + center detection.", 32.0, 1},
		{"Utility Knife", "tools", "Retractable, quick-change blade.", 9.5, 1},
		{"Ear Protection", "accessories", "26 dB NRR over-ear.", 21.0, 1},
		{"Drill Bit Set", "parts", "29-piece titanium-coated.", 38.0, 0},
		{"Level", "tools", "24\" box-beam, 3 vials.", 27.0, 1},
		{"Pliers Kit", "parts", "5-piece: needle-nose, lineman, cutters.", 44.0, 1},
	}
	for _, p := range products {
		specs := fmt.Sprintf(`{"category":%q,"price":%g,"in_stock":%t}`, p.cat, p.price, p.stock == 1)
		if _, err := db.Exec(`INSERT INTO products (id, name, price, in_stock, category, description, photo, specs, launched_on)
			VALUES (lower(hex(randomblob(16))), ?, ?, ?, ?, ?, ?, ?, ?)`,
			p.name, p.price, p.stock, p.cat, p.desc, photo, specs, "2026-01-15"); err != nil {
			return fmt.Errorf("seed product %q: %w", p.name, err)
		}
	}
	for _, stmt := range []string{
		`INSERT INTO suppliers (id, name) VALUES (lower(hex(randomblob(16))), 'Acme Supply')`,
		`INSERT INTO suppliers (id, name) VALUES (lower(hex(randomblob(16))), 'Globex Parts')`,
		`INSERT INTO customers (id, name, email, vip) VALUES (lower(hex(randomblob(16))), 'Ada Lovelace', 'ada@example.com', 1)`,
		`INSERT INTO customers (id, name, email, vip) VALUES (lower(hex(randomblob(16))), 'Alan Turing', 'alan@example.com', 0)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			return fmt.Errorf("seed: %w", err)
		}
	}
	return nil
}

//go:fix inline
func f64(v float64) *float64 { return new(v) }

// ----- demo auth ------------------------------------------------------------

type demoUser struct{ email string }

func (u *demoUser) GetID() string { return u.email }

// GetRoles makes the demo user an admin so it clears the admin battery's
// default role gate (admin.Config.AdminRole, default "admin"). A real app
// would derive roles from its user store; this demo treats anyone who signs
// in as the admin. Alternatively, set admin.Config.Authorize for a custom
// predicate.
func (u *demoUser) GetRoles() []string { return []string{"admin"} }

// demoSession reads the session cookie and puts a (non-nil) user on the
// request context. NOT production auth. See the package doc.
func demoSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie(sessionCookie); err == nil && c.Value != "" {
			r = r.WithContext(handler.SetUser(r.Context(), &demoUser{email: c.Value}))
		}
		next.ServeHTTP(w, r)
	})
}

func loginSubmit(w http.ResponseWriter, r *http.Request) {
	// Cap the form (email + password; an uncapped POST is a memory lever)
	// and refuse the parse failure rather than marching on with a
	// zero-value form.
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := r.ParseForm(); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	email := r.PostFormValue("email")
	//gofastr:allow(GOFASTR1404) demo signs in over plain http://localhost, where a Secure cookie is dropped by the browser and nobody could log in. A real deployment serves over TLS and sets it. See gofastr docs security.
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: email, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, "/admin/entities/products", http.StatusSeeOther)
}

func logout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// ----- public screens (home + sign-in), composed entirely from
// framework/ui so they share the admin's tokens with zero bespoke CSS ------

type homeScreen struct{ component.ContextOnly }

func (homeScreen) ScreenTitle(ctx context.Context) string { return "Backoffice" }

func (homeScreen) RenderCtx(ctx context.Context) render.HTML {
	href, label := "/login", "Sign in"
	if u, ok := handler.GetUser(ctx); ok && u != nil {
		href, label = "/admin/entities/products", "Open the admin"
	}
	return ui.Hero(ui.HeroConfig{
		Title:    "Backoffice",
		Subtitle: "An entity admin generated by battery/admin, rendered through the UI host. Products, suppliers, and customers are editable at /admin/entities/<entity>.",
		Actions:  []render.HTML{ui.LinkButton(ui.LinkButtonConfig{Label: label, Href: href})},
	})
}

// loginScreen is the demo sign-in, composed from ui.AuthCard + ui.Form +
// ui.FormField, the same shapes a real battery/auth login screen uses.
// POST still goes to the raw loginSubmit handler.
type loginScreen struct{ component.ContextOnly }

func (loginScreen) ScreenTitle(ctx context.Context) string { return "Sign in · Backoffice" }

func (loginScreen) RenderCtx(context.Context) render.HTML {
	return ui.AuthCard(ui.AuthCardConfig{
		Title: "Backoffice",
		Body: ui.Form(ui.FormConfig{Action: "/login/submit", Method: "POST", SubmitLabel: "Sign in"},
			ui.FormField(ui.FormFieldConfig{Label: "Email", For: "f-email", Required: true,
				Input: func(c headless.FieldControl) render.HTML {
					return ui.Control(ui.ControlConfig{Field: c, Type: "email", Name: "email",
						Value: "admin@example.com", AutoComplete: "email"})
				}}),
			ui.FormField(ui.FormFieldConfig{Label: "Password", For: "f-password",
				Input: func(c headless.FieldControl) render.HTML {
					return ui.Control(ui.ControlConfig{Field: c, Type: "password", Name: "password",
						Value: "demo", AutoComplete: "current-password"})
				}}),
		),
		Footer: ui.Muted(render.Text("Demo sign-in: any email works.")),
	})
}
