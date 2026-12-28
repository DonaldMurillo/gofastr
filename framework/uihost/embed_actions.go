package uihost

import (
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"sort"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	fembed "github.com/DonaldMurillo/gofastr/framework/embed"
	"github.com/DonaldMurillo/gofastr/internal/actionscan"
)

func (ds *UIHost) enforceNoServerActionsOnEmbeds() {
	if ds.embedHost == nil {
		return
	}
	ds.refuseNamedScreenActions()
	ds.warnActionsNoFrameGets()
	offenders := ds.serverActionOffenders()
	if len(offenders) == 0 {
		return
	}
	for _, name := range ds.embedHost.Names() {
		resolved, ok := ds.embedHost.Lookup(name)
		if !ok {
			continue
		}
		if off, hit := ds.surfaceOffender(resolved, offenders); hit {
			panic(fmt.Sprintf(
				"uihost: embed surface %q renders screen %q, whose component "+
					"tree reaches %s: a component with a registered server "+
					"action %q. G.serverAction is refused inside a frame (the "+
					"action registry is app-global with no relationship to any "+
					"surface, so honouring a grant would let a credential minted "+
					"for one surface invoke any action in the app), and every "+
					"compiled action ships to the frame in one bundle, so a "+
					"CHILD's action fails in the customer's page rather than "+
					"here. The compiler accepts only the canonical call spelling "+
					"G.serverAction(...), with no whitespace before '('. Use an "+
					"island RPC, a form POST, or polling instead: all three work "+
					"in a frame.",
				name, resolved.Path(), off.describe(), off.event,
			))
		}
	}
}

// surfaceOffender is the first offender the surface names in Components or
// its screen reaches. The named ones are checked whether or not the screen
// is registered yet, since the bundle ships them by name.
func (ds *UIHost) surfaceOffender(resolved *fembed.ResolvedSurface, offenders []serverActionOffender) (serverActionOffender, bool) {
	var reachable map[reflect.Type]bool
	if scr, ok := ds.App.Router.ScreenByPattern(resolved.Path()); ok && scr.Component != nil {
		reachable = reachableComponentTypes(scr.Component)
	}
	for _, off := range offenders {
		if reachable[off.typ] || slices.Contains(resolved.Components, off.componentID) {
			return off, true
		}
	}
	return serverActionOffender{}, false
}

// refuseNamedScreenActions panics when a surface's Components names an id a
// screen owns: naming it would hand a frame that screen's actions, which is
// what the per-screen filter exists to stop.
func (ds *UIHost) refuseNamedScreenActions() {
	named := ds.embedNamedComponents()
	ds.mu.RLock()
	defer ds.mu.RUnlock()
	for _, id := range slices.Sorted(maps.Keys(named)) {
		if ds.actionScreens[id] != nil {
			panic(fmt.Sprintf("uihost: an embed surface names %q in Components, and that id is a screen's own actions. "+
				"Components takes the ids passed to CompileActions for components a screen builds while it renders; "+
				"to show a screen in a frame, make it a surface.", id))
		}
	}
}

type serverActionOffender struct {
	componentID string
	typeName    string
	typ         reflect.Type
	event       string
}

func (o serverActionOffender) describe() string {
	if o.typeName == "" {
		return fmt.Sprintf("component %q", o.componentID)
	}
	return fmt.Sprintf("component %q (%s)", o.componentID, o.typeName)
}

func (ds *UIHost) serverActionOffenders() []serverActionOffender {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	var out []serverActionOffender
	for id, actions := range ds.actionHandlers {
		if actions == nil {
			continue
		}
		comp := ds.actionComps[id]
		if comp == nil {
			continue
		}
		typ := componentTypeKey(reflect.TypeOf(comp))
		for _, def := range actions.All() {
			if serverActionCall(def.ClientJS) {
				out = append(out, serverActionOffender{
					componentID: id,
					typeName:    reflect.TypeOf(comp).String(),
					typ:         typ,
					event:       def.Event,
				})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].componentID != out[j].componentID {
			return out[i].componentID < out[j].componentID
		}
		return out[i].event < out[j].event
	})
	return out
}

var componentInterface = reflect.TypeFor[component.Component]()

const reachWalkBudget = 50000

const reachWalkDepth = 64

var reachStopPackages = map[string]bool{
	"github.com/DonaldMurillo/gofastr/core-ui/app": true,
	"github.com/DonaldMurillo/gofastr/core/router": true,
	"database/sql": true,
	"net/http":     true,
	"context":      true,
	"sync":         true,
	"reflect":      true,
	"testing":      true,
}

var reachStopTypes = map[string]bool{
	"github.com/DonaldMurillo/gofastr/framework/uihost.UIHost": true,
	"github.com/DonaldMurillo/gofastr/framework.App":           true,
}

type reachKey struct {
	typ reflect.Type
	ptr uintptr
}

type reachWalker struct {
	found  map[reflect.Type]bool
	seen   map[reachKey]bool
	budget int
}

func reachableComponentTypes(root component.Component) map[reflect.Type]bool {
	w := &reachWalker{
		found:  map[reflect.Type]bool{},
		seen:   map[reachKey]bool{},
		budget: reachWalkBudget,
	}
	w.walk(reflect.ValueOf(root), 0)
	return w.found
}

func componentTypeKey(t reflect.Type) reflect.Type {
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

func isComponentType(t reflect.Type) bool {
	if t == nil || t.Kind() == reflect.Interface {
		return false
	}
	if t.Implements(componentInterface) {
		return true
	}
	return reflect.PointerTo(t).Implements(componentInterface)
}

func stopPackage(t reflect.Type) bool {
	for t != nil && (t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array) {
		t = t.Elem()
	}
	if t == nil {
		return false
	}
	return reachStopPackages[t.PkgPath()] || reachStopTypes[t.PkgPath()+"."+t.Name()]
}

func (w *reachWalker) walk(v reflect.Value, depth int) {
	if w.budget <= 0 || depth > reachWalkDepth || !v.IsValid() {
		return
	}
	w.budget--
	t := v.Type()
	if stopPackage(t) {
		return
	}
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() || !w.mark(t, v.Pointer()) {
			return
		}
		w.record(t)
		w.walk(v.Elem(), depth+1)
	case reflect.Interface:
		if v.IsNil() {
			return
		}
		w.walk(v.Elem(), depth+1)
	case reflect.Struct:
		w.record(t)
		for _, field := range v.Fields() {
			w.walk(field, depth+1)
		}
	case reflect.Slice:
		if v.IsNil() || !w.mark(t, v.Pointer()) {
			return
		}
		w.record(t)
		for i := 0; i < v.Len(); i++ {
			w.walk(v.Index(i), depth+1)
		}
	case reflect.Array:
		w.record(t)
		for i := 0; i < v.Len(); i++ {
			w.walk(v.Index(i), depth+1)
		}
	case reflect.Map:
		if v.IsNil() || !w.mark(t, v.Pointer()) {
			return
		}
		iter := v.MapRange()
		for iter.Next() {
			w.walk(iter.Key(), depth+1)
			w.walk(iter.Value(), depth+1)
		}
	default:
		w.record(t)
	}
}

func (w *reachWalker) mark(t reflect.Type, p uintptr) bool {
	k := reachKey{typ: t, ptr: p}
	if w.seen[k] {
		return false
	}
	w.seen[k] = true
	return true
}

func (w *reachWalker) record(t reflect.Type) {
	if isComponentType(t) {
		w.found[componentTypeKey(t)] = true
	}
}

func (ds *UIHost) embedReachableSurfaceComponents() (map[reflect.Type]bool, map[*app.Screen]bool) {
	if ds.embedHost == nil || ds.App == nil || ds.App.Router == nil {
		return nil, nil
	}
	types := map[reflect.Type]bool{}
	screens := map[*app.Screen]bool{}
	for _, name := range ds.embedHost.Names() {
		resolved, ok := ds.embedHost.Lookup(name)
		if !ok {
			continue
		}
		scr, ok := ds.App.Router.ScreenByPattern(resolved.Path())
		if !ok || scr.Component == nil {
			continue
		}
		screens[scr] = true
		maps.Copy(types, reachableComponentTypes(scr.Component))
	}
	return types, screens
}

// embedActionJS leaves out a named component that has a server action. Boot
// refuses one, but a component may be compiled after boot.
func (ds *UIHost) embedActionJS() string {
	types, screens := ds.embedReachableSurfaceComponents()
	named := ds.embedNamedComponents()
	if len(named) > 0 {
		for _, off := range ds.serverActionOffenders() {
			delete(named, off.componentID)
		}
	}
	return ds.getActionJSFor(types, screens, named)
}

// embedNamedComponents is the CompileActions ids the surfaces name in Components.
func (ds *UIHost) embedNamedComponents() map[string]bool {
	named := map[string]bool{}
	if ds.embedHost == nil {
		return named
	}
	for _, name := range ds.embedHost.Names() {
		if resolved, ok := ds.embedHost.Lookup(name); ok {
			for _, id := range resolved.Components {
				named[id] = true
			}
		}
	}
	return named
}

// actionsNoFrameGets lists the ids compiled by a direct CompileActions call,
// so with no owning screen, that no surface reaches or names. A frame that
// renders such a component draws its buttons and ships no handler for them.
func (ds *UIHost) actionsNoFrameGets() []string {
	types, _ := ds.embedReachableSurfaceComponents()
	named := ds.embedNamedComponents()
	ds.mu.RLock()
	defer ds.mu.RUnlock()
	var out []string
	for id, comp := range ds.actionComps {
		if comp != nil && ds.actionScreens[id] == nil && !named[id] && !types[componentTypeKey(reflect.TypeOf(comp))] {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

func (ds *UIHost) warnActionsNoFrameGets() {
	named := ds.embedNamedComponents()
	ds.mu.RLock()
	for _, id := range slices.Sorted(maps.Keys(named)) {
		if _, compiled := ds.actionJS[id]; !compiled {
			slog.Warn("uihost: an embed surface names a component in Components that no CompileActions call has made yet; check the id",
				"component", id)
		}
	}
	ds.mu.RUnlock()
	for _, id := range ds.actionsNoFrameGets() {
		slog.Warn("uihost: no embed frame gets this component's actions; if a surface's screen builds it while rendering, name it in that Surface's Components",
			"component", id)
	}
}

func serverActionCall(clientJS string) bool {
	return actionscan.ServerActionCall(clientJS)
}
