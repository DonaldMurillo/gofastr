package protocol

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
	"github.com/DonaldMurillo/gofastr/kiln/internal/kid"
	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/live"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

// Result is the structured response returned by every tool.
type Result struct {
	OK     bool   `json:"ok"`
	Result any    `json:"result,omitempty"`
	Error  string `json:"error,omitempty"`
	Kind   string `json:"kind,omitempty"`
	Hint   string `json:"hint,omitempty"`
}

// Tools is the concurrency-safe agent tool surface bound to a Live runtime.
type Tools struct {
	live *live.Live

	mu sync.Mutex
}

// New constructs Tools bound to l.
func New(l *live.Live) *Tools {
	return &Tools{live: l}
}

// Live returns the bound Live runtime.
func (t *Tools) Live() *live.Live { return t.live }

func (t *Tools) nextEntryID() string {
	return "e" + kid.Hex(16)
}

type WorldGetArgs struct {
	Path string `json:"path,omitempty"`
}

type SetAppConfigArgs struct {
	Config world.AppConfig `json:"config"`
}

// SetScaffoldArgs replaces navigation and graduated Go-stub scaffold surfaces.
type SetScaffoldArgs struct {
	Nav        []world.NavItem       `json:"nav,omitempty"`
	Endpoints  []*world.EndpointStub `json:"endpoints,omitempty"`
	Middleware []world.NamedStub     `json:"middleware,omitempty"`
	Plugins    []world.NamedStub     `json:"plugins,omitempty"`
	Helpers    []world.NamedStub     `json:"helpers,omitempty"`
}

type AddEntityArgs struct {
	Entity *world.Entity `json:"entity"`
}

type UpdateEntityArgs struct {
	Entity *world.Entity `json:"entity"`
	PlanID string        `json:"plan_id,omitempty"`
}

type DeleteEntityArgs struct {
	Name   string `json:"name"`
	PlanID string `json:"plan_id,omitempty"`
}

type AddFieldArgs struct {
	Entity string      `json:"entity"`
	Field  world.Field `json:"field"`
}

type DeleteFieldArgs struct {
	Entity string `json:"entity"`
	Field  string `json:"field"`
	PlanID string `json:"plan_id,omitempty"`
}

type AddPageArgs struct {
	Page *world.Page `json:"page"`
}

type DeletePageArgs struct {
	Path   string `json:"path"`
	PlanID string `json:"plan_id,omitempty"`
}

// UpdatePageElementArgs identifies a page element and atomic patch op to apply.
type UpdatePageElementArgs struct {
	Path      string        `json:"path"`
	ElementID string        `json:"element_id"`
	IfMatch   *int          `json:"if_match,omitempty"`
	Patch     PageElementOp `json:"patch"`
}

// PageElementOp is the discriminated patch payload for UpdatePageElement.
type PageElementOp struct {
	Op       string         `json:"op"`
	SetProps map[string]any `json:"set_props,omitempty"`
	Element  *world.Node    `json:"element,omitempty"`
}

type AddHookArgs struct {
	Hook *world.Hook `json:"hook"`
}

type DeleteHookArgs struct {
	ID     string `json:"id"`
	PlanID string `json:"plan_id,omitempty"`
}

type AddRouteArgs struct {
	Route *world.Route `json:"route"`
}

type DeleteRouteArgs struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	PlanID string `json:"plan_id,omitempty"`
}

type AddSeedArgs struct {
	Seed *world.Seed `json:"seed"`
}

type ProposePlanArgs struct {
	PlanID  string               `json:"plan_id"`
	Steps   []string             `json:"steps"`
	Reason  string               `json:"reason,omitempty"`
	Targets []journal.PlanTarget `json:"targets,omitempty"`
}

type ApprovePlanArgs struct {
	PlanID   string `json:"plan_id"`
	Modified bool   `json:"modified,omitempty"`
}

type RejectPlanArgs struct {
	PlanID string `json:"plan_id"`
	Reason string `json:"reason,omitempty"`
}

type UndoArgs struct{}

type ResetSessionArgs struct{}

// SetThemeArgs replaces world.App.Theme overrides.
type SetThemeArgs struct {
	Theme map[string]string `json:"theme"`
}

type ChatArgs struct {
	Role       string `json:"role"`
	Text       string `json:"text"`
	ACPSession string `json:"-"`
}

func (t *Tools) WorldGet(_ context.Context, args WorldGetArgs) Result {
	var res Result
	t.live.ReadSession(func(sess *journal.Session) {
		if args.Path == "" {
			res = ok(world.Redacted(cloneWorld(sess.World)))
			return
		}
		switch args.Path {
		case "_chat":
			res = ok(sess.Chat)
			return
		case "_plans":
			res = ok(clonePlans(sess.Plans))
			return
		}
		if after, ok0 := strings.CutPrefix(args.Path, "entities."); ok0 {
			ent, ok2 := sess.World.Entities[after]
			if !ok2 {
				res = notFound("entity %q not found", after)
				return
			}
			cp := *ent
			cp.Fields = slices.Clone(cp.Fields)
			res = ok(&cp)
			return
		}
		if after, ok0 := strings.CutPrefix(args.Path, "pages."); ok0 {
			page, ok2 := sess.World.Pages[after]
			if !ok2 {
				res = notFound("page %q not found", after)
				return
			}
			res = ok(page)
			return
		}
		res = invalid("unknown path %q", args.Path)
	})
	return res
}

func clonePlans(plans map[string]*journal.Plan) map[string]*journal.Plan {
	out := make(map[string]*journal.Plan, len(plans))
	for id, p := range plans {
		cp := *p
		out[id] = &cp
	}
	return out
}

func cloneWorld(w *world.World) *world.World {
	if w == nil {
		return nil
	}
	out := *w
	if w.Entities != nil {
		out.Entities = make(map[string]*world.Entity, len(w.Entities))
		for k, ent := range w.Entities {
			cp := *ent
			cp.Fields = slices.Clone(cp.Fields)
			out.Entities[k] = &cp
		}
	}
	if w.Pages != nil {
		out.Pages = make(map[string]*world.Page, len(w.Pages))
		for k, p := range w.Pages {
			out.Pages[k] = p
		}
	}
	out.Nav = slices.Clone(w.Nav)
	out.Hooks = slices.Clone(w.Hooks)
	out.Routes = slices.Clone(w.Routes)
	out.Endpoints = slices.Clone(w.Endpoints)
	out.Seeds = slices.Clone(w.Seeds)
	out.Middleware = slices.Clone(w.Middleware)
	out.MiddlewareStubs = slices.Clone(w.MiddlewareStubs)
	out.Plugins = slices.Clone(w.Plugins)
	out.Helpers = slices.Clone(w.Helpers)
	return &out
}

func (t *Tools) SetAppConfig(_ context.Context, args SetAppConfigArgs) Result {
	if strings.TrimSpace(args.Config.Name) == "" {
		return invalid("app config requires a non-empty name").
			withHint(`wrap the app fields under config, for example {"config":{"name":"my-app","module":"example.com/my-app","api_prefix":"api"}}`)
	}
	world.NormalizeAPIPrefix(&args.Config)
	var prev world.AppConfig
	t.live.ReadSession(func(sess *journal.Session) { prev = sess.World.App })
	return t.applyEdit(journal.OpSetAppConfig, journal.SetAppConfigPayload{Config: args.Config, Prev: &prev})
}

func (t *Tools) SetScaffold(_ context.Context, args SetScaffoldArgs) Result {
	if err := validateNavItems(args.Nav); err != nil {
		return invalid("navigation: %v", err)
	}
	for _, endpoint := range args.Endpoints {
		if endpoint == nil || endpoint.Method == "" || endpoint.Path == "" {
			return invalid("every endpoint requires method and path")
		}
	}
	for _, middleware := range args.Middleware {
		if middleware.Name == "" {
			return invalid("every middleware stub requires name")
		}
	}
	for _, group := range [][]world.NamedStub{args.Plugins, args.Helpers} {
		for _, stub := range group {
			if stub.Name == "" {
				return invalid("every plugin and helper stub requires name")
			}
		}
	}
	prev := &journal.ScaffoldSnapshot{}
	t.live.ReadSession(func(sess *journal.Session) {
		w := sess.World
		prev = &journal.ScaffoldSnapshot{
			Nav:        slices.Clone(w.Nav),
			Endpoints:  slices.Clone(w.Endpoints),
			Middleware: slices.Clone(w.MiddlewareStubs),
			Plugins:    slices.Clone(w.Plugins),
			Helpers:    slices.Clone(w.Helpers),
		}
	})
	return t.applyEdit(journal.OpSetScaffold, journal.SetScaffoldPayload{
		Nav: args.Nav, Endpoints: args.Endpoints, Middleware: args.Middleware,
		Plugins: args.Plugins, Helpers: args.Helpers, Prev: prev,
	})
}

func validateNavItems(items []world.NavItem) error {
	for _, item := range items {
		if item.Label == "" || item.Href == "" {
			return fmt.Errorf("every item requires label and href")
		}
		if err := validateNavItems(item.Items); err != nil {
			return err
		}
	}
	return nil
}

func (t *Tools) AddEntity(_ context.Context, args AddEntityArgs) Result {
	if args.Entity == nil || args.Entity.Name == "" {
		return invalid("missing entity or entity.name")
	}
	if args.Entity.MultiTenant {
		return invalid("entity %q sets multi_tenant, but Kiln cannot choose the app-specific tenant resolver", args.Entity.Name).
			withHint("use owner_field for per-user scoping, or add tenant middleware in owned Go after freeze")
	}
	var res Result
	t.live.ReadSession(func(sess *journal.Session) {
		if _, exists := sess.World.Entities[args.Entity.Name]; exists {
			res = conflict("entity %q already exists", args.Entity.Name).withHint("use update_entity to modify")
			return
		}
		res = entityConflict(sess.World, args.Entity)
	})
	if !res.OK && res.Error != "" {
		return res
	}
	if r := fieldsInvalid(args.Entity.Name, args.Entity.Fields); !r.OK {
		return r
	}
	return t.applyEdit(journal.OpAddEntity, journal.AddEntityPayload{Entity: args.Entity})
}

func entityConflict(w *world.World, e *world.Entity) Result {
	if page := world.EntityCollidesWithPage(w, e); page != "" {
		return conflict("entity %q would mount its CRUD routes at %s, where a page already is", e.Name, page).
			withHint("set a different entity table, change app.api_prefix, or delete the page first")
	}
	for _, name := range slices.Sorted(maps.Keys(w.Entities)) {
		other := w.Entities[name]
		if name != e.Name && servesCRUD(e) && servesCRUD(other) && other.TableName() == e.TableName() {
			return conflict("entity %q already serves table %q", name, e.TableName()).
				withHint("set a different table, or change the existing entity instead")
		}
	}
	return fieldConflict(e.Name, e.Fields)
}

func fieldsInvalid(entityName string, fields []world.Field) Result {
	for _, f := range fields {
		if !query.IsSafeSingleIdent(f.Name) {
			return invalid("entity %q: field name %q cannot be a column name", entityName, f.Name).
				withHint("a field name holds ASCII letters, digits and _, and starts with a letter or _")
		}
		if _, err := (entity.FieldDeclaration{Name: f.Name, Type: f.Type}).Field(); err != nil {
			return invalid("entity %q: field %q: %v", entityName, f.Name, err).
				withHint("field types: " + strings.Join(entity.FieldTypeNames(), ", "))
		}
	}
	return Result{OK: true}
}

func servesCRUD(e *world.Entity) bool { return e.CRUD == nil || *e.CRUD }

func fieldConflict(entity string, fields []world.Field) Result {
	for i, f := range fields {
		for _, earlier := range fields[:i] {
			if asciicase.EqualFold(earlier.Name, f.Name) {
				return conflict("%s.%s already exists", entity, earlier.Name).
					withHint("field names are compared without case")
			}
		}
	}
	return Result{OK: true}
}

func (t *Tools) snapshotEntity(name string) *world.Entity {
	var prev *world.Entity
	t.live.ReadSession(func(sess *journal.Session) {
		if ent, ok := sess.World.Entities[name]; ok {
			cp := *ent
			cp.Fields = slices.Clone(cp.Fields)
			prev = &cp
		}
	})
	return prev
}

func (t *Tools) UpdateEntity(_ context.Context, args UpdateEntityArgs) Result {
	if args.Entity == nil || args.Entity.Name == "" {
		return invalid("missing entity or entity.name")
	}
	if args.Entity.MultiTenant {
		return invalid("entity %q sets multi_tenant, but Kiln cannot choose the app-specific tenant resolver", args.Entity.Name).
			withHint("use owner_field for per-user scoping, or add tenant middleware in owned Go after freeze")
	}
	prev := t.snapshotEntity(args.Entity.Name)
	if prev == nil {
		return notFound("entity %q not found", args.Entity.Name)
	}
	var mountRes Result
	t.live.ReadSession(func(sess *journal.Session) { mountRes = entityConflict(sess.World, args.Entity) })
	if !mountRes.OK {
		return mountRes
	}
	if r := fieldsInvalid(args.Entity.Name, args.Entity.Fields); !r.OK {
		return r
	}
	target := journal.PlanTarget{Op: "update_entity", Name: args.Entity.Name}
	if r := t.requirePlan(args.PlanID, target); !r.OK {
		return r
	}
	return t.applyEdit(journal.OpUpdateEntity, journal.UpdateEntityPayload{Entity: args.Entity, Prev: prev, PlanID: args.PlanID})
}

func (t *Tools) DeleteEntity(_ context.Context, args DeleteEntityArgs) Result {
	prev := t.snapshotEntity(args.Name)
	if prev == nil {
		return notFound("entity %q not found", args.Name)
	}
	target := journal.PlanTarget{Op: "delete_entity", Name: args.Name}
	if r := t.requirePlan(args.PlanID, target); !r.OK {
		return r
	}
	return t.applyEdit(journal.OpDeleteEntity, journal.DeleteEntityPayload{Name: args.Name, Prev: prev, PlanID: args.PlanID})
}

func (t *Tools) AddField(_ context.Context, args AddFieldArgs) Result {
	if args.Field.Name == "" {
		return invalid("missing field.name")
	}
	var conflictRes Result
	t.live.ReadSession(func(sess *journal.Session) {
		ent, exists := sess.World.Entities[args.Entity]
		if !exists {
			conflictRes = notFound("entity %q not found", args.Entity)
			return
		}
		conflictRes = fieldConflict(args.Entity, append(slices.Clone(ent.Fields), args.Field))
	})
	if !conflictRes.OK && conflictRes.Error != "" {
		return conflictRes
	}
	if r := fieldsInvalid(args.Entity, []world.Field{args.Field}); !r.OK {
		return r
	}
	return t.applyEdit(journal.OpAddField, journal.AddFieldPayload{Entity: args.Entity, Field: args.Field})
}

func (t *Tools) DeleteField(_ context.Context, args DeleteFieldArgs) Result {
	var prev *world.Field
	t.live.ReadSession(func(sess *journal.Session) {
		ent, exists := sess.World.Entities[args.Entity]
		if !exists {
			return
		}
		for i := range ent.Fields {
			if ent.Fields[i].Name == args.Field {
				cp := ent.Fields[i]
				prev = &cp
				break
			}
		}
	})
	if prev == nil {
		return notFound("field %s.%s not found", args.Entity, args.Field)
	}
	target := journal.PlanTarget{Op: "delete_field", Name: args.Entity + "." + args.Field}
	if r := t.requirePlan(args.PlanID, target); !r.OK {
		return r
	}
	return t.applyEdit(journal.OpDeleteField, journal.DeleteFieldPayload{Entity: args.Entity, Field: args.Field, Prev: prev, PlanID: args.PlanID})
}

func (t *Tools) AddPage(_ context.Context, args AddPageArgs) Result {
	if args.Page == nil || args.Page.Path == "" {
		return invalid("missing page or page.path")
	}
	if err := world.ValidatePagePath(args.Page.Path); err != nil {
		return invalid("%v", err)
	}
	if err := world.ValidatePageActions(args.Page); err != nil {
		return invalid("page %q: %v", args.Page.Path, err)
	}
	if args.Page.Tree.Kind == "" {
		return invalid("page.tree.kind must be set (e.g. \"div\"): the tree is the root element and nothing renders without a kind").
			withHint(`minimal page: {"path":"/x","tree":{"kind":"div","children":[{"kind":"heading","props":{"level":1,"text":"Hello"}}]}}`)
	}
	if err := world.ValidatePageTree(args.Page.Tree); err != nil {
		return invalid("page tree: %v", err).withHint("compose layout with page_header, section, card, stack, cluster, grid, and other design-system kinds; do not supply class or style props")
	}
	var conflictRes Result
	t.live.ReadSession(func(sess *journal.Session) {
		if _, exists := sess.World.Pages[args.Page.Path]; exists {
			conflictRes = conflict("page %q already exists", args.Page.Path)
			return
		}
		if ent := world.PageCollidesWithEntity(sess.World, args.Page.Path); ent != "" {
			conflictRes = conflict("page path %q is entity %q's CRUD list endpoint (GET %s)",
				args.Page.Path, ent, args.Page.Path).
				withHint("choose a different page path; the entity's CRUD routes own that path")
		}
	})
	if !conflictRes.OK && conflictRes.Error != "" {
		return conflictRes
	}
	world.AssignNodeIDs(&args.Page.Tree, world.NewElementID)
	args.Page.Version = 1
	args.Page.Gen = rand.Text()
	return t.applyEdit(journal.OpAddPage, journal.AddPagePayload{Page: args.Page})
}

// UpdatePageElement applies one atomic element patch to an existing page.
func (t *Tools) UpdatePageElement(_ context.Context, args UpdatePageElementArgs) Result {
	if args.Path == "" {
		return invalid("missing path")
	}
	if args.ElementID == "" {
		return invalid("missing element_id: call world_get with path pages.<path> and copy the target element's _id field")
	}
	if args.Patch.Op == "" {
		return invalid("missing patch.op: one of set_props, replace_props, replace_subtree, remove, insert_before, insert_after, append_child")
	}
	var current *world.Page
	var versionRes Result
	t.live.ReadSession(func(sess *journal.Session) {
		page, exists := sess.World.Pages[args.Path]
		if !exists {
			versionRes = notFound("page %q not found", args.Path)
			return
		}
		if args.IfMatch != nil && *args.IfMatch != page.Version {
			versionRes = conflict("page %q has version %d, if_match=%d: refetch and retry",
				args.Path, page.Version, *args.IfMatch).
				withHint(pageRefetchHint(args.Path))
			return
		}
		current = page
	})
	if !versionRes.OK && versionRes.Error != "" {
		return versionRes
	}
	if current == nil {
		return notFound("page %q not found", args.Path)
	}
	next := world.ClonePage(current)
	target, parent, idx, ok := world.FindNodeByID(&next.Tree, args.ElementID)
	if !ok {
		return notFound("element %q not found in page %q", args.ElementID, args.Path).
			withHint(fmt.Sprintf("call world_get with path %q: every node in the tree it returns carries its id as _id", "pages."+args.Path))
	}
	if r := applyPageElementPatch(target, parent, idx, args.Patch); !r.OK {
		return r
	}
	if err := world.ValidatePageTree(next.Tree); err != nil {
		return invalid("page tree: %v", err).withHint("use a typed design-system node kind instead of app-local class/style props")
	}
	if err := world.ValidatePageActions(next); err != nil {
		return invalid("%v", err)
	}
	world.AssignNodeIDs(&next.Tree, world.NewElementID)
	next.Version = current.Version + 1
	return t.applyEdit(journal.OpUpdatePageElement, journal.UpdatePageElementPayload{
		Path: args.Path,
		New:  next,
		Prev: current,
	})
}

func applyPageElementPatch(target, parent *world.Node, idx int, patch PageElementOp) Result {
	switch patch.Op {
	case "set_props":
		return patchSetProps(target, patch.SetProps)
	case "replace_props":
		return patchReplaceProps(target, patch.SetProps)
	case "replace_subtree":
		return patchReplaceSubtree(target, patch.Element)
	case "remove":
		return patchRemoveChild(parent, idx)
	case "insert_before", "insert_after":
		return patchInsertSibling(parent, idx, patch)
	case "append_child":
		return patchAppendChild(target, patch.Element)
	default:
		return invalid("unknown patch.op %q: one of set_props, replace_props, replace_subtree, remove, insert_before, insert_after, append_child", patch.Op)
	}
}

func patchSetProps(target *world.Node, props map[string]any) Result {
	if props == nil {
		return invalid("set_props requires a non-null set_props map")
	}
	if target.Props == nil {
		target.Props = map[string]any{}
	}
	maps.Copy(target.Props, props)
	return Result{OK: true}
}

func patchReplaceProps(target *world.Node, props map[string]any) Result {
	target.Props = nil
	if props != nil {
		target.Props = map[string]any{}
		maps.Copy(target.Props, props)
	}
	return Result{OK: true}
}

func patchReplaceSubtree(target, elem *world.Node) Result {
	if elem == nil {
		return invalid("replace_subtree requires a non-null element")
	}
	newNode := *elem
	newNode.ID = target.ID
	*target = newNode
	return Result{OK: true}
}

func patchRemoveChild(parent *world.Node, idx int) Result {
	if parent == nil {
		return invalid("cannot remove the root element of the page; use delete_page or replace_subtree on the root instead")
	}
	parent.Children = append(parent.Children[:idx], parent.Children[idx+1:]...)
	return Result{OK: true}
}

func patchInsertSibling(parent *world.Node, idx int, patch PageElementOp) Result {
	if parent == nil {
		return invalid("cannot insert a sibling %s the root element; use append_child on the root instead",
			strings.TrimPrefix(patch.Op, "insert_"))
	}
	if patch.Element == nil {
		return invalid("%s requires a non-null element", patch.Op)
	}
	at := idx
	if patch.Op == "insert_after" {
		at = idx + 1
	}
	parent.Children = insertAt(parent.Children, at, *patch.Element)
	return Result{OK: true}
}

func patchAppendChild(target, elem *world.Node) Result {
	if elem == nil {
		return invalid("append_child requires a non-null element")
	}
	target.Children = append(target.Children, *elem)
	return Result{OK: true}
}

func insertAt(children []world.Node, idx int, n world.Node) []world.Node {
	if idx < 0 {
		idx = 0
	}
	if idx > len(children) {
		idx = len(children)
	}
	out := make([]world.Node, 0, len(children)+1)
	out = append(out, children[:idx]...)
	out = append(out, n)
	out = append(out, children[idx:]...)
	return out
}

func (t *Tools) DeletePage(_ context.Context, args DeletePageArgs) Result {
	var prev *world.Page
	t.live.ReadSession(func(sess *journal.Session) {
		prev = sess.World.Pages[args.Path]
	})
	if prev == nil {
		return notFound("page %q not found", args.Path)
	}
	target := journal.PlanTarget{Op: "delete_page", Name: args.Path}
	if r := t.requirePlan(args.PlanID, target); !r.OK {
		return r
	}
	return t.applyEdit(journal.OpDeletePage, journal.DeletePagePayload{Path: args.Path, Prev: prev, PlanID: args.PlanID})
}

func (t *Tools) AddHook(_ context.Context, args AddHookArgs) Result {
	if args.Hook == nil || args.Hook.ID == "" {
		return invalid("missing hook or hook.id")
	}
	if err := world.ValidateHook(args.Hook); err != nil {
		return invalid("%v", err)
	}
	var dup bool
	t.live.ReadSession(func(sess *journal.Session) {
		for _, h := range sess.World.Hooks {
			if h.ID == args.Hook.ID {
				dup = true
				return
			}
		}
	})
	if dup {
		return conflict("hook %q already exists", args.Hook.ID)
	}
	return t.applyEdit(journal.OpAddHook, journal.AddHookPayload{Hook: args.Hook})
}

func (t *Tools) DeleteHook(_ context.Context, args DeleteHookArgs) Result {
	var prev *world.Hook
	t.live.ReadSession(func(sess *journal.Session) {
		for _, h := range sess.World.Hooks {
			if h.ID == args.ID {
				prev = h
				return
			}
		}
	})
	if prev == nil {
		return notFound("hook %q not found", args.ID)
	}
	target := journal.PlanTarget{Op: "delete_hook", Name: args.ID}
	if r := t.requirePlan(args.PlanID, target); !r.OK {
		return r
	}
	return t.applyEdit(journal.OpDeleteHook, journal.DeleteHookPayload{ID: args.ID, Prev: prev, PlanID: args.PlanID})
}

func (t *Tools) AddRoute(_ context.Context, args AddRouteArgs) Result {
	if args.Route == nil || args.Route.Method == "" || args.Route.Path == "" {
		return invalid("route.method and route.path required")
	}
	if err := world.ValidateRoute(args.Route); err != nil {
		return invalid("%v", err)
	}
	if err := world.ValidateRouteAction(args.Route.Action); err != nil {
		return invalid("route %s %s: %v", args.Route.Method, args.Route.Path, err)
	}
	var dup bool
	t.live.ReadSession(func(sess *journal.Session) {
		for _, r := range sess.World.Routes {
			if r.Method == args.Route.Method && r.Path == args.Route.Path {
				dup = true
				return
			}
		}
	})
	if dup {
		return conflict("route %s %s already exists", args.Route.Method, args.Route.Path)
	}
	var serving []string
	for _, rt := range t.live.App().Router().Routes() {
		if rt.Method == "" {
			serving = append(serving, rt.Pattern)
			continue
		}
		serving = append(serving, rt.Method+" "+rt.Pattern)
	}
	if other := world.OverlappingPattern(serving, args.Route.Method+" "+args.Route.Path); other != "" {
		return conflict("route %s %s overlaps %s: both match some of the same paths and neither is more specific",
			args.Route.Method, args.Route.Path, other).
			withHint("make one path strictly more specific than the other (a literal segment where the other has a wildcard), or choose a different path")
	}
	return t.applyEdit(journal.OpAddRoute, journal.AddRoutePayload{Route: args.Route})
}

func (t *Tools) DeleteRoute(_ context.Context, args DeleteRouteArgs) Result {
	var prev *world.Route
	t.live.ReadSession(func(sess *journal.Session) {
		for _, r := range sess.World.Routes {
			if r.Method == args.Method && r.Path == args.Path {
				prev = r
				return
			}
		}
	})
	if prev == nil {
		return notFound("route %s %s not found", args.Method, args.Path)
	}
	target := journal.PlanTarget{Op: "delete_route", Name: args.Method + " " + args.Path}
	if r := t.requirePlan(args.PlanID, target); !r.OK {
		return r
	}
	return t.applyEdit(journal.OpDeleteRoute, journal.DeleteRoutePayload{Method: args.Method, Path: args.Path, Prev: prev, PlanID: args.PlanID})
}

func (t *Tools) AddSeed(_ context.Context, args AddSeedArgs) Result {
	if args.Seed == nil || args.Seed.Entity == "" {
		return invalid("seed.entity required")
	}
	var known bool
	fields := map[string]bool{}
	t.live.ReadSession(func(sess *journal.Session) {
		ent := sess.World.Entities[args.Seed.Entity]
		if known = ent != nil; known {
			for _, f := range ent.Fields {
				fields[f.Name] = true
			}
		}
	})
	if !known {
		return invalid("seed entity %q not found: add_entity first", args.Seed.Entity)
	}
	for i, row := range args.Seed.Rows {
		for _, col := range slices.Sorted(maps.Keys(row)) {
			if col != "id" && !fields[col] {
				return invalid("seed row %d for entity %q sets %q, which is not a field of %s: add_field first, or fix the key", i+1, args.Seed.Entity, col, args.Seed.Entity)
			}
		}
	}
	return t.applyEdit(journal.OpAddSeed, journal.AddSeedPayload{Seed: args.Seed})
}

func (t *Tools) ProposePlan(_ context.Context, args ProposePlanArgs) Result {
	if args.PlanID == "" || len(args.Steps) == 0 {
		return invalid("plan_id and at least one step required")
	}
	var exists bool
	t.live.ReadSession(func(sess *journal.Session) {
		_, exists = sess.Plans[args.PlanID]
	})
	if exists {
		return conflict("plan %q already exists", args.PlanID)
	}
	return t.applyEntry(journal.KindPlanProposed, "", journal.PlanProposedPayload{
		PlanID:  args.PlanID,
		Steps:   args.Steps,
		Reason:  args.Reason,
		Targets: args.Targets,
	})
}

func (t *Tools) ApprovePlan(_ context.Context, args ApprovePlanArgs) Result {
	var rejected, approved bool
	var found bool
	t.live.ReadSession(func(sess *journal.Session) {
		plan, ok := sess.Plans[args.PlanID]
		if !ok {
			return
		}
		found = true
		rejected = plan.Rejected
		approved = plan.Approved
	})
	if !found {
		return notFound("plan %q not found", args.PlanID)
	}
	if rejected {
		return conflict("plan %q was rejected: propose a new plan", args.PlanID)
	}
	if approved {
		return ok(map[string]any{"plan_id": args.PlanID, "already": true})
	}
	return t.applyEntry(journal.KindPlanApproved, "", journal.PlanApprovedPayload{
		PlanID:   args.PlanID,
		Modified: args.Modified,
	})
}

func (t *Tools) RejectPlan(_ context.Context, args RejectPlanArgs) Result {
	var approved, rejected, found bool
	t.live.ReadSession(func(sess *journal.Session) {
		plan, ok := sess.Plans[args.PlanID]
		if !ok {
			return
		}
		found = true
		approved = plan.Approved
		rejected = plan.Rejected
	})
	if !found {
		return notFound("plan %q not found", args.PlanID)
	}
	if approved {
		return conflict("plan %q already approved", args.PlanID)
	}
	if rejected {
		return ok(map[string]any{"plan_id": args.PlanID, "already": true})
	}
	return t.applyEntry(journal.KindPlanRejected, "", journal.PlanRejectedPayload{
		PlanID: args.PlanID,
		Reason: args.Reason,
	})
}

// SetTheme updates world.App.Theme through a SetAppConfig journal entry.
func (t *Tools) SetTheme(_ context.Context, args SetThemeArgs) Result {
	var prev world.AppConfig
	t.live.ReadSession(func(sess *journal.Session) { prev = sess.World.App })
	next := prev
	if args.Theme == nil {
		next.Theme = nil
	} else {
		next.Theme = map[string]string{}
		for k, v := range args.Theme {
			if !world.SafeThemeValue(v) {
				return invalid("theme value for %q is not a safe CSS literal", k)
			}
			next.Theme[k] = v
		}
	}
	return t.applyEdit(journal.OpSetAppConfig, journal.SetAppConfigPayload{Config: next, Prev: &prev})
}

// ResetSession truncates the journal to zero entries, reloads, and notifies subscribers.
func (t *Tools) ResetSession(_ context.Context, _ ResetSessionArgs) Result {
	if err := t.live.TruncateAndReload(0); err != nil {
		return internalFailure("reset session", err)
	}
	t.live.Notify("session_reset", "")
	return ok(nil)
}

func (t *Tools) Undo(_ context.Context, _ UndoArgs) Result {
	if err := t.live.UndoLast(); err != nil {
		if errors.Is(err, live.ErrNothingToUndo) {
			return invalid("nothing to undo")
		}
		return internalFailure("undo", err)
	}
	return ok(nil)
}

func (t *Tools) Chat(_ context.Context, args ChatArgs) Result {
	if args.Text == "" {
		return invalid("text required")
	}
	kind := journal.KindChatUser
	if args.Role == "assistant" {
		kind = journal.KindChatAssistant
	}
	return t.applyEntry(kind, "", journal.ChatMessagePayload{Text: args.Text, ACPSession: args.ACPSession})
}

func (t *Tools) applyEdit(op journal.Op, payload any) Result {
	return t.applyEntry(journal.KindWorldEdit, op, payload)
}

func (t *Tools) applyEntry(kind journal.Kind, op journal.Op, payload any) Result {
	entry, err := journal.NewEntry(t.nextEntryID(), time.Now().UTC(), kind, op, payload)
	if err != nil {
		return internalFailure("build entry", err)
	}
	if err := t.live.Apply(entry); err != nil {
		if pc, ok := errors.AsType[*journal.PageConflictError](err); ok {
			return pageConflict(pc)
		}
		if errors.Is(err, journal.ErrAppConfigChanged) {
			return conflict("the app config changed while this edit was being applied: refetch and retry").
				withHint("call world_get without a path to read the current app config under app, then send the edit again")
		}
		if r, ok := rowsRefusal(op, err); ok {
			return r
		}
		return internalFailure("apply entry", err)
	}
	return Result{OK: true, Result: map[string]any{"entry_id": entry.ID}}
}

func pageRefetchHint(path string) string {
	return fmt.Sprintf("call world_get with path %q to read the new tree, then re-emit the patch with the current _id and version", "pages."+path)
}

func pageConflict(pc *journal.PageConflictError) Result {
	if pc.Have < 0 {
		return conflict("page %q was deleted while the patch was being applied", pc.Path).
			withHint("call world_get without a path to see the current pages")
	}
	if pc.Replaced {
		return conflict("page %q was deleted and added again while the patch was being applied: refetch and retry", pc.Path).
			withHint(pageRefetchHint(pc.Path))
	}
	return conflict("page %q changed while the patch was being applied (now version %d, patch built from version %d): refetch and retry",
		pc.Path, pc.Have, pc.Want).withHint(pageRefetchHint(pc.Path))
}

const internalErr = "internal error"

func internalFailure(what string, err error) Result {
	slog.Error("kiln/protocol: "+what, "error", err)
	return Result{OK: false, Error: internalErr, Kind: "internal"}
}

func (t *Tools) requirePlan(planID string, target journal.PlanTarget) Result {
	if planID == "" {
		return needsPlan(target, "no plan_id supplied: call propose_plan listing this destructive op in `targets`, then await user approval")
	}
	var res Result
	done := false
	t.live.ReadSession(func(sess *journal.Session) {
		plan, exists := sess.Plans[planID]
		if !exists {
			res = needsPlan(target, fmt.Sprintf("plan %q not found", planID))
			return
		}
		if plan.Rejected {
			res = needsPlan(target, fmt.Sprintf("plan %q was rejected: propose a new plan", planID))
			return
		}
		if !plan.Approved {
			res = needsPlan(target, fmt.Sprintf("plan %q is not yet approved by the user", planID))
			return
		}
		if !slices.Contains(plan.Targets, target) {
			res = needsPlan(target, fmt.Sprintf("plan %q does not list this op in `targets`: propose a plan that includes %+v", planID, target))
			return
		}
		if sess.Consumed[planID][target.Op+":"+target.Name] {
			res = needsPlan(target, fmt.Sprintf("plan %q already consumed for this target: propose a new plan", planID))
			return
		}
		done = true
	})
	if !done && !res.OK {
		return res
	}
	return Result{OK: true}
}

func ok(v any) Result {
	return Result{OK: true, Result: v}
}

func failure(format string, a ...any) Result {
	return Result{OK: false, Error: fmt.Sprintf(format, a...)}
}

func invalid(format string, a ...any) Result {
	r := failure(format, a...)
	r.Kind = "validation"
	return r
}

func notFound(format string, a ...any) Result {
	r := failure(format, a...)
	r.Kind = "not_found"
	return r
}

func conflict(format string, a ...any) Result {
	r := failure(format, a...)
	r.Kind = "conflict"
	return r
}

func needsPlan(target journal.PlanTarget, hint string) Result {
	return Result{
		OK:   false,
		Kind: "needs_plan",
		Result: map[string]any{
			"target": target,
		},
		Error: "destructive op blocked: needs an approved plan",
		Hint:  hint,
	}
}

func (r Result) withHint(h string) Result {
	r.Hint = h
	return r
}
