package releasetest

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/upgrade"
	"github.com/DonaldMurillo/gofastr/internal/upgrade/scantest"
)

const emptyMainGo = "package main\n\nfunc main() {}\n"

func shippedNote(t *testing.T, version, prefix string) *upgrade.Note {
	t.Helper()
	return scantest.NoteByChange(t, scantest.Registry(t), version, prefix)
}

func noteHits(t *testing.T, n *upgrade.Note, kit map[string]string, mainGo string) []string {
	t.Helper()
	return noteFilesHits(t, n, kit, map[string]string{"main.go": mainGo})
}

func noteFilesHits(t *testing.T, n *upgrade.Note, kit, files map[string]string) []string {
	t.Helper()
	app := scantest.App(t, files, scantest.Options{Kit: kit})
	return scantest.Hits(scantest.Run(t, app, []*upgrade.Note{n}, upgrade.MarkerSinks{}), n)
}

func noteCheckedHits(t *testing.T, n *upgrade.Note, kit, files map[string]string) []string {
	t.Helper()
	app := scantest.App(t, files, scantest.Options{Kit: kit})
	res := scantest.Run(t, app, []*upgrade.Note{n}, upgrade.MarkerSinks{})
	if !res.TypeChecked {
		t.Fatalf("app did not type-check: broken=%v unexplained=%v", res.Broken, res.Unexplained)
	}
	return scantest.Hits(res, n)
}

var adminKit = map[string]string{"battery/admin/admin.go": `package admin

type Config struct {
	PathPrefix      string
	Theme           any
	FontFaceCSS     string
	EntityListLimit int
	Secret          string
	AllEntities     bool
}

type Battery struct{}

func New(cfg Config) *Battery         { return &Battery{} }
func (b *Battery) RegisterRoutes(any) {}
`}

func TestV087AdminFieldsNoteHitsRemovedFields(t *testing.T) {
	n := shippedNote(t, "v0.87.0", "battery/admin's Config.Theme")
	if got := noteHits(t, n, adminKit, `package main

import "github.com/DonaldMurillo/gofastr/battery/admin"

func main() {
	_ = admin.New(admin.Config{PathPrefix: "/admin", Theme: nil, EntityListLimit: 50})
}
`); len(got) != 2 {
		t.Fatalf("hits = %v, want Theme and EntityListLimit", got)
	}
	if got := noteHits(t, n, adminKit, `package main

import "github.com/DonaldMurillo/gofastr/battery/admin"

func main() { _ = admin.New(admin.Config{PathPrefix: "/admin", AllEntities: true}) }
`); len(got) != 0 {
		t.Fatalf("fires with no removed field: %v", got)
	}
}

func TestV087AdminRoutesNoteHitsOldPaths(t *testing.T) {
	n := shippedNote(t, "v0.87.0", "battery/admin draws entity screens")
	if !n.Review {
		t.Fatal("the routes note must be review-tier: Config.UI is a decision, not an edit")
	}
	if got := noteHits(t, n, adminKit, `package main

import "github.com/DonaldMurillo/gofastr/battery/admin"

func main() { _, _ = admin.New(admin.Config{AllEntities: true}), "/admin/e/customers" }
`); len(got) != 2 {
		t.Fatalf("hits = %v, want the admin.New call and the /admin/e/ path", got)
	}
}

func TestV087AdminHostNoteHitsOpsOnlyAdmins(t *testing.T) {
	n := shippedNote(t, "v0.87.0", "battery/admin renders every page through the app's UI host")
	if !n.Review {
		t.Fatal("the host note must be review-tier: mounting a host is a decision, not an edit")
	}
	if got := noteHits(t, n, adminKit, `package main

import "github.com/DonaldMurillo/gofastr/battery/admin"

func main() { _, _ = admin.New(admin.Config{PathPrefix: "/admin"}), "/admin/admin.css" }
`); len(got) != 2 {
		t.Fatalf("hits = %v, want the admin.New call and the stylesheet path", got)
	}
	if !strings.Contains(n.Guidance, "NewUIHostApp") {
		t.Fatalf("guidance does not name the host: %q", n.Guidance)
	}
}

func TestV087BlueprintNoteHitsRemovedKinds(t *testing.T) {
	n := scantest.Only(shippedNote(t, "v0.87.0", "the blueprint's screen-level"), "text")
	screen := func(body string) map[string]string {
		return map[string]string{"gofastr.yml": "screens:\n  - route: /notes\n    body:\n" + body}
	}
	for name, body := range map[string]string{
		"filters":       "      - kind: entity_list\n        entity: notes\n        filters:\n          - status\n",
		"entity_create": "      - kind: entity_create\n        entity: notes\n",
		"entity_edit":   "      - kind: entity_edit\n        entity: notes\n",
		"quoted kind":   "      - kind: \"entity_edit\"\n        entity: notes\n",
		"nested kind":   "      - kind: section\n        blocks:\n          - kind: entity_create\n            entity: notes\n",
	} {
		if got := noteFilesHits(t, n, nil, screen(body)); len(got) != 1 {
			t.Errorf("%s: hits = %v, want one", name, got)
		}
	}
	if got := noteFilesHits(t, n, nil, screen("      - kind: entity_list\n        entity: notes\n        create: true\n      - kind: entity_detail\n        entity: notes\n      - kind: text\n        text: entity_create is gone\n")); len(got) != 0 {
		t.Fatalf("fires on a current blueprint: %v", got)
	}
}

var labelFieldKit = map[string]string{
	"framework/i18nui/i18nui.go": `package i18nui

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/i18n"
)

func LabelForField(ctx context.Context, tr *i18n.Translator, entity, field string) string {
	return field
}

func FieldLabel(ctx context.Context, tr *i18n.Translator, entity, field, display string) string {
	if display != "" {
		return display
	}
	return field
}
`,
}

func TestV087FieldLabelNoteHitsOldHelper(t *testing.T) {
	n := scantest.Only(labelFieldNote(t, scantest.Registry(t)), "uses")
	labelSrc := func(call string) map[string]string {
		return map[string]string{"labels.go": `package app

import (
	"context"

	"github.com/DonaldMurillo/gofastr/framework/i18nui"
)

func label(ctx context.Context) string { return ` + call + ` }
`}
	}
	if got := noteCheckedHits(t, n, labelFieldKit, labelSrc(`i18nui.LabelForField(ctx, nil, "invoices", "memo")`)); len(got) != 1 || !strings.Contains(got[0], "LabelForField") {
		t.Fatalf("hits = %v, want the one LabelForField call", got)
	}
	if got := noteCheckedHits(t, n, labelFieldKit, labelSrc(`i18nui.FieldLabel(ctx, nil, "invoices", "memo", "")`)); len(got) != 0 {
		t.Fatalf("fires on the migrated FieldLabel call: %v", got)
	}
}

func labelFieldNote(t *testing.T, reg *upgrade.Registry) *upgrade.Note {
	t.Helper()
	for _, r := range reg.Releases {
		if r.Version != "v0.87.0" {
			continue
		}
		for i := range r.Notes {
			if strings.Contains(r.Notes[i].Change, "LabelForField is removed") {
				return r.Notes[i]
			}
		}
	}
	t.Fatal("v0.87.0 LabelForField note not found")
	return nil
}

func queueKit(limitArgs string) map[string]string {
	return map[string]string{"battery/queue/queue.go": `package queue

import "context"

type Job struct{ ID string }
type JobStats map[string]int

type Browsable interface {
	ListJobs(ctx context.Context, status string, ` + limitArgs + `) ([]Job, error)
	Stats(ctx context.Context) (JobStats, error)
}

type DBQueue struct{}

func (q *DBQueue) ListJobs(ctx context.Context, status string, ` + limitArgs + `) ([]Job, error) { return nil, nil }
func (q *DBQueue) Stats(ctx context.Context) (JobStats, error)                                    { return nil, nil }

type MemoryQueue struct{}

func (q *MemoryQueue) ListJobs(_ context.Context, status string, ` + limitArgs + `) ([]Job, error) { return nil, nil }
func (q *MemoryQueue) Stats(_ context.Context) (JobStats, error)                                   { return nil, nil }
`}
}

func TestV087ListJobsNoteHitsOldCalls(t *testing.T) {
	n := shippedNote(t, "v0.87.0", "queue.Browsable.ListJobs")
	src := func(extra string) map[string]string {
		return map[string]string{"jobs.go": `package app

import (
	"context"

	"github.com/DonaldMurillo/gofastr/battery/queue"
)

func failed(ctx context.Context, b queue.Browsable, d *queue.DBQueue, m *queue.MemoryQueue) int {
	x, _ := b.ListJobs(ctx, "failed", 10` + extra + `)
	y, _ := d.ListJobs(ctx, "", 10` + extra + `)
	z, _ := m.ListJobs(ctx, "failed", 10` + extra + `)
	return len(x) + len(y) + len(z)
}
`}
	}
	if got := noteCheckedHits(t, n, queueKit("limit int"), src("")); len(got) != 3 {
		t.Fatalf("hits = %v, want the three old ListJobs calls", got)
	}
	if got := noteCheckedHits(t, n, queueKit("limit, offset int"), src(", 0")); len(got) != 0 {
		t.Fatalf("fires on the migrated calls: %v", got)
	}
}

func TestV088BelowHeaderNoteHitsField(t *testing.T) {
	n := shippedNote(t, "v0.88.0", "ui.ContentRowConfig.BelowHeader is removed")
	kit := map[string]string{"framework/ui/ui.go": `package ui

type HTML string
type ContentRowConfig struct {
	Sticky      bool
	BelowHeader bool
}
type StackConfig struct {
	Screen       bool
	StickyHeader bool
}

func ContentRow(cfg ContentRowConfig, main ...HTML) HTML { return "" }
func Stack(cfg StackConfig, children ...HTML) HTML       { return "" }
`}
	if got := noteHits(t, n, kit, `package main

import "github.com/DonaldMurillo/gofastr/framework/ui"

func main() { _ = ui.ContentRow(ui.ContentRowConfig{Sticky: true, BelowHeader: true}) }
`); len(got) != 1 {
		t.Fatalf("hits = %v, want the BelowHeader key", got)
	}
	if got := noteHits(t, n, kit, `package main

import "github.com/DonaldMurillo/gofastr/framework/ui"

func main() {
	_ = ui.Stack(ui.StackConfig{Screen: true, StickyHeader: true},
		ui.ContentRow(ui.ContentRowConfig{Sticky: true}))
}
`); len(got) != 0 {
		t.Fatalf("fires on the StickyHeader frame: %v", got)
	}
}

func TestV088ConfigNoteHitsLoaders(t *testing.T) {
	n := shippedNote(t, "v0.88.0", "core/config.Load enforces validate: tags")
	kit := map[string]string{"core/config/config.go": `package config

type Source interface{ Get(string) (string, bool) }
type MapSource map[string]string

func (m MapSource) Get(k string) (string, bool) { v, ok := m[k]; return v, ok }
func Load(cfg any, sources ...Source) error     { return nil }
func LoadWith(cfg any, sources ...Source) error { return nil }
func MustLoad(cfg any, sources ...Source)       {}
`}
	if got := noteHits(t, n, kit, `package main

import "github.com/DonaldMurillo/gofastr/core/config"

type Cfg struct{ Port int }

func main() {
	var c Cfg
	_ = config.Load(&c)
	_ = config.LoadWith(&c)
	config.MustLoad(&c)
}
`); len(got) != 3 {
		t.Fatalf("hits = %v, want the Load, LoadWith and MustLoad calls", got)
	}
	if got := noteHits(t, n, kit, `package main

import "github.com/DonaldMurillo/gofastr/core/config"

func main() { var _ config.MapSource }
`); len(got) != 0 {
		t.Fatalf("fires with no loader call: %v", got)
	}
}

func TestV088GalleryCSSNoteHitsRemovedFuncs(t *testing.T) {
	n := shippedNote(t, "v0.88.0", "gallery.ContributeCSS and gallery.BaseCSS are removed")
	kit := map[string]string{"framework/gallery/css.go": `package gallery

type StyleSheet struct{}
type Theme struct{}

func ContributeCSS(ss *StyleSheet) {}
func BaseCSS(t Theme) string       { return "" }
`}
	if got := noteHits(t, n, kit, `package main

import "github.com/DonaldMurillo/gofastr/framework/gallery"

func main() {
	gallery.ContributeCSS(nil)
	_ = gallery.BaseCSS(gallery.Theme{}) + "x"
}
`); len(got) != 2 {
		t.Fatalf("hits = %v, want the ContributeCSS and BaseCSS calls", got)
	}
	if got := noteHits(t, n, kit, `package main

import "github.com/DonaldMurillo/gofastr/framework/gallery"

func main() { var _ gallery.Theme }
`); len(got) != 0 {
		t.Fatalf("fires with no removed call: %v", got)
	}
}

func TestV092SettingsNoteHitsRetiredFiles(t *testing.T) {
	n := scantest.Note(t, scantest.Registry(t), "v0.92.0", 1)
	for _, old := range []map[string]string{
		{"gofastr.codegen.yml": "codegen:\n  output: gen\n"},
		{"gofastr.contracts.yaml": "rules:\n  GOFASTR1003: off\n"},
		{"gofastr.isolation.yml": "isolation:\n  enabled: false\n"},
		{"gofastr.yml": "app:\n  name: demo\nisolation:\n  enabled: true\n"},
	} {
		old["main.go"] = emptyMainGo
		if got := noteFilesHits(t, n, nil, old); len(got) == 0 {
			t.Errorf("%v: no hit", old)
		}
	}
	if got := noteFilesHits(t, n, nil, map[string]string{
		"main.go":              emptyMainGo,
		"gofastr.settings.yml": "isolation:\n  enabled: true\n",
		"gofastr.yml":          "app:\n  name: demo\n  isolation_note: \"codegen: x\"\n",
	}); len(got) != 0 {
		t.Fatalf("fires on a migrated app: %v", got)
	}
}

func TestV093SettingsListsNote(t *testing.T) {
	n := scantest.Note(t, scantest.Registry(t), "v0.93.0", 2)
	const head = "codegen:\n  generators:\n    - name: sdk\n      config:\n"
	for _, body := range []string{
		"        only: posts,comments\n",
		"        exclude: \"audit_logs\"\n",
		"        targets: go\n",
		"    - name: cli\n      config:\n        verbs: list,get\n",
	} {
		if got := noteFilesHits(t, n, nil, map[string]string{"main.go": emptyMainGo, "gofastr.settings.yml": head + body}); len(got) == 0 {
			t.Errorf("%q: no hit", body)
		}
	}
	for _, body := range []string{
		"        only: [posts, comments]\n",
		"        exclude:\n          - audit_logs\n",
		"        targets: [go]  # only: posts\n",
	} {
		if got := noteFilesHits(t, n, nil, map[string]string{"main.go": emptyMainGo, "gofastr.settings.yml": head + body}); len(got) != 0 {
			t.Errorf("%q: fires on a list: %v", body, got)
		}
	}
}

func TestV094MovedEntityKeysNote(t *testing.T) {
	n := scantest.Note(t, scantest.Registry(t), "v0.94.0", 7)
	if got := noteFilesHits(t, n, nil, map[string]string{"main.go": emptyMainGo, "locales/es.json": `{"ui": {"entity": {"bulkOverCap": "Selecciona como máximo {cap}"}}}`}); len(got) == 0 {
		t.Error("ui.entity.bulkOverCap: no hit")
	}
	if got := noteFilesHits(t, n, nil, map[string]string{"main.go": emptyMainGo, "locales/es.json": `{"entityui": {"bulk_over_cap": "Selecciona como máximo {{cap}}"}}`}); len(got) != 0 {
		t.Errorf("entityui spelling fires: %v", got)
	}
}

func TestV094PlaceholderSpellingNote(t *testing.T) {
	n := scantest.Note(t, scantest.Registry(t), "v0.94.0", 13)
	for _, body := range []string{
		`{"ui": {"selection": {"count": "{n} seleccionados"}}}`,
		`{"ui": {"tag": {"remove": "Quitar %s"}}}`,
		`{"ui": {"carousel": {"slide": "Diapositiva {n} de {total}"}}}`,
	} {
		if got := noteFilesHits(t, n, nil, map[string]string{"main.go": emptyMainGo, "locales/es.json": body}); len(got) == 0 {
			t.Errorf("%s: no hit", body)
		}
	}
	if got := noteFilesHits(t, n, nil, map[string]string{"main.go": emptyMainGo, "locales/es.json": `{"ui": {"selection": {"count": "{{n}} seleccionados"}, "carousel": {"slide": "Diapositiva {{n}} de {{total}}"}}}`}); len(got) != 0 {
		t.Errorf("{{name}} spelling fires: %v", got)
	}
}

func TestV096RetentionTrimmerTierNote(t *testing.T) {
	n := shippedNote(t, "v0.96.0", "BREAKING for custom A2A stores - a2a.RetentionTrimmer.TrimTerminalTasks takes a tier")
	kit := map[string]string{"core/a2a/a2a.go": `package a2a

import "context"

type RetentionTrimmer interface {
	TrimTerminalTasks(ctx context.Context, owner string, keep int) error
	TrimPushConfigs(ctx context.Context, owner, taskID string, keep int) error
}
`}
	if got := noteHits(t, n, kit, `package main

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/a2a"
)

type myStore struct{}

func (myStore) TrimTerminalTasks(_ context.Context, owner string, keep int) error { return nil }
func (myStore) TrimPushConfigs(context.Context, string, string, int) error        { return nil }

var _ a2a.RetentionTrimmer = myStore{}

func main() {}
`); len(got) == 0 {
		t.Error("an old-shape TrimTerminalTasks on a RetentionTrimmer store was not found")
	}
	if got := noteHits(t, n, kit, `package main

import (
	"context"

	_ "github.com/DonaldMurillo/gofastr/core/a2a"
)

type cache struct{}

func (cache) TrimTerminalTasks(context.Context, string, int) error { return nil }

func main() {}
`); len(got) != 0 {
		t.Errorf("fires on a type that is no RetentionTrimmer: %v", got)
	}
}

func TestV097MailBudgetNoteHitsRemovedFields(t *testing.T) {
	n := shippedNote(t, "v0.97.0", "BREAKING - the AddressRateLimit fields")
	kit := map[string]string{"battery/auth/auth.go": `package auth

import "time"

type RateLimiterConfig struct {
	MaxAttempts int
	Window      time.Duration
}
type MagicLinkConfig struct {
	BaseURL          string
	AddressRateLimit *RateLimiterConfig
}
type PasswordResetConfig struct {
	BaseURL          string
	AddressRateLimit *RateLimiterConfig
}
type MagicLinkPlugin struct{}
type PasswordResetPlugin struct{}

func NewMagicLinkPlugin(MagicLinkConfig) *MagicLinkPlugin             { return nil }
func NewPasswordResetPlugin(PasswordResetConfig) *PasswordResetPlugin { return nil }
`}
	if got := noteHits(t, n, kit, `package main

import (
	"time"

	"github.com/DonaldMurillo/gofastr/battery/auth"
)

func main() {
	lim := &auth.RateLimiterConfig{MaxAttempts: 100, Window: time.Minute}
	_ = auth.NewMagicLinkPlugin(auth.MagicLinkConfig{BaseURL: "/", AddressRateLimit: lim})
	_ = auth.NewPasswordResetPlugin(auth.PasswordResetConfig{BaseURL: "/", AddressRateLimit: lim})
}
`); len(got) != 2 {
		t.Fatalf("hits = %v, want both AddressRateLimit keys", got)
	}
	if got := noteHits(t, n, kit, `package main

import "github.com/DonaldMurillo/gofastr/battery/auth"

func main() {
	_ = auth.NewMagicLinkPlugin(auth.MagicLinkConfig{BaseURL: "/"})
	_ = auth.NewPasswordResetPlugin(auth.PasswordResetConfig{BaseURL: "/"})
}
`); len(got) != 0 {
		t.Fatalf("fires on an app that never set AddressRateLimit: %v", got)
	}
}

func TestV097MCPGateNoteHitsGates(t *testing.T) {
	n := shippedNote(t, "v0.97.0", "BREAKING - an MCP item gate's refusal")
	if !n.Review {
		t.Fatal("the gate options survive the release: the note must be hits: review")
	}
	kit := map[string]string{"core/mcp/mcp.go": `package mcp

import "context"

type ToolOption func()
type ResourceOption func()
type PromptOption func()
type ToolHandler func(ctx context.Context, params map[string]any) (any, error)

func WithToolGate(gate func(ctx context.Context) error) ToolOption          { return nil }
func WithResourceGate(gate func(ctx context.Context) error) ResourceOption  { return nil }
func WithPromptGate(gate func(ctx context.Context) error) PromptOption      { return nil }
func Gated(gate func(ctx context.Context) error, h ToolHandler) ToolHandler { return h }
`}
	if got := noteHits(t, n, kit, `package main

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core/mcp"
)

func gate(context.Context) error { return nil }

func main() {
	_ = mcp.WithToolGate(gate)
	_ = mcp.WithResourceGate(gate)
	_ = mcp.WithPromptGate(gate)
	_ = mcp.Gated(gate, nil)
}
`); len(got) != 4 {
		t.Fatalf("hits = %v, want the four gates", got)
	}
}

func TestV097WellKnownNoteHitsNewApp(t *testing.T) {
	n := shippedNote(t, "v0.97.0", "BREAKING - X-Forwarded-Proto no longer changes")
	kit := map[string]string{"framework/app.go": `package framework

type AppConfig struct{ Name string }
type App struct{}

func NewApp(AppConfig) *App { return nil }
`}
	if got := noteHits(t, n, kit, `package main

import "github.com/DonaldMurillo/gofastr/framework"

func main() { _ = framework.NewApp(framework.AppConfig{Name: "x"}) }
`); len(got) != 1 {
		t.Fatalf("hits = %v, want the NewApp call", got)
	}
}

func TestV097SchemaHashNoteHitsOldShape(t *testing.T) {
	n := shippedNote(t, "v0.97.0", "BREAKING - sdk.SchemaHash takes the JSON case")
	oldKit := map[string]string{"framework/sdk/sdk.go": `package sdk

type NamedConfig struct{ Name string }

func SchemaHash(named []NamedConfig) string { return "" }
`}
	if got := noteHits(t, n, oldKit, `package main

import "github.com/DonaldMurillo/gofastr/framework/sdk"

func main() { _ = sdk.SchemaHash(nil) }
`); len(got) != 1 {
		t.Fatalf("hits = %v, want the old-shape SchemaHash call", got)
	}
	newKit := map[string]string{"framework/sdk/sdk.go": `package sdk

type NamedConfig struct{ Name string }

func SchemaHash(named []NamedConfig, jsonCase string) string { return "" }
`}
	if got := noteHits(t, n, newKit, `package main

import "github.com/DonaldMurillo/gofastr/framework/sdk"

func main() { _ = sdk.SchemaHash(nil, "camelCase") }
`); len(got) != 0 {
		t.Fatalf("fires on a ported call: %v", got)
	}
}

func TestV096ScreenLLMMDNoteSilentOncePorted(t *testing.T) {
	n := shippedNote(t, "v0.96.0", "BREAKING - app.ScreenLLMMD and app.ScreenLLMMDWithMeta take a context.Context first")
	if n.Review {
		t.Fatal("the note must be hits: edit")
	}
	oldKit := map[string]string{"core-ui/app/app.go": `package app

type Screen struct{}

func ScreenLLMMD(screen *Screen) string                            { return "" }
func ScreenLLMMDWithMeta(screen *Screen, metaPrefix string) string { return "" }
`}
	if got := noteHits(t, n, oldKit, `package main

import "github.com/DonaldMurillo/gofastr/core-ui/app"

func main() {
	_ = app.ScreenLLMMD(&app.Screen{})
	_ = app.ScreenLLMMDWithMeta(&app.Screen{}, "x")
}
`); len(got) != 2 {
		t.Fatalf("hits = %v, want both old calls", got)
	}
	newKit := map[string]string{"core-ui/app/app.go": `package app

import "context"

type Screen struct{}

func ScreenLLMMD(ctx context.Context, screen *Screen) string                            { return "" }
func ScreenLLMMDWithMeta(ctx context.Context, screen *Screen, metaPrefix string) string { return "" }
`}
	if got := noteHits(t, n, newKit, `package main

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
)

func main() {
	ctx := context.Background()
	_ = app.ScreenLLMMD(ctx, &app.Screen{})
	_ = app.ScreenLLMMDWithMeta(ctx, &app.Screen{}, "x")
}
`); len(got) != 0 {
		t.Fatalf("the ported calls are reported as edits: %v", got)
	}
}

func TestV087RailWidthNoteHitsLengthsOnly(t *testing.T) {
	n := shippedNote(t, "v0.87.0", "ui.WorkbenchConfig.RailWidth is a ui.WorkbenchRailWidth")
	oldKit := map[string]string{"framework/ui/ui.go": `package ui

type WorkbenchConfig struct{ RailWidth string }
`}
	newKit := map[string]string{"framework/ui/ui.go": `package ui

type WorkbenchRailWidth string

const (
	WorkbenchRailDefault WorkbenchRailWidth = ""
	WorkbenchRailNarrow  WorkbenchRailWidth = "narrow"
	WorkbenchRailWide    WorkbenchRailWidth = "wide"
)

type WorkbenchConfig struct{ RailWidth WorkbenchRailWidth }
`}
	const lengths = `package main

import "github.com/DonaldMurillo/gofastr/framework/ui"

func main() {
	_ = ui.WorkbenchConfig{RailWidth: "300px"}
	_ = ui.WorkbenchConfig{RailWidth: "20rem"}
	_ = ui.WorkbenchConfig{RailWidth: "na"}
	_ = ui.WorkbenchConfig{RailWidth: "wider"}
}
`
	for name, kit := range map[string]map[string]string{"old kit": oldKit, "new kit": newKit} {
		if got := noteHits(t, n, kit, lengths); len(got) != 4 {
			t.Errorf("%s: hits = %v, want the four lengths", name, got)
		}
	}
	if got := noteHits(t, n, newKit, `package main

import "github.com/DonaldMurillo/gofastr/framework/ui"

func main() {
	_ = ui.WorkbenchConfig{RailWidth: ui.WorkbenchRailWide}
	_ = ui.WorkbenchConfig{RailWidth: ui.WorkbenchRailNarrow}
	_ = ui.WorkbenchConfig{RailWidth: "wide"}
	_ = ui.WorkbenchConfig{}
}
`); len(got) != 0 {
		t.Fatalf("the named widths are reported: %v", got)
	}
}
