package uihost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"sort"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/i18n"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
)

// CompileActions compiles a component's action methods to JS, caches the
// result under componentID (first call wins) and stores the registry the
// server-action endpoint invokes. An action compiled by a direct call has
// no owning screen, so no screen Policy runs before its Go handler.
func (ds *UIHost) CompileActions(componentID string, comp component.Component) string {
	ds.mu.Lock()
	defer ds.mu.Unlock()

	if js, ok := ds.actionJS[componentID]; ok {
		return js
	}

	if ic, ok := comp.(component.InteractiveComponent); ok {
		actions := component.ExtractActions(ic)
		if actions != nil {
			js := actionsToJS(componentID, actions)
			ds.actionJS[componentID] = js
			ds.actionHash[componentID] = hashStrings(js)
			ds.actionHandlers[componentID] = actions
			ds.actionComps[componentID] = comp
			return js
		}
	}
	return ""
}

// AutoCompileActions compiles the actions of every registered screen that
// implements InteractiveComponent, under the id its ComponentID method
// declares or one derived from the route path. It panics when two routes
// derive one id.
func (ds *UIHost) AutoCompileActions() {
	claimed := make(map[string]string, len(ds.App.Routes()))
	for _, route := range ds.App.Routes() {
		screen, ok := ds.App.Router.ScreenByPattern(route.Path)
		if !ok {
			continue
		}
		if _, ok := screen.Component.(component.InteractiveComponent); ok {
			var id string
			if cid, ok := screen.Component.(interface{ ComponentID() string }); ok {
				id = cid.ComponentID()
			} else {
				id = pathToActionID(route.Path)
			}
			if prev, taken := claimed[id]; taken && prev != route.Path {
				panic(fmt.Sprintf(
					"uihost: screens %q and %q both derive server-action id %q; "+
						"one screen's Go handlers would be unreachable and its data-action clicks "+
						"would run the other's. Give one of them an explicit ComponentID() string "+
						"method or rename the route.",
					prev, route.Path, id))
			}
			claimed[id] = route.Path
			ds.CompileActions(id, screen.Component)
			ds.mu.Lock()
			ds.actionScreens[id] = screen
			ds.mu.Unlock()
		}
	}
}

func pathToActionID(path string) string {
	path = strings.TrimPrefix(path, "/")
	if path == "" {
		return "home"
	}
	return strings.NewReplacer("/", "-", ":", "").Replace(path)
}

// GetActionJS returns all compiled action JS concatenated, sorted by
// component id.
func (ds *UIHost) GetActionJS() string {
	ds.mu.RLock()
	defer ds.mu.RUnlock()
	sb := borrowBuilder()
	defer returnBuilder(sb)
	for _, name := range slices.Sorted(maps.Keys(ds.actionJS)) {
		sb.WriteString(ds.actionJS[name])
		sb.WriteByte('\n')
	}
	return sb.String()
}

// getActionJSFor returns compiled action JS concatenated, sorted by
// component id, restricted to components whose type is in types (and when
// screens is non-nil, excluding screen-owned registries outside screens) and
// to the named ids no screen owns.
func (ds *UIHost) getActionJSFor(types map[reflect.Type]bool, screens map[*app.Screen]bool, named map[string]bool) string {
	if len(types) == 0 && len(named) == 0 {
		return ""
	}
	ds.mu.RLock()
	defer ds.mu.RUnlock()

	sb := borrowBuilder()
	defer returnBuilder(sb)
	for _, name := range slices.Sorted(maps.Keys(ds.actionJS)) {
		if named[name] && ds.actionScreens[name] == nil || ds.actionReachedLocked(name, types, screens) {
			sb.WriteString(ds.actionJS[name])
			sb.WriteString("\n")
		}
	}
	return sb.String()
}

// actionReachedLocked reports whether the component compiled under name is of
// one of types and, when it has an owning screen, that screen is in screens.
func (ds *UIHost) actionReachedLocked(name string, types map[reflect.Type]bool, screens map[*app.Screen]bool) bool {
	if scr := ds.actionScreens[name]; screens != nil && scr != nil && !screens[scr] {
		return false
	}
	comp := ds.actionComps[name]
	return comp != nil && types[componentTypeKey(reflect.TypeOf(comp))]
}

// HasActions reports whether any component has compiled action JS,
// without building the bundle.
func (ds *UIHost) HasActions() bool {
	ds.mu.RLock()
	defer ds.mu.RUnlock()
	return len(ds.actionJS) > 0
}

func (ds *UIHost) actionScriptTags(page string) []string {
	ds.mu.RLock()
	defer ds.mu.RUnlock()
	if len(ds.actionJS) == 0 {
		return nil
	}
	var ids []string
	var seen map[string]struct{}
	for rest := page; ; {
		id, next, ok := nextActionAttrID(rest)
		if !ok {
			break
		}
		rest = next
		if _, exists := ds.actionJS[id]; !exists {
			continue
		}
		if seen == nil {
			seen = make(map[string]struct{}, 4)
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil
	}
	sort.Strings(ids)
	tags := make([]string, len(ids))
	for i, id := range ids {
		tags[i] = `<script defer src="/__gofastr/widget/` + id + `.js?v=` + ds.actionHash[id] + `"></script>`
	}
	return tags
}

func nextActionAttrID(rest string) (id, next string, ok bool) {
	for {
		idx := strings.Index(rest, "data-")
		if idx < 0 {
			return "", "", false
		}
		rest = rest[idx+len("data-"):]
		var after string
		switch {
		case strings.HasPrefix(rest, `component="`):
			after = rest[len(`component="`):]
		case strings.HasPrefix(rest, `widget="`):
			after = rest[len(`widget="`):]
		default:
			continue
		}
		end := strings.IndexByte(after, '"')
		if end < 0 {
			return "", "", false
		}
		return after[:end], after[end+1:], true
	}
}

func (ds *UIHost) handleActionsJS(w http.ResponseWriter, r *http.Request) {
	if !ds.requireSessionOrEmbedGrant(w, r) {
		return
	}
	js := ds.GetActionJS()
	serveVersionedText(w, r, "application/javascript; charset=utf-8", js, hashStrings(js), true)
}

// serverActionRequest is the body of POST /__gofastr/action.
type serverActionRequest struct {
	Action      string            `json:"action"`
	Params      map[string]string `json:"params"`
	Session     string            `json:"session"`
	ComponentID string            `json:"componentId"`
	Page        string            `json:"page"`
}

func (ds *UIHost) handleServerAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w, r)
		return
	}
	if rejectCrossOrigin(w, r) {
		return
	}
	if r.ContentLength > maxMutatingBodyBytes {
		i18n.HTTPError(w, r, http.StatusRequestEntityTooLarge, i18n.StatusPhrase(http.StatusRequestEntityTooLarge))
		return
	}
	var body serverActionRequest
	if !decodeBounded(w, r, &body) {
		return
	}
	actionDef, ok := ds.compiledAction(body.ComponentID, body.Action)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if _, ok := ds.requireValidSession(w, r); !ok {
		return
	}
	if !ds.actionAllowedOnPage(w, r, body.ComponentID, body.Page) {
		return
	}
	runServerAction(w, r, body.Action, body.Params, actionDef)
}

// compiledAction is the action event a compiled component registered.
func (ds *UIHost) compiledAction(componentID, actionName string) (component.ActionDef, bool) {
	ds.mu.RLock()
	reg := ds.actionHandlers[componentID]
	ds.mu.RUnlock()
	if reg == nil {
		return component.ActionDef{}, false
	}
	return reg.Get(actionName)
}

// actionAllowedOnPage runs the owning screen's policy, judged on the page the
// client names when that page resolves to the screen; an action compiled with
// no owning screen has no policy to run.
func (ds *UIHost) actionAllowedOnPage(w http.ResponseWriter, r *http.Request, componentID, page string) bool {
	ds.mu.RLock()
	screen := ds.actionScreens[componentID]
	ds.mu.RUnlock()
	if screen == nil {
		return true
	}
	ctx := ds.requestCtx(r.Context(), r)
	d, judged := ds.pageDecisionFor(ctx, screen, page)
	if !judged {
		d = ds.App.PatternPolicy(ctx, screen)
	}
	if d.Kind == app.DecisionAllow {
		return true
	}
	status := http.StatusForbidden
	if d.Kind == app.DecisionBlock && d.Status >= 400 && d.Status < 600 {
		status = d.Status
	}
	i18n.HTTPError(w, r, status, i18n.StatusPhrase(status))
	return false
}

// pageDecisionFor is the screen's page policy for page, in the routing form a
// request for it is dispatched under; judged is false when page is empty or
// names another screen.
func (ds *UIHost) pageDecisionFor(ctx context.Context, screen *app.Screen, page string) (d app.Decision, judged bool) {
	if page == "" {
		return app.Decision{}, false
	}
	// A query or a fragment is no part of the path a page names.
	if i := strings.IndexAny(page, "?#"); i >= 0 {
		page = page[:i]
	}
	path := routingPath(page)
	m, ok := ds.App.Router.MatchFor(path)
	if !ok || m.ScreenID() != screen.Path {
		return app.Decision{}, false
	}
	d, _, err := ds.App.PagePolicy(app.WithMatch(ctx, m), path)
	if err != nil {
		d = actionPolicyFailure(err)
	}
	return d, true
}

func actionPolicyFailure(err error) app.Decision {
	d := app.Decision{Kind: app.DecisionBlock, Status: http.StatusForbidden}
	if errors.Is(err, app.ErrNotFound) {
		d.Status = http.StatusNotFound
	}
	return d
}

// runServerAction runs the action's handler, when it has one, and answers
// the acknowledgement.
func runServerAction(w http.ResponseWriter, r *http.Request, actionName string, params map[string]string, def component.ActionDef) {
	message := reasonActionAcknowledged
	if def.Handler != nil {
		def.Handler(component.NewComponentContextFor(r.Context(), actionName, "", params))
		message = reasonActionProcessed
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "action": actionName, "message": message.Text(r.Context())})
}

func (ds *UIHost) handleWidgetJS(w http.ResponseWriter, r *http.Request) {
	if !ds.requireSessionOrEmbedGrant(w, r) {
		return
	}
	widgetID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/widget/"), ".js")
	ds.mu.RLock()
	js, ok := ds.actionJS[widgetID]
	hash := ds.actionHash[widgetID]
	ds.mu.RUnlock()
	if !ok {
		i18n.HTTPError(w, r, http.StatusNotFound, reasonWidgetNotFound, map[string]any{"id": widgetID})
		return
	}
	serveVersionedText(w, r, "application/javascript; charset=utf-8", js, hash, true)
}

func actionsToJS(componentID string, reg *component.ActionRegistry) string {
	if !reg.HasActions() {
		return ""
	}
	sb := borrowBuilder()
	defer returnBuilder(sb)
	fmt.Fprintf(sb, "// Component: %s\n(() => {\n  const id = %q;\n  const G = window.__gofastr;\n  const handlers = {\n", componentID, componentID)
	serverPrefix := fmt.Sprintf("G._serverActionFor(%q, ", componentID)
	for i, action := range reg.All() {
		if i > 0 {
			sb.WriteString(",\n")
		}
		body := strings.TrimSpace(action.ClientJS)
		if body == "" {
			body = fmt.Sprintf("// no client handler for %q", action.Event)
		}
		body = strings.ReplaceAll(body, "G.serverAction(", serverPrefix)
		fmt.Fprintf(sb, "    %q: (params) => {\n      %s\n    }", action.Event, body)
	}
	sb.WriteString("\n  };\n  G.register(id, handlers);\n})();\n")
	return sb.String()
}
