// Package sut is the system under test of the reactive benchmark: a small
// issue tracker with users, teams, projects, issues that block each other,
// team-scoped permissions and one collaborative document per project.
//
// Entities are headless (no CRUD routes), as in the reference app. Screens
// read through in-process CrudHandler calls with read hooks; the read
// hooks enforce team scope. Realtime goes over the framework's one SSE bus
// through the Delivery seam.
package sut

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/wire"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib" // registers "sqlite3"
)

// Config selects the database file and the delivery path.
type Config struct {
	// DSN is a sqlite3 DSN. The file is created and seeded when empty.
	DSN      string
	Delivery string
	// MaxOpenConns bounds the pool; SQLite allows one writer at a time.
	MaxOpenConns int
	// LiveWindow, when both are set, bounds the window live batch frames
	// gather over (framework.WithLiveWindow). Zero keeps the defaults.
	LiveWindowMin, LiveWindowMax time.Duration
}

// Server is a built SUT.
type Server struct {
	App      *framework.App
	DB       *sql.DB
	Host     *uihost.UIHost
	Delivery Delivery
	name     string
	db       dbCounters
	seq      atomic.Uint64
	authKey  []byte
	http     httpCounters
	issues   *framework.CrudHandler
	docs     *framework.CrudHandler
	projects *framework.CrudHandler
	fields   []schema.Field
}

type httpCounters struct {
	mutations, mutationErrors, conflicts, lists, docReads, cursorPosts, pages, membership atomic.Uint64
	liveSyncs, liveSyncBytes, liveSyncNanos, liveMutations                                atomic.Uint64
}

// New opens the database, seeds it on first use and builds the app.
func New(ctx context.Context, cfg Config) (*Server, error) {
	if cfg.Delivery == "" {
		cfg.Delivery = "baseline"
	}
	s := &Server{name: cfg.Delivery, authKey: make([]byte, 32)}
	if _, err := rand.Read(s.authKey); err != nil {
		return nil, err
	}
	db, err := openCounted("sqlite3", cfg.DSN, &s.db)
	if err != nil {
		return nil, err
	}
	if cfg.MaxOpenConns > 0 {
		db.SetMaxOpenConns(cfg.MaxOpenConns)
		db.SetMaxIdleConns(cfg.MaxOpenConns)
	}
	if err := migrateAndSeed(ctx, db); err != nil {
		db.Close()
		return nil, err
	}
	s.DB = db
	opts := []framework.AppOption{framework.WithDB(db)}
	if cfg.LiveWindowMin > 0 && cfg.LiveWindowMax >= cfg.LiveWindowMin {
		opts = append(opts, framework.WithLiveWindow(cfg.LiveWindowMin, cfg.LiveWindowMax))
	}
	fw := framework.NewApp(opts...)
	s.App = fw
	if err := s.registerEntities(); err != nil {
		db.Close()
		return nil, err
	}
	fw.Use(s.authenticate)
	fw.Use(s.countLive)

	ui := app.NewApp("Reactive bench")
	ui.Register("/p/{id}", &projectScreen{s: s}, nil)
	ui.Register("/d/{id}", &docScreen{s: s}, nil)
	ui.Register("/i/{id}", &issueScreen{s: s}, nil)
	s.Host = uihost.New(ui)
	fw.Mount(s.Host)

	env := &Env{DB: db, App: fw, Bus: s.Host.Islands, Seq: &s.seq, Rows: s.rows}
	if s.Delivery, err = newDelivery(cfg.Delivery, env); err != nil {
		db.Close()
		return nil, err
	}
	r := fw.Router()
	//gofastr:allow(GOFASTR1902) the bench sign-in has to answer before there is a principal; the SUT listens on loopback only
	r.Handle("POST", "/__bench/login", http.HandlerFunc(s.login))
	r.Handle("GET", "/__bench/stats", http.HandlerFunc(s.statsHandler))
	//gofastr:allow(GOFASTR1902) the load generator's control for membership churn; the SUT listens on loopback only
	r.Handle("POST", "/__bench/membership", http.HandlerFunc(s.membership))
	//gofastr:allow(GOFASTR1902) s.authenticate (fw.Use) wraps every route and the handler refuses a request with no bench user
	r.Handle("POST", "/api/issues/{id}", http.HandlerFunc(s.mutateIssue))
	r.Handle("GET", "/api/issues", http.HandlerFunc(s.listIssues))
	r.Handle("GET", "/api/documents/{id}", http.HandlerFunc(s.readDoc))
	//gofastr:allow(GOFASTR1902) s.authenticate (fw.Use) wraps every route and the handler refuses a request with no bench user
	r.Handle("POST", "/api/documents/{id}", http.HandlerFunc(s.writeDoc))
	//gofastr:allow(GOFASTR1902) s.authenticate (fw.Use) wraps every route and the handler refuses a request with no bench user
	r.Handle("POST", "/api/cursor", http.HandlerFunc(s.cursor))
	return s, nil
}

// Serve runs the app on ln until it is shut down.
func (s *Server) Serve(ln net.Listener) error { return s.App.Serve(ln) }

// --- entities and read scope ---

func (s *Server) registerEntities() error {
	off := false
	registerKeyed := func(name string, key []string, fields []schema.Field, rels ...entity.Relation) error {
		return s.App.TryEntity(name, framework.EntityConfig{
			Table: name, PrimaryKey: key, Fields: fields, Unmanaged: true, Relations: rels,
			Timestamps: &off, Exposure: &framework.ExposureConfig{CRUD: &off},
		})
	}
	register := func(name string, fields []schema.Field, rels ...entity.Relation) error {
		return registerKeyed(name, []string{"id"}, fields, rels...)
	}
	id := schema.Field{Name: "id", Type: schema.Int, Required: true}
	project := schema.Field{Name: "project", Type: schema.Int, Required: true}
	s.fields = []schema.Field{id, project,
		{Name: "title", Type: schema.String, Required: true},
		{Name: "status", Type: schema.String, Required: true},
		{Name: "priority", Type: schema.String, Required: true},
		{Name: "assignee", Type: schema.Int, Required: true},
		{Name: "version", Type: schema.Int, Required: true},
		{Name: "updated_at", Type: schema.Int, Required: true},
	}
	if err := errors.Join(
		// blockers: the issues that block this one, through issue_links.
		// Only Reader.CountRelated reads it (the native path); the
		// baseline counts open blockers with its own query.
		register("issues", s.fields, entity.ManyToMany("blockers", "issues", "issue_links", "blocked", "blocker")),
		// The link table is the app's, like every other table here. Left
		// unregistered, auto-migrate would take it for a pivot it owns and
		// refuse to boot over its missing cascading foreign keys.
		registerKeyed("issue_links", []string{"blocker", "blocked"}, []schema.Field{
			{Name: "blocker", Type: schema.Int, Required: true},
			{Name: "blocked", Type: schema.Int, Required: true}}),
		register("documents", []schema.Field{id, project,
			{Name: "title", Type: schema.String, Required: true},
			{Name: "body", Type: schema.Text, Required: true},
			{Name: "revision", Type: schema.Int, Required: true}}),
		register("projects", []schema.Field{id,
			{Name: "team", Type: schema.Int, Required: true},
			{Name: "name", Type: schema.String, Required: true}}),
	); err != nil {
		return err
	}
	// The read hooks are the permission model: a caller reads rows of
	// projects whose team it belongs to. The blocked view's filter has to
	// be in SQL before pagination, so it rides the same hook.
	scope := map[string]string{
		"issues":    "project IN (SELECT p.id FROM projects p JOIN memberships m ON m.team = p.team WHERE m.member = $1)",
		"documents": "project IN (SELECT p.id FROM projects p JOIN memberships m ON m.team = p.team WHERE m.member = $1)",
		"projects":  "team IN (SELECT team FROM memberships WHERE member = $1)",
	}
	for table, where := range scope {
		framework.OnBeforeList(s.App, table, func(ctx context.Context, p *hook.ListPayload) error {
			u, ok := userOf(ctx)
			if !ok {
				return ErrDenied
			}
			p.AddWhere(where, u)
			if table == "issues" && ctx.Value(blockedOnlyKey{}) != nil {
				p.AddWhere("id IN (SELECT l.blocked FROM issue_links l JOIN issues b ON b.id = l.blocker WHERE b.status <> 'done')")
			}
			return nil
		})
		framework.OnBeforeGet(s.App, table, func(ctx context.Context, p *hook.GetPayload) error {
			u, ok := userOf(ctx)
			if !ok {
				return ErrDenied
			}
			p.AddWhere(where, u)
			return nil
		})
	}
	var err error
	if s.issues, err = s.App.CrudHandler("issues"); err != nil {
		return err
	}
	if s.docs, err = s.App.CrudHandler("documents"); err != nil {
		return err
	}
	s.projects, err = s.App.CrudHandler("projects")
	return err
}

type blockedOnlyKey struct{}

// --- auth ---

type userKey struct{}

// benchUser is the signed-in principal. GetID and GetEmail make it a
// presence identity, so declared topics are signed for this user.
type benchUser struct{ id int }

func (u benchUser) GetID() string    { return itoa(u.id) }
func (u benchUser) GetEmail() string { return "user" + itoa(u.id) + "@bench.invalid" }

func userOf(ctx context.Context) (int, bool) {
	u, ok := ctx.Value(userKey{}).(int)
	return u, ok && u > 0
}

func (s *Server) token(user int) string {
	m := hmac.New(sha256.New, s.authKey)
	m.Write([]byte(itoa(user)))
	return itoa(user) + "." + hex.EncodeToString(m.Sum(nil))
}

func (s *Server) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), wire.AuthScheme+" "); ok {
			id, _, _ := strings.Cut(tok, ".")
			if n, err := strconv.Atoi(id); err == nil && hmac.Equal([]byte(s.token(n)), []byte(tok)) {
				ctx := context.WithValue(r.Context(), userKey{}, n)
				ctx = handler.SetUser(ctx, benchUser{n})
				r = r.WithContext(ctx)
			}
		}
		next.ServeHTTP(w, r)
	})
}

var _ router.Middleware = (*Server)(nil).authenticate

// login issues the bench principal's token, sent back in the
// Authorization header. The SUT listens on loopback only; this stands in
// for a real sign-in.
func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	n, err := strconv.Atoi(r.URL.Query().Get("user"))
	if err != nil || n < 1 {
		http.Error(w, "bad user", http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"token": s.token(n)})
}

// countLive counts the live data endpoints' requests and the bytes a sync
// answers, which the load generator reports next to the bus's pushes.
func (s *Server) countLive(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/__gofastr/live":
			s.http.liveSyncs.Add(1)
			start := time.Now()
			defer func() { s.http.liveSyncNanos.Add(uint64(time.Since(start))) }()
			w = &countingWriter{ResponseWriter: w, n: &s.http.liveSyncBytes}
		case strings.HasPrefix(r.URL.Path, "/__gofastr/live/m/"):
			s.http.liveMutations.Add(1)
		}
		next.ServeHTTP(w, r)
	})
}

type countingWriter struct {
	http.ResponseWriter
	n *atomic.Uint64
}

func (c *countingWriter) Write(b []byte) (int, error) {
	n, err := c.ResponseWriter.Write(b)
	c.n.Add(uint64(n))
	return n, err
}

func (c *countingWriter) ReadFrom(r io.Reader) (int64, error) {
	n, err := io.Copy(c.ResponseWriter, r)
	c.n.Add(uint64(n))
	return n, err
}

func (c *countingWriter) Unwrap() http.ResponseWriter { return c.ResponseWriter }

// scoped is a caller-scoped context for in-process entity reads.
func scoped(ctx context.Context) context.Context { return framework.WithReadHooks(ctx) }

func pathID(r *http.Request) (int, error) {
	n, err := strconv.Atoi(r.PathValue("id"))
	if err != nil || n < 1 {
		return 0, fmt.Errorf("bad id")
	}
	return n, nil
}
