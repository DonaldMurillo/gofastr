package world

import (
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/node"
)

type (
	// Node is a single element in a Page tree.
	Node = node.Node
	// Action is a declarative effect.
	Action = node.Action
)

// Known Action kinds, re-exported from core-ui/node.
const (
	ActionNoop        = node.ActionNoop
	ActionSetField    = node.ActionSetField
	ActionValidate    = node.ActionValidate
	ActionAudit       = node.ActionAudit
	ActionRespondJSON = node.ActionRespondJSON
	ActionEmitEvent   = node.ActionEmitEvent
)

// Node-tree helpers, re-exported from core-ui/node.
var (
	AssignNodeIDs = node.AssignNodeIDs
	NewElementID  = node.NewElementID
	FindNodeByID  = node.FindNodeByID
)

// SchemaVersion identifies the on-disk World IR version.
const SchemaVersion = 1

// World is the canonical, JSON-clean representation of a Kiln application.
type World struct {
	SchemaVersion   int                `json:"schema_version"`
	App             AppConfig          `json:"app"`
	Entities        map[string]*Entity `json:"entities,omitempty"`
	Pages           map[string]*Page   `json:"pages,omitempty"`
	Nav             []NavItem          `json:"nav,omitempty"`
	Hooks           []*Hook            `json:"hooks,omitempty"`
	Routes          []*Route           `json:"routes,omitempty"`
	Endpoints       []*EndpointStub    `json:"endpoints,omitempty"`
	Seeds           []*Seed            `json:"seeds,omitempty"`
	Middleware      []*Middleware      `json:"middleware,omitempty"`
	MiddlewareStubs []NamedStub        `json:"middleware_stubs,omitempty"`
	Plugins         []NamedStub        `json:"plugins,omitempty"`
	Helpers         []NamedStub        `json:"helpers,omitempty"`
}

// New returns an empty World at the current SchemaVersion.
func New() *World {
	return &World{
		SchemaVersion: SchemaVersion,
		App:           AppConfig{APIPrefix: "api", Auth: AuthConfig{DevMode: true}},
		Entities:      map[string]*Entity{},
		Pages:         map[string]*Page{},
	}
}

// AppConfig mirrors framework.AppConfig in JSON-only form plus theme overrides.
type AppConfig struct {
	Name           string      `json:"name,omitempty"`
	Module         string      `json:"module,omitempty"`
	JSONCase       string      `json:"json_case,omitempty"`
	DebugEndpoints bool        `json:"debug_endpoints,omitempty"`
	DBDriver       string      `json:"db_driver,omitempty"`
	DBURL          string      `json:"db_url,omitempty"`
	StaticDir      string      `json:"static_dir,omitempty"`
	OutputDir      string      `json:"output_dir,omitempty"`
	APIPrefix      string      `json:"api_prefix,omitempty"`
	LLMMD          bool        `json:"llm_md,omitempty"`
	Auth           AuthConfig  `json:"auth"`
	Admin          AdminConfig `json:"admin"`
	PWA            PWAConfig   `json:"pwa"`

	Theme     map[string]string `json:"theme,omitempty"`
	ThemeDark map[string]string `json:"theme_dark,omitempty"`
}

// SafeThemeValue reports whether v is safe to emit as a CSS custom-property value.
func SafeThemeValue(v string) bool {
	if v == "" || len(v) > 128 {
		return false
	}
	for _, r := range v {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case strings.ContainsRune(" #%.,-+()/'\"_", r):
		default:
			return false
		}
	}
	lower := strings.ToLower(v)
	for _, bad := range []string{"url(", "image(", "expression(", "/*", "*/", "//"} {
		if strings.Contains(lower, bad) {
			return false
		}
	}
	return true
}

// AuthConfig mirrors the gofastr.yml auth section.
type AuthConfig struct {
	Enabled   bool   `json:"enabled,omitempty"`
	DevMode   bool   `json:"dev_mode,omitempty"`
	BasePath  string `json:"base_path,omitempty"`
	JWTSecret string `json:"jwt_secret,omitempty"`
}

type AdminConfig struct {
	Enabled      bool   `json:"enabled,omitempty"`
	Path         string `json:"path,omitempty"`
	Role         string `json:"role,omitempty"`
	LoginPath    string `json:"login_path,omitempty"`
	SeedEmail    string `json:"seed_email,omitempty"`
	SeedPassword string `json:"seed_password,omitempty"`
}

type PWAConfig struct {
	Enabled         bool   `json:"enabled,omitempty"`
	Name            string `json:"name,omitempty"`
	ShortName       string `json:"short_name,omitempty"`
	Description     string `json:"description,omitempty"`
	StartURL        string `json:"start_url,omitempty"`
	Scope           string `json:"scope,omitempty"`
	Display         string `json:"display,omitempty"`
	ThemeColor      string `json:"theme_color,omitempty"`
	BackgroundColor string `json:"background_color,omitempty"`
}

// Entity is the JSON-clean entity declaration.
type Entity struct {
	Name           string             `json:"name"`
	Table          string             `json:"table,omitempty"`
	Fields         []Field            `json:"fields"`
	Relations      []Relation         `json:"relations,omitempty"`
	Endpoints      []EntityEndpoint   `json:"endpoints,omitempty"`
	SoftDelete     bool               `json:"soft_delete,omitempty"`
	MultiTenant    bool               `json:"multi_tenant,omitempty"`
	OwnerField     string             `json:"owner_field,omitempty"`
	CrossOwnerRead string             `json:"cross_owner_read,omitempty"`
	SearchFields   []string           `json:"search_fields,omitempty"`
	Access         *AccessDeclaration `json:"access,omitempty"`
	Timestamps     *bool              `json:"timestamps,omitempty"`
	CRUD           *bool              `json:"crud,omitempty"`
	MCP            bool               `json:"mcp,omitempty"`
	CursorField    string             `json:"cursor_field,omitempty"`
	CursorFields   []string           `json:"cursor_fields,omitempty"`
	Indices        []Index            `json:"indices,omitempty"`
	Properties     map[string]any     `json:"properties,omitempty"`
}

type AccessDeclaration struct {
	Read   string `json:"read,omitempty"`
	Create string `json:"create,omitempty"`
	Update string `json:"update,omitempty"`
	Delete string `json:"delete,omitempty"`
}

type Index struct {
	Name    string   `json:"name,omitempty"`
	Columns []string `json:"columns,omitempty"`
	Unique  bool     `json:"unique,omitempty"`
}

// Field mirrors framework.FieldDeclaration verbatim.
type Field struct {
	Name         string   `json:"name"`
	Type         string   `json:"type"`
	Required     bool     `json:"required,omitempty"`
	Unique       bool     `json:"unique,omitempty"`
	Default      any      `json:"default,omitempty"`
	AutoGenerate string   `json:"auto_generate,omitempty"`
	ReadOnly     bool     `json:"read_only,omitempty"`
	Hidden       bool     `json:"hidden,omitempty"`
	Max          *float64 `json:"max,omitempty"`
	Min          *float64 `json:"min,omitempty"`
	Pattern      string   `json:"pattern,omitempty"`
	Values       []string `json:"values,omitempty"`
	To           string   `json:"to,omitempty"`
	Many         bool     `json:"many,omitempty"`
}

// Relation matches the framework's relation shape.
type Relation struct {
	Type             string `json:"type,omitempty"`
	Name             string `json:"name"`
	Entity           string `json:"entity,omitempty"`
	ForeignKey       string `json:"foreign_key,omitempty"`
	Through          string `json:"through,omitempty"`
	LocalKey         string `json:"local_key,omitempty"`
	ForeignKeyTarget string `json:"foreign_key_target,omitempty"`
	To               string `json:"to,omitempty"`
}

// EntityEndpoint is a declarative custom HTTP endpoint attached to an entity.
type EntityEndpoint struct {
	Method      string `json:"method"`
	Path        string `json:"path"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	MCP         bool   `json:"mcp,omitempty"`
	Action      Action `json:"action"`
}

// Hook is a declarative lifecycle hook keyed to an entity at a given event.
type Hook struct {
	ID        string `json:"id"`
	Entity    string `json:"entity"`
	When      string `json:"when"`
	Condition string `json:"condition,omitempty"`
	Action    Action `json:"action"`
}

// Route is a custom HTTP route not bound to an entity.
type Route struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Action Action `json:"action"`
}

// Seed is initial data for an entity, applied after migrations.
type Seed struct {
	Entity  string                    `json:"entity"`
	Rows    []map[string]any          `json:"rows,omitempty"`
	Count   int                       `json:"count,omitempty"`
	Weights map[string]map[string]int `json:"weights,omitempty"`
}

// Middleware selects a built-in middleware by name with declarative config.
type Middleware struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Cfg         map[string]any `json:"cfg,omitempty"`
}

// EndpointStub is a scaffold-only endpoint declaration graduated by freeze.
type EndpointStub struct {
	Name        string `json:"name,omitempty"`
	Method      string `json:"method"`
	Path        string `json:"path"`
	Entity      string `json:"entity,omitempty"`
	Handler     string `json:"handler,omitempty"`
	Description string `json:"description,omitempty"`
	MCP         bool   `json:"mcp,omitempty"`
}

type NamedStub struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type NavItem struct {
	Label string    `json:"label"`
	Href  string    `json:"href"`
	Icon  string    `json:"icon,omitempty"`
	Role  string    `json:"role,omitempty"`
	Items []NavItem `json:"items,omitempty"`
}

// Page is a UI screen described as a versioned element tree.
type Page struct {
	Path        string     `json:"path"`
	Name        string     `json:"name,omitempty"`
	Title       string     `json:"title,omitempty"`
	Description string     `json:"description,omitempty"`
	Type        string     `json:"type,omitempty"`
	Version     int        `json:"version,omitempty"`
	Gen         string     `json:"gen,omitempty"`
	Layout      *Layout    `json:"layout,omitempty"`
	Access      PageAccess `json:"access"`
	Tree        Node       `json:"tree"`
}

type PageAccess struct {
	Auth bool   `json:"auth,omitempty"`
	Role string `json:"role,omitempty"`
}

// Layout names a host layout for a Page.
type Layout struct {
	Name string `json:"name,omitempty"`
}
