// Package webmcp exposes an app's server-declared tools to in-browser AI
// agents through the experimental WebMCP proposal (document.modelContext).
package webmcp

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/core/router"
	corestatic "github.com/DonaldMurillo/gofastr/core/static"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/samepath"
)

const (
	// ScriptRoute serves the bridge script with the tool manifest baked in.
	ScriptRoute = "/__gofastr/webmcp.js"
	// ManifestRoute serves the frozen tool manifest as JSON.
	ManifestRoute = "/__gofastr/webmcp/tools.json"

	defaultInputSchema  = `{"type":"object","properties":{}}`
	toolsPlaceholder    = "__GOFASTR_WEBMCP_TOOLS__"
	debugPlaceholder    = "__GOFASTR_WEBMCP_DEBUG__"
	polyfillPlaceholder = "__GOFASTR_WEBMCP_POLYFILL__"
	jsType              = "application/javascript; charset=utf-8"
	jsonType            = "application/json; charset=utf-8"
	privateCache        = "private, no-store"
)

//go:embed bridge.js
var bridgeJS string

//go:embed vendor/polyfill.js
var polyfillJS string

var toolNameRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

// Tool declares one WebMCP tool and the same-origin endpoint its execute() calls.
type Tool struct {
	Name string `json:"name"`
	// Group names the Host.Group the tool belongs to; it is metadata only.
	Group string `json:"group,omitempty"`
	Title string `json:"title,omitempty"`
	// Description tells the agent what the tool does; it is required.
	Description string `json:"description"`
	// InputSchema is a JSON Schema object; it defaults to an empty object schema.
	InputSchema  json.RawMessage `json:"inputSchema"`
	Examples     []Example       `json:"examples,omitempty"`
	OutputSchema json.RawMessage `json:"outputSchema,omitempty"`
	// Method is GET, POST, PUT, PATCH or DELETE; it defaults to POST.
	Method string `json:"method"`
	// Path is the endpoint's same-origin absolute path; a query is allowed.
	Path                 string `json:"path"`
	ReadOnlyHint         bool   `json:"readOnlyHint,omitempty"`
	UntrustedContentHint bool   `json:"untrustedContentHint,omitempty"`
	ConsequentialHint    bool   `json:"consequentialHint,omitempty"`
	Debugging            bool   `json:"debugging,omitempty"`
}

// ScriptRegistrar puts the bridge script on every full-page render; *uihost.UIHost satisfies it.
type ScriptRegistrar interface {
	RegisterExternalScript(src string) error
}

type documentScriptRegistrar interface {
	RegisterDocumentScript(src string, scope func(path string) bool) error
}

// Host collects tool declarations and serves the bridge script and manifest once mounted.
type Host struct {
	mu           sync.Mutex
	tools        []Tool
	names        map[string]bool
	mounted      bool
	observer     func(ToolEvent)
	instructions string
	groups       []*groupMeta
}

// New returns an empty Host configured by opts.
func New(opts ...HostOption) *Host {
	h := &Host{names: make(map[string]bool)}
	for _, opt := range opts {
		if opt != nil {
			opt(h)
		}
	}
	return h
}

// Register adds a tool declaration; after Mount it always refuses.
func (h *Host) Register(t Tool) error {
	declared := t
	t, class, err := validateTool(t)
	if err == nil {
		h.mu.Lock()
		if class, err = h.admitLocked("Register", t); err == nil {
			h.names[t.Name], h.tools = true, append(h.tools, t)
		}
		h.mu.Unlock()
	}
	if err != nil {
		h.emitRegister(declared, class)
	}
	return err
}

func (h *Host) admitLocked(verb string, t Tool) (string, error) {
	switch {
	case h.mounted:
		return "after_mount", fmt.Errorf("webmcp: %s(%q) refused: Mount already froze the tool set; register every tool before Mount", verb, t.Name)
	case h.names[t.Name]:
		return "duplicate_name", fmt.Errorf("webmcp: %s: duplicate tool name %q (the browser refuses duplicate registrations)", verb, t.Name)
	case h.instructions != "" && t.Name == InstructionsToolName:
		return "reserved_name", fmt.Errorf("webmcp: %s(%q) refused: WithInstructions reserves that name for the generated orientation tool; use a different name or drop WithInstructions", verb, t.Name)
	case t.Group != "" && !h.groupDeclaredLocked(t.Group):
		return "undeclared_group", fmt.Errorf("webmcp: %s(%q): references group %q, which was never declared with Host.Group; declare the group first", verb, t.Name, t.Group)
	}
	return "", nil
}

func isJSONObject(raw json.RawMessage) bool {
	return json.Valid(raw) && strings.HasPrefix(strings.TrimSpace(string(raw)), "{")
}

func validateTool(t Tool) (Tool, string, error) {
	if !toolNameRe.MatchString(t.Name) {
		return t, "tool_name", fmt.Errorf("webmcp: Register: tool name %q must match the WebMCP grammar [A-Za-z0-9_.-]{1,128}", t.Name)
	}
	if strings.TrimSpace(t.Description) == "" {
		return t, "description", fmt.Errorf("webmcp: Register(%q): Description is required", t.Name)
	}
	switch t.Method {
	case "":
		t.Method = http.MethodPost
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return t, "method", fmt.Errorf("webmcp: Register(%q): unsupported method %q (GET, POST, PUT, PATCH, DELETE)", t.Name, t.Method)
	}
	if !samepath.Valid(t.Path) {
		return t, "path", fmt.Errorf("webmcp: Register(%q): Path %q must be a same-origin absolute path", t.Name, t.Path)
	}
	if len(t.InputSchema) == 0 {
		t.InputSchema = json.RawMessage(defaultInputSchema)
	} else {
		t.InputSchema = append(json.RawMessage(nil), t.InputSchema...)
	}
	if !isJSONObject(t.InputSchema) {
		return t, "input_schema", fmt.Errorf("webmcp: Register(%q): InputSchema must be a JSON object", t.Name)
	}
	class, err := validateMetadata(&t)
	return t, class, err
}

// Mount freezes the tool set, serves the bridge assets on rt, registers the
// script on scripts when non-nil, and returns the hash-versioned script URL.
func (h *Host) Mount(rt *router.Router, scripts ScriptRegistrar, opts ...MountOption) (string, error) {
	var cfg mountConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	tools, instructions, groups, err := h.freezeForMount(rt.Prefix())
	if err != nil {
		return "", err
	}
	scriptURL, err := mountFrozen(rt, scripts, &cfg, tools, instructions, groups)
	if err != nil {
		h.mu.Lock()
		h.mounted = false
		h.mu.Unlock()
		return "", err
	}
	return scriptURL, nil
}

func (h *Host) freezeForMount(prefix string) ([]Tool, string, []groupInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.mounted {
		return nil, "", nil, fmt.Errorf("webmcp: Mount called twice")
	}
	if len(h.tools) == 0 {
		return nil, "", nil, fmt.Errorf("webmcp: Mount refused with zero registered tools; call Register first")
	}
	if err := h.validateGroupsLocked(h.tools); err != nil {
		return nil, "", nil, err
	}
	h.mounted = true
	tools := h.tools
	if h.instructions != "" {
		tools = append(tools[:len(tools):len(tools)], orientationTool(prefix))
	}
	return tools, h.instructions, h.groupInfos(), nil
}

func mountFrozen(rt *router.Router, scripts ScriptRegistrar, cfg *mountConfig, tools []Tool, instructions string, groups []groupInfo) (string, error) {
	manifest, script, instrBody, err := buildMountAssets(cfg, tools, instructions, groups)
	if err != nil {
		return "", err
	}
	assets := []string{rt.Prefix() + ScriptRoute, rt.Prefix() + ManifestRoute}
	if instructions != "" {
		assets = append(assets, rt.Prefix()+InstructionsRoute)
	}
	if taken, ok := routeTaken(rt, http.MethodGet, assets...); ok {
		return "", fmt.Errorf("webmcp: Mount: %s is already registered on this router", taken)
	}
	scriptURL := uihost.ScriptURL(rt.Prefix()+ScriptRoute, script)
	if err := registerScriptRail(scripts, scriptURL, cfg.docScope); err != nil {
		return "", err
	}
	cc, scriptH := "no-cache", http.Handler(uihost.ScriptHandler(script))
	if cfg.requesterDependent() {
		cc, scriptH = privateCache, textAssetHandler(jsType, privateCache, script)
	}
	rt.Get(ScriptRoute, cfg.wrap(scriptH, jsType, ""))
	rt.Get(ManifestRoute, cfg.wrap(textAssetHandler(jsonType, cc, manifest), jsonType, `{"tools":[]}`))
	if len(instrBody) > 0 {
		rt.Get(InstructionsRoute, cfg.wrap(textAssetHandler(jsonType, cc, instrBody), jsonType, `{"instructions":""}`))
	}
	return scriptURL, nil
}

func marshalAsset(what string, v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("webmcp: Mount: marshal %s: %w", what, err)
	}
	return b, nil
}

func buildMountAssets(cfg *mountConfig, tools []Tool, instructions string, groups []groupInfo) (manifest, script, instrBody []byte, err error) {
	if manifest, err = marshalAsset("manifest", struct {
		Instructions string      `json:"instructions,omitempty"`
		Groups       []groupInfo `json:"groups,omitempty"`
		Tools        []Tool      `json:"tools"`
	}{instructions, groups, tools}); err != nil {
		return nil, nil, nil, err
	}
	toolsJSON, err := marshalAsset("tools", tools)
	if err != nil {
		return nil, nil, nil, err
	}
	quotedTools, err := marshalAsset("tools manifest", string(toolsJSON))
	if err != nil {
		return nil, nil, nil, err
	}
	for _, ph := range []string{toolsPlaceholder, debugPlaceholder, polyfillPlaceholder} {
		if !strings.Contains(bridgeJS, ph) {
			return nil, nil, nil, fmt.Errorf("webmcp: Mount: bridge.js missing placeholder %s", ph)
		}
	}
	polyfill := ""
	if cfg.polyfill {
		polyfill = polyfillJS
	}
	script = []byte(strings.NewReplacer(toolsPlaceholder, string(quotedTools), debugPlaceholder, strconv.FormatBool(cfg.bridgeDebug), polyfillPlaceholder, polyfill).Replace(bridgeJS))
	if instructions != "" {
		instrBody, err = marshalAsset("instructions", struct {
			Instructions string `json:"instructions"`
		}{instructions})
	}
	return manifest, script, instrBody, err
}

func registerScriptRail(scripts ScriptRegistrar, scriptURL string, docScope func(string) bool) error {
	if docScope == nil {
		if scripts != nil {
			return scripts.RegisterExternalScript(scriptURL)
		}
		return nil
	}
	if scripts == nil {
		return fmt.Errorf("webmcp: Mount: WithDocumentScope needs a *uihost.UIHost registrar, not nil")
	}
	dsr, ok := scripts.(documentScriptRegistrar)
	if !ok {
		return fmt.Errorf("webmcp: Mount: WithDocumentScope needs RegisterDocumentScript, got %T", scripts)
	}
	return dsr.RegisterDocumentScript(scriptURL, docScope)
}

func textAssetHandler(contentType, cacheControl string, body []byte) http.Handler {
	h := fnv.New64a()
	_, _ = h.Write(body)
	etag := fmt.Sprintf(`"%x-%016x"`, len(body), h.Sum64())
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hdr := w.Header()
		hdr.Set("Content-Type", contentType)
		hdr.Set("X-Content-Type-Options", "nosniff")
		hdr.Set("Cache-Control", cacheControl)
		hdr.Set("ETag", etag)
		if corestatic.IfNoneMatch(r, etag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		hdr.Set("Content-Length", strconv.Itoa(len(body)))
		if r.Method != http.MethodHead {
			_, _ = w.Write(body)
		}
	})
}
