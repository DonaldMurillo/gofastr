package render

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"
	"uuid"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/kiln/effect"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

// Apply registers all world surfaces (config, entities, middleware, hooks, routes, and pages) onto app.
func Apply(app *framework.App, w *world.World) error {
	if app == nil {
		return fmt.Errorf("kiln/render: nil app")
	}
	if w == nil {
		return fmt.Errorf("kiln/render: nil world")
	}
	if err := applyAppConfig(app, w.App); err != nil {
		return fmt.Errorf("kiln/render: app config: %w", err)
	}
	if err := applyEntities(app, w); err != nil {
		return fmt.Errorf("kiln/render: entities: %w", err)
	}
	if err := applyMiddleware(app, w); err != nil {
		return fmt.Errorf("kiln/render: middleware: %w", err)
	}
	if err := applyHooks(app, w); err != nil {
		return fmt.Errorf("kiln/render: hooks: %w", err)
	}
	if err := applyRoutes(app, w); err != nil {
		return fmt.Errorf("kiln/render: routes: %w", err)
	}
	if err := applyUIHostPages(app, w); err != nil {
		return fmt.Errorf("kiln/render: pages: %w", err)
	}
	return nil
}

func applyHooks(app *framework.App, w *world.World) error {
	for _, h := range w.Hooks {
		if h == nil {
			continue
		}
		if h.Entity == "" {
			return fmt.Errorf("hook %q: missing entity", h.ID)
		}
		hookType, ok := world.HookTypes[h.When]
		if !ok {
			return fmt.Errorf("hook %q: unknown hook event %q", h.ID, h.When)
		}
		hk := h
		app.HookRegistry(h.Entity).RegisterHook(hookType, func(ctx context.Context, data any) error {
			return effect.RunHook(ctx, hk, effect.Scope{Entity: data})
		})
	}
	return nil
}

type routeResponseWriter struct {
	http.ResponseWriter
	wroteHeader bool
}

func (w *routeResponseWriter) WriteHeader(code int) {
	w.ResponseWriter.WriteHeader(code)
	if code < 100 || code >= 200 {
		w.wroteHeader = true
	}
}

func (w *routeResponseWriter) Write(b []byte) (int, error) {
	w.wroteHeader = true
	return w.ResponseWriter.Write(b)
}

func (w *routeResponseWriter) Flush() { _ = w.FlushError() }

func (w *routeResponseWriter) FlushError() error {
	err := http.NewResponseController(w.ResponseWriter).Flush()
	if err == nil {
		w.wroteHeader = true
	}
	return err
}

func (w *routeResponseWriter) ReadFrom(r io.Reader) (int64, error) {
	w.wroteHeader = true
	return io.Copy(w.ResponseWriter, r)
}

func (w *routeResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func applyRoutes(app *framework.App, w *world.World) error {
	for _, r := range w.Routes {
		if r == nil || r.Method == "" || r.Path == "" {
			continue
		}
		rt := r
		app.Router().Handle(rt.Method, rt.Path, http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
			scope := effect.Scope{
				Ctx: map[string]any{
					"path":   req.URL.Path,
					"method": req.Method,
				},
			}
			resp, err := effect.Resolve(req.Context(), rt.Action, scope)
			if err != nil {
				slog.Error("kiln render", "method", rt.Method, "path", rt.Path, "err", err)
				http.Error(rw, "render failed", http.StatusInternalServerError)
				return
			}
			tw := &routeResponseWriter{ResponseWriter: rw}
			if err := resp.WriteTo(tw); err != nil {
				slog.Error("kiln render", "method", rt.Method, "path", rt.Path, "err", err)
				if !tw.wroteHeader {
					http.Error(rw, "render failed", http.StatusInternalServerError)
				}
				return
			}
		}))
	}
	return nil
}

func applyAppConfig(app *framework.App, c world.AppConfig) error {
	app.Config.Name = c.Name
	app.Config.DebugEndpoints = c.DebugEndpoints
	app.Config.APIPrefix = world.CleanAPIPrefix(c.APIPrefix)
	app.Config.NoLLMMD = !c.LLMMD
	switch c.JSONCase {
	case "", "camel", "camelCase":
		app.Config.JSONCase = framework.CaseCamel
	case "snake", "snake_case":
		app.Config.JSONCase = framework.CaseSnake
	default:
		return fmt.Errorf("unknown json_case %q (want camel|snake)", c.JSONCase)
	}
	return nil
}

func applyEntities(app *framework.App, w *world.World) error {
	names := make([]string, 0, len(w.Entities))
	for n := range w.Entities {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		ent := w.Entities[name]
		if ent == nil {
			continue
		}
		cfg, err := EntityConfig(ent)
		if err != nil {
			return fmt.Errorf("entity %q: %w", name, err)
		}
		for _, ep := range ent.Endpoints {
			slog.Warn("kiln/render: entity endpoint not mounted in build-mode preview",
				"entity", ent.Name, "method", ep.Method, "path", ep.Path, "name", ep.Name,
				"reason", "declarative entity endpoints graduate to owned-Go handler stubs via freeze; the live build-mode app does not serve them")
		}
		cfg.Endpoints = nil
		app.Entity(ent.Name, cfg)
	}
	return nil
}

// EntityConfig returns the framework entity e becomes, or an error for a field type, auto_generate or relation type the runtime does not have.
func EntityConfig(e *world.Entity) (framework.EntityConfig, error) {
	decl := framework.EntityDeclaration{
		Exposure:     &framework.ExposureDeclaration{Public: true, CRUD: e.CRUD, MCP: e.MCP},
		Name:         e.Name,
		Table:        e.Table,
		Scope:        &framework.ScopeDeclaration{SoftDelete: e.SoftDelete, MultiTenant: e.MultiTenant, OwnerField: e.OwnerField, CrossOwnerRead: e.CrossOwnerRead},
		SearchFields: append([]string(nil), e.SearchFields...),
		Timestamps:   e.Timestamps,
		Pagination:   &framework.PaginationDeclaration{CursorField: e.CursorField, CursorFields: append([]string(nil), e.CursorFields...)},
		Properties:   e.Properties,
	}
	for _, f := range e.Fields {
		decl.Fields = append(decl.Fields, framework.FieldDeclaration{
			Name: f.Name, Type: f.Type, Required: f.Required, Unique: f.Unique,
			Default: f.Default, AutoGenerate: f.AutoGenerate, ReadOnly: f.ReadOnly,
			Hidden: f.Hidden, Max: f.Max, Min: f.Min, Pattern: f.Pattern,
			Values: append([]string(nil), f.Values...), To: f.To, Many: f.Many,
		})
	}
	for _, r := range e.Relations {
		relationType, err := relationType(r.Type)
		if err != nil {
			return framework.EntityConfig{}, err
		}
		target := r.Entity
		if target == "" {
			target = r.To
		}
		var fk []string
		if r.ForeignKey != "" {
			fk = []string{r.ForeignKey}
		}
		decl.Relations = append(decl.Relations, framework.Relation{
			Type: relationType, Name: r.Name, Entity: target,
			ForeignKey: fk, Through: r.Through, LocalKey: r.LocalKey,
			ForeignKeyTarget: r.ForeignKeyTarget,
		})
	}
	for _, ix := range e.Indices {
		decl.Indices = append(decl.Indices, framework.Index{
			Name: ix.Name, Columns: append([]string(nil), ix.Columns...),
			Unique: ix.Unique,
		})
	}
	if e.Access != nil {
		decl.Exposure.Access = &framework.AccessDeclaration{
			Read: e.Access.Read, Create: e.Access.Create,
			Update: e.Access.Update, Delete: e.Access.Delete,
		}
	}
	return decl.Config()
}

func relationType(value string) (framework.RelationType, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "has_one":
		return framework.RelHasOne, nil
	case "has_many":
		return framework.RelHasMany, nil
	case "", "belongs_to", "many_to_one":
		return framework.RelManyToOne, nil
	case "many_to_many":
		return framework.RelManyToMany, nil
	default:
		return 0, fmt.Errorf("unknown relation type %q", value)
	}
}

// ApplySeeds inserts each seed's rows transactionally into db after migrations.
func ApplySeeds(db *sql.DB, w *world.World) error {
	if db == nil || len(w.Seeds) == 0 {
		return nil
	}
	for i, s := range w.Seeds {
		if s == nil {
			continue
		}
		if err := applySeed(db, w, s); err != nil {
			return fmt.Errorf("seed %d (%s): %w", i, s.Entity, err)
		}
	}
	return nil
}

func applySeed(db *sql.DB, w *world.World, s *world.Seed) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	if err := insertSeed(tx, w, s); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func insertSeed(tx *sql.Tx, w *world.World, s *world.Seed) error {
	if s.Entity == "" {
		return fmt.Errorf("empty entity")
	}
	ent, ok := w.Entities[s.Entity]
	if !ok || ent == nil {
		return fmt.Errorf("seed entity %q is not in the world", s.Entity)
	}
	table, err := query.SafeIdent(ent.TableName())
	if err != nil {
		return fmt.Errorf("seed entity table: %w", err)
	}
	auto, jsonCols, err := seedFields(ent)
	if err != nil {
		return err
	}
	for _, row := range s.Rows {
		if len(row) == 0 {
			continue
		}
		if err := insertSeedRow(tx, table, row, auto, jsonCols); err != nil {
			return err
		}
	}
	return nil
}

func validateSeedRowKeys(row map[string]any) error {
	folded := make(map[string]bool, len(row))
	for _, k := range slices.Sorted(maps.Keys(row)) {
		if _, err := query.SafeIdent(k); err != nil {
			return fmt.Errorf("seed column: %w", err)
		}
		if folded[strings.ToLower(k)] { //gofastr:allow(asciifold) k cleared SafeIdent, an ASCII-only identifier pattern
			return fmt.Errorf("seed column %q is named twice", k)
		}
		folded[strings.ToLower(k)] = true //gofastr:allow(asciifold) k cleared SafeIdent, an ASCII-only identifier pattern
	}
	return nil
}

func insertSeedRow(tx *sql.Tx, table string, row map[string]any, auto []schema.Field, jsonCols map[string]bool) error {
	if err := validateSeedRowKeys(row); err != nil {
		return err
	}
	row = withAutoFields(row, auto)
	cols := slices.Sorted(maps.Keys(row))
	placeholders := make([]string, len(cols))
	args := make([]any, len(cols))
	for i, c := range cols {
		placeholders[i] = "?"
		val, err := seedColumnValue(row[c], jsonCols[c])
		if err != nil {
			return fmt.Errorf("seed column %q: %w", c, err)
		}
		args[i] = val
	}
	if _, err := tx.Exec(buildInsert(table, cols, placeholders), args...); err != nil {
		return fmt.Errorf("insert %v: %w", row, err)
	}
	return nil
}

func seedColumnValue(v any, isJSON bool) (any, error) {
	if !isJSON {
		return v, nil
	}
	return seedJSONValue(v)
}

func seedFields(ent *world.Entity) (auto []schema.Field, jsonCols map[string]bool, err error) {
	cfg, err := EntityConfig(ent)
	if err != nil {
		return nil, nil, fmt.Errorf("seed entity %q: %w", ent.Name, err)
	}
	defer func() {
		if rec := recover(); rec != nil {
			auto, jsonCols, err = nil, nil, fmt.Errorf("seed entity %q: %s", ent.Name, textsafe.Recovered(rec))
		}
	}()
	jsonCols = map[string]bool{}
	for _, f := range framework.Define(ent.Name, cfg).GetFields() {
		if f.AutoGenerate == schema.AutoUUID || f.AutoGenerate == schema.AutoTimestamp {
			auto = append(auto, f)
		}
		if f.Type == schema.JSON {
			jsonCols[f.Name] = true
		}
	}
	return auto, jsonCols, nil
}

func seedJSONValue(v any) (any, error) {
	switch v.(type) {
	case nil, string, []byte:
		return v, nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return string(raw), nil
}

func withAutoFields(row map[string]any, auto []schema.Field) map[string]any {
	out := maps.Clone(row)
	for _, f := range auto {
		key := f.Name
		for k := range out {
			if strings.EqualFold(k, f.Name) {
				key = k
				break
			}
		}
		if out[key] != nil {
			continue
		}
		delete(out, key)
		if f.AutoGenerate == schema.AutoUUID {
			out[f.Name] = uuid.NewV4().String()
		} else {
			out[f.Name] = schema.FormatTimestamp(seedNow())
		}
	}
	return out
}

// StampSeed returns a copy of s with missing auto-UUID and declared auto-timestamp fields populated.
func StampSeed(ents map[string]*world.Entity, s *world.Seed) (*world.Seed, error) {
	if s == nil {
		return nil, nil
	}
	ent := ents[s.Entity]
	if ent == nil {
		return s, nil
	}
	auto, _, err := seedFields(ent)
	if err != nil {
		return nil, err
	}
	var keep []schema.Field
	for _, f := range auto {
		if f.Name == "id" || slices.ContainsFunc(ent.Fields, func(d world.Field) bool { return d.Name == f.Name }) {
			keep = append(keep, f)
		}
	}
	if len(keep) == 0 {
		return s, nil
	}
	out := *s
	out.Rows = make([]map[string]any, len(s.Rows))
	for i, row := range s.Rows {
		if len(row) == 0 {
			out.Rows[i] = row
			continue
		}
		out.Rows[i] = withAutoFields(row, keep)
	}
	return &out, nil
}

var seedNow = time.Now

func buildInsert(table string, cols, placeholders []string) string {
	return "INSERT INTO " + query.QuoteFolded(table) + " (" + joinIdents(cols) + ") VALUES (" + join(placeholders) + ")"
}

func joinIdents(cols []string) string {
	out := make([]string, len(cols))
	for i, c := range cols {
		out[i] = query.QuoteFolded(c)
	}
	return strings.Join(out, ", ")
}

func join(parts []string) string { return strings.Join(parts, ", ") }

func applyMiddleware(app *framework.App, w *world.World) error {
	for _, mw := range w.Middleware {
		if mw == nil {
			continue
		}
		f, ok := middlewareCatalog[mw.Name]
		if !ok {
			return fmt.Errorf("unknown middleware %q (catalog: %v)", mw.Name, slices.Sorted(maps.Keys(middlewareCatalog)))
		}
		built, err := f(mw.Cfg)
		if err != nil {
			return fmt.Errorf("middleware %q: %w", mw.Name, err)
		}
		app.Router().Use(built)
	}
	return nil
}
