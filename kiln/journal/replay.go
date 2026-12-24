package journal

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/asciicase"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

// Replay reads every entry from j and applies it to a fresh Session.
func Replay(j Journal) (*Session, error) {
	entries, err := j.Read()
	if err != nil {
		return nil, fmt.Errorf("journal: read for replay: %w", err)
	}
	return ReplayEntries(entries)
}

// ReplayEntries applies entries to a fresh Session.
func ReplayEntries(entries []Entry) (*Session, error) {
	s := NewSession()
	s.replaying = true
	defer func() { s.replaying = false }()
	for i, e := range entries {
		if err := Apply(s, e); err != nil {
			return nil, fmt.Errorf("journal: apply entry %d (id=%s kind=%s op=%s): %w", i+1, e.ID, e.Kind, e.Op, err)
		}
	}
	return s, nil
}

// Apply applies one Entry to s.
func Apply(s *Session, e Entry) error {
	switch e.Kind {
	case KindWorldEdit:
		return applyWorldEdit(s, e)
	case KindChatUser, KindChatAssistant:
		return applyChatMessage(s, e)
	case KindToolCall:
		return applyToolCall(s, e)
	case KindToolResult:
		return applyToolResult(s, e)
	case KindPlanProposed:
		return applyPlanProposed(s, e)
	case KindPlanApproved:
		return applyPlanApproved(s, e)
	case KindPlanRejected:
		return applyPlanRejected(s, e)
	default:
		return fmt.Errorf("unknown entry kind %q", e.Kind)
	}
}

func applyChatMessage(s *Session, e Entry) error {
	var p ChatMessagePayload
	if err := e.Decode(&p); err != nil {
		return err
	}
	s.Chat = append(s.Chat, ChatEvent{EntryID: e.ID, Timestamp: e.Timestamp, Kind: e.Kind, Message: &p})
	return nil
}

func applyToolCall(s *Session, e Entry) error {
	var p ToolCallPayload
	if err := e.Decode(&p); err != nil {
		return err
	}
	s.Chat = append(s.Chat, ChatEvent{EntryID: e.ID, Timestamp: e.Timestamp, Kind: e.Kind, Call: &p})
	return nil
}

func applyToolResult(s *Session, e Entry) error {
	var p ToolResultPayload
	if err := e.Decode(&p); err != nil {
		return err
	}
	s.Chat = append(s.Chat, ChatEvent{EntryID: e.ID, Timestamp: e.Timestamp, Kind: e.Kind, Result: &p})
	return nil
}

func applyPlanProposed(s *Session, e Entry) error {
	var p PlanProposedPayload
	if err := e.Decode(&p); err != nil {
		return err
	}
	if strings.TrimSpace(p.PlanID) == "" {
		return fmt.Errorf("plan_proposed: empty plan_id")
	}
	s.Plans[p.PlanID] = &Plan{
		PlanID:     p.PlanID,
		ProposedAt: e.Timestamp,
		Steps:      append([]string(nil), p.Steps...),
		Reason:     p.Reason,
		Targets:    append([]PlanTarget(nil), p.Targets...),
	}
	return nil
}

func applyPlanApproved(s *Session, e Entry) error {
	var p PlanApprovedPayload
	plan, err := decodeOpenPlan(s, e, &p, &p.PlanID, "plan_approved", "rejected", isPlanRejected)
	if err != nil {
		return err
	}
	plan.approve(e.Timestamp, p.Modified)
	return nil
}

func applyPlanRejected(s *Session, e Entry) error {
	var p PlanRejectedPayload
	plan, err := decodeOpenPlan(s, e, &p, &p.PlanID, "plan_rejected", "approved", isPlanApproved)
	if err != nil {
		return err
	}
	plan.reject(e.Timestamp, p.Reason)
	return nil
}

func isPlanApproved(pl *Plan) bool { return pl.Approved }
func isPlanRejected(pl *Plan) bool { return pl.Rejected }

func (p *Plan) approve(at time.Time, modified bool) {
	p.Approved = true
	p.ApprovedAt = at
	p.Modified = modified
}

func (p *Plan) reject(at time.Time, reason string) {
	p.Rejected = true
	p.RejectedAt = at
	p.RejectReason = reason
}

func decodeOpenPlan(s *Session, e Entry, dst any, planID *string, kind, closedAs string, closed func(*Plan) bool) (*Plan, error) {
	if err := e.Decode(dst); err != nil {
		return nil, err
	}
	return openPlan(s, kind, *planID, closedAs, closed)
}

func openPlan(s *Session, kind, planID, closedAs string, closed func(*Plan) bool) (*Plan, error) {
	plan, ok := s.Plans[planID]
	if !ok {
		return nil, fmt.Errorf("%s references unknown plan_id %q", kind, planID)
	}
	if closed(plan) {
		return nil, fmt.Errorf("%s on already-%s plan %q", kind, closedAs, planID)
	}
	return plan, nil
}

var worldEditHandlers = map[Op]func(*Session, Entry) error{
	OpSetAppConfig:      applySetAppConfig,
	OpSetScaffold:       applySetScaffold,
	OpAddEntity:         applyAddEntity,
	OpUpdateEntity:      applyUpdateEntity,
	OpDeleteEntity:      applyDeleteEntity,
	OpAddField:          applyAddField,
	OpDeleteField:       applyDeleteField,
	OpAddPage:           applyAddPage,
	OpDeletePage:        applyDeletePage,
	OpUpdatePageElement: applyUpdatePageElement,
	OpAddHook:           applyAddHook,
	OpDeleteHook:        applyDeleteHook,
	OpAddRoute:          applyAddRoute,
	OpDeleteRoute:       applyDeleteRoute,
	OpAddSeed:           applyAddSeed,
	OpAddMiddleware:     applyAddMiddleware,
}

func applyWorldEdit(s *Session, e Entry) error {
	fn, ok := worldEditHandlers[e.Op]
	if !ok {
		return fmt.Errorf("unknown world edit op %q", e.Op)
	}
	return fn(s, e)
}

func applySetAppConfig(s *Session, e Entry) error {
	var p SetAppConfigPayload
	if err := e.Decode(&p); err != nil {
		return err
	}
	if err := checkAppConfigPrev(s, p.Prev); err != nil {
		return err
	}
	cfg := p.Config
	if p.Prev == nil {
		if err := world.ValidateAppConfig(&cfg); err != nil {
			return fmt.Errorf("set_app_config: %w", err)
		}
	} else {
		if strings.TrimSpace(cfg.Name) == "" && strings.TrimSpace(p.Prev.Name) != "" {
			return fmt.Errorf("set_app_config: cannot clear the app name (was %q)", p.Prev.Name)
		}
		world.NormalizeAPIPrefix(&cfg)
	}
	s.World.App = cfg
	return nil
}

func checkAppConfigPrev(s *Session, prev *world.AppConfig) error {
	if prev == nil || s.replaying {
		return nil
	}
	have, err := json.Marshal(s.World.App)
	if err != nil {
		return err
	}
	want, err := json.Marshal(*prev)
	if err != nil {
		return err
	}
	if string(have) != string(want) {
		return ErrAppConfigChanged
	}
	return nil
}

func applySetScaffold(s *Session, e Entry) error {
	var p SetScaffoldPayload
	if err := e.Decode(&p); err != nil {
		return err
	}
	if err := world.ValidateScaffold(p.Nav, p.Endpoints, map[string][]world.NamedStub{
		"middleware": p.Middleware,
		"plugins":    p.Plugins,
		"helpers":    p.Helpers,
	}); err != nil {
		return fmt.Errorf("set_scaffold: %w", err)
	}
	w := s.World
	w.Nav = p.Nav
	w.Endpoints = p.Endpoints
	w.MiddlewareStubs = p.Middleware
	w.Plugins = p.Plugins
	w.Helpers = p.Helpers
	return nil
}

func validateWorldEntity(op string, ent *world.Entity) error {
	if ent == nil {
		return fmt.Errorf("%s: nil entity", op)
	}
	if ent.MultiTenant {
		return fmt.Errorf("%s: entity %q sets multi_tenant, which kiln cannot honour (it cannot choose the app-specific tenant resolver): use owner_field, or add tenant middleware in owned Go after freeze", op, ent.Name)
	}
	return validateEntityEndpoints(op, ent)
}

func applyAddEntity(s *Session, e Entry) error {
	var p AddEntityPayload
	if err := e.Decode(&p); err != nil {
		return err
	}
	if p.Entity == nil {
		return fmt.Errorf("add_entity: nil entity")
	}
	if p.Entity.Name == "" {
		return fmt.Errorf("add_entity: entity has empty name")
	}
	if err := validateWorldEntity("add_entity", p.Entity); err != nil {
		return err
	}
	w := s.World
	if _, exists := w.Entities[p.Entity.Name]; exists {
		return fmt.Errorf("add_entity: %q already exists", p.Entity.Name)
	}
	if page := world.EntityCollidesWithPage(w, p.Entity); page != "" {
		return fmt.Errorf("add_entity %q: CRUD mount collides with page %q", p.Entity.Name, page)
	}
	w.Entities[p.Entity.Name] = p.Entity
	return nil
}

func applyUpdateEntity(s *Session, e Entry) error {
	var p UpdateEntityPayload
	if err := e.Decode(&p); err != nil {
		return err
	}
	if err := validateWorldEntity("update_entity", p.Entity); err != nil {
		return err
	}
	w := s.World
	if _, exists := w.Entities[p.Entity.Name]; !exists {
		return fmt.Errorf("update_entity: %q not found", p.Entity.Name)
	}
	if page := world.EntityCollidesWithPage(w, p.Entity); page != "" {
		return fmt.Errorf("update_entity %q: CRUD mount collides with page %q", p.Entity.Name, page)
	}
	if err := s.spendPlan(p.PlanID, PlanTarget{Op: "update_entity", Name: p.Entity.Name}); err != nil {
		return err
	}
	w.Entities[p.Entity.Name] = p.Entity
	pruneSeedColumns(w, p.Entity.Name, func(col string) string {
		if asciicase.EqualFold(col, "id") {
			return col
		}
		i := slices.IndexFunc(p.Entity.Fields, func(f world.Field) bool { return asciicase.EqualFold(f.Name, col) })
		if i < 0 {
			return ""
		}
		return p.Entity.Fields[i].Name
	})
	return nil
}

func applyDeleteEntity(s *Session, e Entry) error {
	var p DeleteEntityPayload
	if err := e.Decode(&p); err != nil {
		return err
	}
	w := s.World
	if err := deleteSpendingPlan(s, p.PlanID, "delete_entity", p.Name, w.Entities); err != nil {
		return err
	}
	kept := make([]*world.Seed, 0, len(w.Seeds))
	for _, sd := range w.Seeds {
		if sd == nil || sd.Entity != p.Name {
			kept = append(kept, sd)
		}
	}
	w.Seeds = kept
	keptHooks := make([]*world.Hook, 0, len(w.Hooks))
	for _, h := range w.Hooks {
		if h == nil || h.Entity != p.Name {
			keptHooks = append(keptHooks, h)
		}
	}
	w.Hooks = keptHooks
	return nil
}

func applyAddField(s *Session, e Entry) error {
	var p AddFieldPayload
	if err := e.Decode(&p); err != nil {
		return err
	}
	ent, ok := s.World.Entities[p.Entity]
	if !ok {
		return fmt.Errorf("add_field: entity %q not found", p.Entity)
	}
	for _, f := range ent.Fields {
		if f.Name == p.Field.Name {
			return fmt.Errorf("add_field: %s.%s already exists", p.Entity, p.Field.Name)
		}
	}
	ent.Fields = append(ent.Fields, p.Field)
	return nil
}

func applyDeleteField(s *Session, e Entry) error {
	var p DeleteFieldPayload
	if err := e.Decode(&p); err != nil {
		return err
	}
	w := s.World
	ent, ok := w.Entities[p.Entity]
	if !ok {
		return fmt.Errorf("delete_field: entity %q not found", p.Entity)
	}
	i := slices.IndexFunc(ent.Fields, func(f world.Field) bool { return f.Name == p.Field })
	if i < 0 {
		return fmt.Errorf("delete_field: %s.%s not found", p.Entity, p.Field)
	}
	if err := s.spendPlan(p.PlanID, PlanTarget{Op: "delete_field", Name: p.Entity + "." + p.Field}); err != nil {
		return err
	}
	ent.Fields = append(ent.Fields[:i], ent.Fields[i+1:]...)
	pruneSeedColumns(w, p.Entity, func(col string) string {
		if asciicase.EqualFold(col, p.Field) {
			return ""
		}
		return col
	})
	return nil
}

func applyAddPage(s *Session, e Entry) error {
	var p AddPagePayload
	if err := e.Decode(&p); err != nil {
		return err
	}
	if p.Page == nil {
		return fmt.Errorf("add_page: nil page")
	}
	if p.Page.Path == "" {
		return fmt.Errorf("add_page: missing page.path")
	}
	if err := world.ValidatePageActions(p.Page); err != nil {
		return fmt.Errorf("add_page %q: %w", p.Page.Path, err)
	}
	if err := world.ValidatePageTree(p.Page.Tree); err != nil {
		return fmt.Errorf("add_page %q: %w", p.Page.Path, err)
	}
	w := s.World
	if _, exists := w.Pages[p.Page.Path]; exists {
		return fmt.Errorf("add_page: %q already exists", p.Page.Path)
	}
	if ent := world.PageCollidesWithEntity(w, p.Page.Path); ent != "" {
		return fmt.Errorf("add_page %q: collides with entity %q's CRUD mount", p.Page.Path, ent)
	}
	w.Pages[p.Page.Path] = p.Page
	return nil
}

func applyDeletePage(s *Session, e Entry) error {
	var p DeletePagePayload
	if err := e.Decode(&p); err != nil {
		return err
	}
	return deleteSpendingPlan(s, p.PlanID, "delete_page", p.Path, s.World.Pages)
}

func applyUpdatePageElement(s *Session, e Entry) error {
	var p UpdatePageElementPayload
	if err := e.Decode(&p); err != nil {
		return err
	}
	if p.New == nil {
		return fmt.Errorf("update_page_element %q: nil page", p.Path)
	}
	if err := world.ValidatePageActions(p.New); err != nil {
		return fmt.Errorf("update_page_element %q: %w", p.Path, err)
	}
	if err := world.ValidatePageTree(p.New.Tree); err != nil {
		return fmt.Errorf("update_page_element %q: %w", p.Path, err)
	}
	if err := checkPagePatchPrev(s, p.Path, p.Prev); err != nil {
		return err
	}
	s.World.Pages[p.Path] = p.New
	return nil
}

func checkPagePatchPrev(s *Session, path string, prev *world.Page) error {
	cur, exists := s.World.Pages[path]
	if !exists {
		if prev != nil {
			return &PageConflictError{Path: path, Want: prev.Version, Have: -1}
		}
		return fmt.Errorf("update_page_element: page %q not found", path)
	}
	if prev == nil || s.replaying {
		return nil
	}
	if cur.Version != prev.Version {
		return &PageConflictError{Path: path, Want: prev.Version, Have: cur.Version}
	}
	if cur.Gen != prev.Gen {
		return &PageConflictError{Path: path, Want: prev.Version, Have: cur.Version, Replaced: true}
	}
	return nil
}

func applyAddHook(s *Session, e Entry) error {
	var p AddHookPayload
	if err := e.Decode(&p); err != nil {
		return err
	}
	if p.Hook == nil || p.Hook.ID == "" {
		return fmt.Errorf("add_hook: nil or unidentified hook")
	}
	if err := world.ValidateAction(p.Hook.Action); err != nil {
		return fmt.Errorf("add_hook %q: %w", p.Hook.ID, err)
	}
	for _, h := range s.World.Hooks {
		if h.ID == p.Hook.ID {
			return fmt.Errorf("add_hook: id %q already exists", p.Hook.ID)
		}
	}
	s.World.Hooks = append(s.World.Hooks, p.Hook)
	return nil
}

func applyDeleteHook(s *Session, e Entry) error {
	var p DeleteHookPayload
	if err := e.Decode(&p); err != nil {
		return err
	}
	w := s.World
	i := slices.IndexFunc(w.Hooks, func(h *world.Hook) bool { return h.ID == p.ID })
	if i < 0 {
		return fmt.Errorf("delete_hook: id %q not found", p.ID)
	}
	if err := s.spendPlan(p.PlanID, PlanTarget{Op: "delete_hook", Name: p.ID}); err != nil {
		return err
	}
	w.Hooks = append(w.Hooks[:i], w.Hooks[i+1:]...)
	return nil
}

func applyAddRoute(s *Session, e Entry) error {
	var p AddRoutePayload
	if err := e.Decode(&p); err != nil {
		return err
	}
	if p.Route == nil {
		return fmt.Errorf("add_route: nil route")
	}
	if err := world.ValidateRoute(p.Route); err != nil {
		return fmt.Errorf("add_route: %w", err)
	}
	if err := world.ValidateAction(p.Route.Action); err != nil {
		return fmt.Errorf("add_route %s %s: %w", p.Route.Method, p.Route.Path, err)
	}
	existing := make([]string, 0, len(s.World.Routes))
	for _, r := range s.World.Routes {
		if r.Method == p.Route.Method && r.Path == p.Route.Path {
			return fmt.Errorf("add_route: %s %s already exists", p.Route.Method, p.Route.Path)
		}
		existing = append(existing, r.Method+" "+r.Path)
	}
	if other := world.OverlappingPattern(existing, p.Route.Method+" "+p.Route.Path); other != "" {
		return fmt.Errorf("add_route: %s %s overlaps %s", p.Route.Method, p.Route.Path, other)
	}
	s.World.Routes = append(s.World.Routes, p.Route)
	return nil
}

func applyDeleteRoute(s *Session, e Entry) error {
	var p DeleteRoutePayload
	if err := e.Decode(&p); err != nil {
		return err
	}
	w := s.World
	i := slices.IndexFunc(w.Routes, func(r *world.Route) bool { return r.Method == p.Method && r.Path == p.Path })
	if i < 0 {
		return fmt.Errorf("delete_route: %s %s not found", p.Method, p.Path)
	}
	if err := s.spendPlan(p.PlanID, PlanTarget{Op: "delete_route", Name: p.Method + " " + p.Path}); err != nil {
		return err
	}
	w.Routes = append(w.Routes[:i], w.Routes[i+1:]...)
	return nil
}

func applyAddSeed(s *Session, e Entry) error {
	var p AddSeedPayload
	if err := e.Decode(&p); err != nil {
		return err
	}
	if p.Seed == nil {
		return fmt.Errorf("add_seed: nil seed")
	}
	s.World.Seeds = append(s.World.Seeds, p.Seed)
	return nil
}

func applyAddMiddleware(s *Session, e Entry) error {
	var p AddMiddlewarePayload
	if err := e.Decode(&p); err != nil {
		return err
	}
	if p.Middleware == nil {
		return fmt.Errorf("add_middleware: nil middleware")
	}
	s.World.Middleware = append(s.World.Middleware, p.Middleware)
	return nil
}

// ErrAppConfigChanged reports a stale OpSetAppConfig whose Prev no longer matches the world.
var ErrAppConfigChanged = errors.New("set_app_config: the app config changed after this edit read it")

// PageConflictError reports a stale OpUpdatePageElement whose Prev version or generation no longer matches.
type PageConflictError struct {
	Path     string
	Want     int
	Have     int
	Replaced bool
}

func (e *PageConflictError) Error() string {
	if e.Have < 0 {
		return fmt.Sprintf("update_page_element: page %q was deleted after version %d was read", e.Path, e.Want)
	}
	if e.Replaced {
		return fmt.Sprintf("update_page_element: page %q was deleted and added again after version %d was read", e.Path, e.Want)
	}
	return fmt.Sprintf("update_page_element: page %q is at version %d, the patch was built from version %d", e.Path, e.Have, e.Want)
}

func validateEntityEndpoints(op string, ent *world.Entity) error {
	for _, ep := range ent.Endpoints {
		if err := world.ValidateAction(ep.Action); err != nil {
			return fmt.Errorf("%s: endpoint %s %s: %w", op, ep.Method, ep.Path, err)
		}
	}
	return nil
}

func (s *Session) spendPlan(planID string, target PlanTarget) error {
	if planID == "" {
		return fmt.Errorf("%s %q: no plan_id: destructive edits require an approved plan naming this target", target.Op, target.Name)
	}
	plan, ok := s.Plans[planID]
	if !ok {
		return fmt.Errorf("%s %q: plan %q not found", target.Op, target.Name, planID)
	}
	if plan.Rejected {
		return fmt.Errorf("%s %q: plan %q was rejected", target.Op, target.Name, planID)
	}
	if !plan.Approved {
		return fmt.Errorf("%s %q: plan %q is not approved", target.Op, target.Name, planID)
	}
	listed := slices.Contains(plan.Targets, target)
	if !listed {
		return fmt.Errorf("%s %q: plan %q does not list this target", target.Op, target.Name, planID)
	}
	key := string(target.Op) + ":" + target.Name
	if s.Consumed[planID][key] {
		return fmt.Errorf("%s %q: plan %q was already spent on this target", target.Op, target.Name, planID)
	}
	if s.Consumed == nil {
		s.Consumed = map[string]map[string]bool{}
	}
	if s.Consumed[planID] == nil {
		s.Consumed[planID] = map[string]bool{}
	}
	s.Consumed[planID][key] = true
	return nil
}

func deleteSpendingPlan[V any](s *Session, planID, op, name string, m map[string]V) error {
	if _, exists := m[name]; !exists {
		return fmt.Errorf("%s: %q not found", op, name)
	}
	if err := s.spendPlan(planID, PlanTarget{Op: op, Name: name}); err != nil {
		return err
	}
	delete(m, name)
	return nil
}

func pruneSeedColumns(w *world.World, entity string, nameOf func(col string) string) {
	seeds := slices.Clone(w.Seeds)
	for i, sd := range seeds {
		if sd == nil || sd.Entity != entity {
			continue
		}
		cp := *sd
		cp.Rows = nil
		for _, row := range sd.Rows {
			if kept := renameColumns(row, nameOf); len(kept) > 0 {
				cp.Rows = append(cp.Rows, kept)
			}
		}
		if sd.Weights != nil {
			cp.Weights = renameColumns(sd.Weights, nameOf)
		}
		seeds[i] = &cp
	}
	w.Seeds = seeds
}

func renameColumns[V any](byColumn map[string]V, nameOf func(col string) string) map[string]V {
	out := map[string]V{}
	for col, v := range byColumn {
		if name := nameOf(col); name != "" {
			out[name] = v
		}
	}
	return out
}
