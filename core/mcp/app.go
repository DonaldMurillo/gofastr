package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
)

// AppResourceMimeType is the MIME type of an MCP App UI resource, which a host renders in a sandboxed iframe.
const AppResourceMimeType = "text/html;profile=mcp-app"

// AppCSP is the MCP Apps `_meta.ui.csp` object: origin allowlists the host turns into the iframe's CSP; an empty field allows no external origin.
type AppCSP struct {
	ConnectDomains  []string `json:"connectDomains,omitempty"`
	ResourceDomains []string `json:"resourceDomains,omitempty"`
	FrameDomains    []string `json:"frameDomains,omitempty"`
	BaseURIDomains  []string `json:"baseUriDomains,omitempty"`
}

func (c AppCSP) isZero() bool {
	return len(c.ConnectDomains) == 0 && len(c.ResourceDomains) == 0 &&
		len(c.FrameDomains) == 0 && len(c.BaseURIDomains) == 0
}

// AppConfig describes an MCP App: a tool and the `ui://` HTML resource it launches.
type AppConfig struct {
	Name        string         // tool name (also the resource's display name)
	Description string         // tool description
	InputSchema map[string]any // tool inputSchema
	Handler     ToolHandler    // tool handler

	ResourceURI string // e.g. "ui://myapp/studio.html"
	HTML        string // the widget's single-file HTML (inline JS/CSS)
	MimeType    string // optional; defaults to AppResourceMimeType

	CSP         AppCSP         // _meta.ui.csp origin allowlists
	Permissions map[string]any // iframe permissions descriptor

	// ToolMeta is merged into the tool's `_meta`; the ui.resourceUri linkage always wins.
	ToolMeta map[string]any

	// ResourceMeta adds UI resource metadata. CSP and Permissions must be set
	// through their dedicated fields; raw metadata cannot override them.
	ResourceMeta map[string]any

	// Annotations are the tool's behaviour hints; see WithAnnotations.
	Annotations *Annotations
}

// RegisterApp registers an App's UI resource and its linking tool, whose `_meta` gets ui.resourceUri and openai/outputTemplate; on a missing field or a duplicate it registers neither.
func (s *Server) RegisterApp(cfg AppConfig) error {
	if cfg.Name == "" {
		return fmt.Errorf("mcp: app tool name must not be empty")
	}
	if cfg.Handler == nil {
		return fmt.Errorf("mcp: app %q handler must not be nil", cfg.Name)
	}
	if cfg.ResourceURI == "" {
		return fmt.Errorf("mcp: app %q resource uri must not be empty", cfg.Name)
	}
	if cfg.HTML == "" {
		return fmt.Errorf("mcp: app %q HTML must not be empty", cfg.Name)
	}

	s.mu.RLock()
	_, toolDup := s.tools[cfg.Name]
	_, resDup := s.resources[cfg.ResourceURI]
	s.mu.RUnlock()
	if toolDup {
		return fmt.Errorf("mcp: tool %q already registered", cfg.Name)
	}
	if resDup {
		return fmt.Errorf("mcp: resource %q already registered", cfg.ResourceURI)
	}

	mime := cfg.MimeType
	if mime == "" {
		mime = AppResourceMimeType
	}

	resOpts, err := appResourceOptions(cfg)
	if err != nil {
		return err
	}
	appGate := appHandlerGate(cfg.Handler)
	if appGate != nil {
		resOpts = append(resOpts, WithResourceGate(appGate))
	}

	html := cfg.HTML
	if err := s.RegisterResource(cfg.ResourceURI, cfg.Name, mime, func(context.Context) (ResourceContents, error) {
		return ResourceContents{Text: html}, nil
	}, resOpts...); err != nil {
		return err
	}

	meta := map[string]any{}
	maps.Copy(meta, cfg.ToolMeta)
	ui := map[string]any{}
	if existing, ok := meta["ui"].(map[string]any); ok {
		maps.Copy(ui, existing)
	}
	ui["resourceUri"] = cfg.ResourceURI
	meta["ui"] = ui
	meta["openai/outputTemplate"] = cfg.ResourceURI

	opts := []ToolOption{WithToolMeta(meta)}
	if appGate != nil {
		opts = append(opts, withListingGate(appGate))
	}
	if cfg.Annotations != nil {
		opts = append(opts, WithAnnotations(*cfg.Annotations))
	}
	return s.RegisterTool(cfg.Name, cfg.Description, cfg.InputSchema, cfg.Handler, opts...)
}

func appHandlerGate(h ToolHandler) func(context.Context) error {
	_, gates := gatedParts(h)
	if len(gates) == 0 {
		return nil
	}
	if len(gates) == 1 {
		return gates[0]
	}
	return func(ctx context.Context) error {
		for _, gate := range gates {
			if err := gate(ctx); err != nil {
				return err
			}
		}
		return nil
	}
}

// appResourceOptions keeps the sandbox policy in its dedicated configuration.
func appResourceOptions(cfg AppConfig) ([]ResourceOption, error) {
	meta, err := copyResourceMeta(cfg.ResourceMeta)
	if err != nil {
		return nil, err
	}
	ui := map[string]any{}
	if raw, exists := meta["ui"]; exists {
		existing, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("mcp: resource ui metadata must be an object")
		}
		maps.Copy(ui, existing)
		if _, exists := ui["csp"]; exists {
			return nil, fmt.Errorf("mcp: set CSP through AppConfig.CSP")
		}
		if _, exists := ui["permissions"]; exists {
			return nil, fmt.Errorf("mcp: set permissions through AppConfig.Permissions")
		}
	}
	if !cfg.CSP.isZero() {
		ui["csp"] = cfg.CSP
	}
	if cfg.Permissions != nil {
		ui["permissions"] = cfg.Permissions
	}
	if len(ui) != 0 {
		meta["ui"] = ui
	}
	if len(meta) == 0 {
		return nil, nil
	}
	return []ResourceOption{WithResourceMeta(meta)}, nil
}

func copyResourceMeta(input map[string]any) (map[string]any, error) {
	meta := map[string]any{}
	if input == nil {
		return meta, nil
	}
	raw, err := json.Marshal(input)
	if err != nil {
		return nil, fmt.Errorf("mcp: invalid resource metadata: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&meta); err != nil {
		return nil, fmt.Errorf("mcp: invalid resource metadata: %w", err)
	}
	for _, key := range []string{"openai/widgetCSP", "openai/widgetDomain"} {
		if _, exists := meta[key]; exists {
			return nil, fmt.Errorf("mcp: reserved resource metadata %q", key)
		}
	}
	return meta, nil
}
