package framework

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/a2a"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/framework/access"
	fembed "github.com/DonaldMurillo/gofastr/framework/embed"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

// A2AConfig configures the Agent2Agent v1.0 task exchange mounted by WithA2A.
type A2AConfig struct {
	// Path is the JSON-RPC endpoint, default "/a2a"; NewApp panics on one
	// that does not start with "/".
	Path string
	// Skills are hand-written skills; Start fails when there is no skill at all.
	Skills []a2a.Skill
	// DisableEntitySkills turns off the skill derived for each entity with MCP tools.
	DisableEntitySkills bool
	// Store persists tasks and push configs; nil means an SQL store on the
	// app's DB, or a per-process memory store without one.
	Store a2a.Store
	// ExtendedCard serves GetExtendedAgentCard; nil answers
	// CodeExtendedAgentCardNotConfigured.
	ExtendedCard func(ctx context.Context, owner string) (map[string]any, error)
	// AllowPrivatePush admits push URLs on internal hosts. Tests and internal
	// deployments only.
	AllowPrivatePush bool
	// AllowedOrigins admits browser Origins other than the request's own host.
	AllowedOrigins []string
	// TaskTimeout caps one skill-handler run; default 5 minutes.
	TaskTimeout time.Duration
}

// WithA2A mounts the Agent2Agent v1.0 task exchange at A2AConfig.Path on the
// app router. The server is built during Start.
func WithA2A(cfg A2AConfig) AppOption {
	return func(a *App) {
		if cfg.Path != "" && !strings.HasPrefix(cfg.Path, "/") {
			panic(fmt.Sprintf("framework: WithA2A path %q must start with /", cfg.Path))
		}
		a.a2aCfg = &cfg
		a.resolveA2AStoreFn = func() (any, error) {
			return a.resolveA2AStore()
		}
		a.prepareA2AFn = func() (any, string, error) {
			srv, path, err := a.prepareA2A()
			if srv == nil {
				return nil, path, err
			}
			return srv, path, err
		}
		a.attachA2AFn = func(srv any, path string) {
			a.attachA2A(srv.(*a2a.Server), path)
		}
		a.shutdownA2AFn = func(ctx context.Context, srv any) error {
			return srv.(*a2a.Server).Shutdown(ctx)
		}
	}
}

// A2A returns the mounted exchange server, or nil without WithA2A or before
// Start mounts it.
func (a *App) A2A() *a2a.Server {
	srv, _ := a.a2a.(*a2a.Server)
	return srv
}

// A2ASkills returns the exchange's skills for the agent card, sorted by id:
// the hand-written skills and the entity skills an anonymous caller may
// list. It returns nil without WithA2A.
func (a *App) A2ASkills() []uihost.AgentSkill {
	if a.a2aCfg == nil {
		return nil
	}
	anonymous, err := a.MCP.ListToolsFor(context.Background())
	if err != nil {
		anonymous = nil
	}
	skills := a.a2aSkillsFrom(anonymous)
	out := make([]uihost.AgentSkill, 0, len(skills))
	for _, sk := range skills {
		out = append(out, uihost.AgentSkill{
			ID: sk.ID, Name: sk.Name, Description: sk.Description,
			Tags: sk.Tags, Examples: sk.Examples, InputModes: sk.InputModes, OutputModes: sk.OutputModes,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return (func(x, y uihost.AgentSkill) int { return strings.Compare(x.ID, y.ID) })(out[i], out[j]) < 0
	})
	return out
}

// resolveA2AStore returns the configured A2A store, else an SQL store on
// the app's database, else an in-memory one, building it once so the
// deploy shape check judges the store that serves.
func (a *App) resolveA2AStore() (a2a.Store, error) {
	if s, ok := a.a2aStore.(a2a.Store); ok && s != nil {
		return s, nil
	}
	var store a2a.Store
	switch {
	case a.a2aCfg.Store != nil:
		store = a.a2aCfg.Store
	case a.DB != nil:
		s, err := a2a.NewSQLStore(a.DB)
		if err != nil {
			return nil, fmt.Errorf("framework: WithA2A store: %w", err)
		}
		store = s
	default:
		store = a2a.NewMemoryStore()
	}
	a.a2aStore = store
	return store, nil
}

func (a *App) prepareA2A() (*a2a.Server, string, error) {
	cfg := *a.a2aCfg
	path := cmp.Or(cfg.Path, "/a2a")
	store, err := a.resolveA2AStore()
	if err != nil {
		return nil, "", err
	}
	srv, err := a2a.NewServer(a2a.Config{
		Skills:         a.a2aSkills(),
		Store:          store,
		Owner:          a2aOwnerPrincipal,
		Scopes:         a2aCallerScopes,
		Tenant:         requestTenantID,
		ExtendedCard:   cfg.ExtendedCard,
		Push:           a2a.PushOptions{AllowPrivate: cfg.AllowPrivatePush},
		Logger:         a.Logger(),
		TaskTimeout:    cfg.TaskTimeout,
		AllowedOrigins: cfg.AllowedOrigins,
	})
	if err != nil {
		return nil, "", fmt.Errorf("framework: WithA2A: %w", err)
	}
	return srv, path, nil
}

func (a *App) attachA2A(srv *a2a.Server, path string) {
	a.a2a, a.a2aPath = srv, path
	a.router.Post(path, refuseA2AEmbedGrant(srv))
}

func (a *App) mountA2A() error {
	srv, path, err := a.prepareA2A()
	if err != nil {
		return err
	}
	a.attachA2A(srv, path)
	return nil
}

func refuseA2AEmbedGrant(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, embedded := fembed.GrantFromContext(r.Context()); embedded {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			//gofastr:allow(rawtext) JSON-RPC protocol text for an agent, beside its numeric code
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":null,"error":{"code":-31403,"message":"embed grants cannot access the A2A exchange"}}`))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func a2aOwnerPrincipal(r *http.Request) (string, bool) {
	if _, embedded := fembed.GrantFromContext(r.Context()); embedded {
		return "", false
	}
	id, ok := owner.Get(r.Context())
	if !ok || id == nil {
		return "", false
	}
	return fmt.Sprintf("%v", id), true
}

func a2aCallerScopes(r *http.Request) ([]string, bool) {
	held, ok := access.HeldScopes(r.Context())
	if !ok {
		return nil, false
	}
	out := make([]string, len(held))
	for i, p := range held {
		out[i] = string(p)
	}
	return out, true
}

var entityActions = []string{"list", "get", "create", "update", "delete"}

type entitySkillSet struct {
	ns     string
	entity string
	tools  map[string]mcp.Tool
}

func parseEntityToolName(name string) (ns, entName, action, key string, ok bool) {
	if strings.Contains(name, ".") {
		parts := strings.Split(name, ".")
		if len(parts) == 3 && slices.Contains(entityActions, parts[2]) {
			return parts[0], parts[1], parts[2], parts[0] + "." + parts[1], true
		}
		return "", "", "", "", false
	}
	for _, act := range entityActions {
		if ent, matched := strings.CutSuffix(name, "_"+act); matched {
			return "", ent, act, ent, true
		}
	}
	return "", "", "", "", false
}

func (a *App) entitySkillSetsFrom(tools []mcp.Tool) []entitySkillSet {
	entities := a.Registry.All()
	byKey := map[string]*entitySkillSet{}
	for _, tool := range tools {
		ns, entName, action, key, ok := parseEntityToolName(tool.Name)
		if !ok {
			continue
		}
		if _, known := entities[entName]; !known {
			continue
		}
		set := byKey[key]
		if set == nil {
			set = &entitySkillSet{ns: ns, entity: entName, tools: map[string]mcp.Tool{}}
			byKey[key] = set
		}
		set.tools[action] = tool
	}
	out := make([]entitySkillSet, 0, len(byKey))
	for _, k := range slices.Sorted(maps.Keys(byKey)) {
		out = append(out, *byKey[k])
	}
	return out
}

func (a *App) a2aSkills() []a2a.Skill { return a.a2aSkillsFrom(a.MCP.ListTools()) }

func (a *App) a2aSkillsFrom(tools []mcp.Tool) []a2a.Skill {
	skills := slices.Clone(a.a2aCfg.Skills)
	if !a.a2aCfg.DisableEntitySkills {
		for _, set := range a.entitySkillSetsFrom(tools) {
			skills = append(skills, a.newEntitySkill(set))
		}
	}
	return skills
}

func (a *App) newEntitySkill(set entitySkillSet) a2a.Skill {
	entityKey := set.entity
	if set.ns != "" {
		entityKey = set.ns + "." + set.entity
	}
	id := "entity." + entityKey
	example, err := json.Marshal(map[string]any{"skill": id, "operation": "list", "arguments": map[string]any{}})
	if err != nil {
		example = []byte(`{"skill":"` + id + `","operation":"list","arguments":{}}`)
	}
	return a2a.Skill{
		ID:          id,
		Name:        capitalize(set.entity) + " records",
		Description: entitySkillDescription(set),
		Tags:        []string{"entity", entityKey},
		Examples:    []string{string(example)},
		InputModes:  []string{"application/json"},
		OutputModes: []string{"application/json"},
		Handler:     a.entitySkillHandler(set),
	}
}

func entitySkillDescription(set entitySkillSet) string {
	var b strings.Builder
	fmt.Fprintf(&b, "CRUD on %s records through the app's MCP tools. Send one data part carrying skill, operation, and arguments:", set.entity)
	for _, action := range entityActions {
		tool, ok := set.tools[action]
		if !ok {
			continue
		}
		props, _ := tool.InputSchema["properties"].(map[string]any)
		fmt.Fprintf(&b, "\n%s(%s)", action, strings.Join(slices.Sorted(maps.Keys(props)), ", "))
	}
	return b.String()
}

func capitalize(s string) string {
	if len(s) > 0 && s[0] >= 'a' && s[0] <= 'z' {
		return string(s[0]-'a'+'A') + s[1:]
	}
	return s
}

func visibleEntityOps(set entitySkillSet, visible []mcp.Tool) string {
	allowed := make(map[string]bool, len(visible))
	for _, t := range visible {
		allowed[t.Name] = true
	}
	var acts []string
	for _, action := range entityActions {
		if tool, ok := set.tools[action]; ok && allowed[tool.Name] {
			acts = append(acts, action)
		}
	}
	return strings.Join(acts, ", ")
}

func rejectEntityOp(t a2a.TaskContext, msg, ops string) error {
	if ops != "" {
		msg += "; operations: " + ops
	}
	return t.Reject(a2a.TextPart(msg))
}

func (a *App) entitySkillHandler(set entitySkillSet) a2a.Handler {
	return func(ctx context.Context, t a2a.TaskContext) error {
		reqCtx := mcp.WithRequest(ctx, t.Request())
		visible, err := a.MCP.ListToolsFor(reqCtx)
		if err != nil {
			return t.Fail(a2a.TextPart(err.Error()))
		}
		ops := visibleEntityOps(set, visible)
		operation, args, ierr := entityInvocation(t.Message())
		if ierr != nil {
			return rejectEntityOp(t, ierr.Error(), ops)
		}
		tool, ok := set.tools[operation]
		if !ok {
			return rejectEntityOp(t, fmt.Sprintf("unknown operation %q", operation), ops)
		}
		if err := t.Working(); err != nil {
			return err
		}
		result, err := a.MCP.CallToolFor(reqCtx, tool.Name, args)
		if err != nil {
			var ae *a2a.Error
			if errors.As(err, &ae) {
				return ae
			}
			return t.Fail(a2a.TextPart(err.Error()))
		}
		if err := t.Artifact(a2a.Artifact{Name: set.entity + "." + operation, Parts: []a2a.Part{a2a.DataPart(result)}}, false); err != nil {
			return err
		}
		return t.Complete()
	}
}

func parseEntityInvocationPart(part a2a.Part) (op string, args map[string]any, matched bool, err error) {
	if part.Data == nil {
		return "", nil, false, nil
	}
	obj, ok := (*part.Data).(map[string]any)
	if !ok {
		return "", nil, false, nil
	}
	raw, present := obj["operation"]
	if !present {
		return "", nil, false, nil
	}
	op, isStr := raw.(string)
	if !isStr {
		return "", nil, true, fmt.Errorf(`data part "operation" must be a string, got %T`, raw)
	}
	if op == "" {
		return "", nil, false, nil
	}
	args = map[string]any{}
	if rawArgs, has := obj["arguments"]; has && rawArgs != nil {
		m, ok := rawArgs.(map[string]any)
		if !ok {
			return "", nil, true, errors.New(`data part "arguments" must be an object`)
		}
		args = m
	}
	return op, args, true, nil
}

func entityInvocation(msg *a2a.Message) (string, map[string]any, error) {
	if msg != nil {
		for _, part := range msg.Parts {
			if op, args, matched, err := parseEntityInvocationPart(part); matched {
				return op, args, err
			}
		}
	}
	return "", nil, errors.New(`message must carry a data part with "operation" and "arguments"`)
}
