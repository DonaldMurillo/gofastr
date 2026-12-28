package appspec

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core/settings"
	coreyaml "github.com/DonaldMurillo/gofastr/core/yaml"
	"github.com/DonaldMurillo/gofastr/framework"
)

func DecodeAppSpec(node *coreyaml.Node) (AppSpec, error) {
	m, err := expectAllowedMap(node, "app spec",
		"app", "entities", "screens", "nav", "seed", "endpoints", "hooks", "middleware", "plugins", "helpers")
	if err != nil {
		return AppSpec{}, err
	}
	var bp AppSpec
	if m["app"] == nil {
		bp.appless = true
	}
	sections := []struct {
		key string
		fn  func(*coreyaml.Node) error
	}{
		{"app", func(n *coreyaml.Node) error { var e error; bp.App, e = decodeAppSpecApp(n); return e }},
		{"entities", func(n *coreyaml.Node) error { var e error; bp.Entities, e = decodeAppSpecEntities(n); return e }},
		{"screens", func(n *coreyaml.Node) error { var e error; bp.Screens, e = decodeAppSpecScreens(n); return e }},
		{"nav", func(n *coreyaml.Node) error { var e error; bp.Nav, e = decodeAppSpecNav(n); return e }},
		{"seed", func(n *coreyaml.Node) error { var e error; bp.Seed, e = decodeAppSpecSeed(n); return e }},
		{"endpoints", func(n *coreyaml.Node) error {
			var e error
			bp.Endpoints, e = settings.DecodeEndpoints(n, "app spec: endpoints")
			return e
		}},
		{"hooks", func(n *coreyaml.Node) error {
			hooks, e := decodeAppSpecHooks(n)
			bp.Hooks = append(bp.Hooks, hooks...)
			return e
		}},
		{"middleware", func(n *coreyaml.Node) error {
			var e error
			bp.Middleware, e = decodeNamedStubs(n, "middleware")
			return e
		}},
		{"plugins", func(n *coreyaml.Node) error { var e error; bp.Plugins, e = decodeNamedStubs(n, "plugins"); return e }},
		{"helpers", func(n *coreyaml.Node) error { var e error; bp.Helpers, e = decodeNamedStubs(n, "helpers"); return e }},
	}
	for _, sec := range sections {
		if child := m[sec.key]; child != nil {
			if err := sec.fn(child); err != nil {
				return AppSpec{}, err
			}
		}
	}
	normalizeStatFilters(&bp)
	return bp, nil
}

func normalizeStatFilters(bp *AppSpec) {
	for i := range bp.Screens {
		normalizeBlockStatFilters(bp.Screens[i].Body)
	}
}

func normalizeBlockStatFilters(blocks []AppSpecBlock) {
	for i := range blocks {
		normalizeBlockStatFilters(blocks[i].Children)
		if !strings.EqualFold(strings.TrimSpace(blocks[i].Kind), "stat_card") {
			continue
		}
		src, _ := blocks[i].Props["source"].(map[string]any)
		f, _ := src["filter"].(string)
		if dsl, changed := statFilterDSL(f); changed {
			src["filter"] = dsl
		}
	}
}

var statFilterWord = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func statFilterDSL(f string) (string, bool) {
	f = strings.TrimSpace(f)
	if f == "" || strings.ContainsAny(f, ` "`) || strings.Count(f, "=") != 1 {
		return f, false
	}
	col, val, ok := strings.Cut(f, "=")
	if !ok || !statFilterWord.MatchString(col) || !statFilterWord.MatchString(val) {
		return f, false
	}
	return col + ` = "` + val + `"`, true
}

func decodeAppSpecApp(node *coreyaml.Node) (AppSpecApp, error) {
	m, err := expectAllowedMap(node, "app",
		"name", "description", "base_url", "module", "db", "static_dir", "output_dir",
		"api_prefix", "public_openapi", "theme", "auth", "admin", "pwa", "llm_md", "entity_llm_md", "locale_prefixes")
	if err != nil {
		return AppSpecApp{}, err
	}
	app := AppSpecApp{
		Name:           stringValue(m["name"]),
		Description:    stringValue(m["description"]),
		BaseURL:        strings.TrimRight(stringValue(m["base_url"]), "/"),
		Module:         stringValue(m["module"]),
		StaticDir:      stringValue(m["static_dir"]),
		OutputDir:      stringValue(m["output_dir"]),
		APIPrefix:      "api",
		PublicOpenAPI:  boolValue(m["public_openapi"]),
		LLMMD:          boolValue(m["llm_md"]),
		LocalePrefixes: boolValue(m["locale_prefixes"]),
	}
	if v, ok := m["api_prefix"]; ok {
		app.APIPrefix = CleanAPIPrefix(stringValue(v))
	}
	if v, ok := m["entity_llm_md"]; ok {
		b := boolValue(v)
		app.EntityLLMMD = &b
	}
	if err := decodeAppSpecSubsections(m, &app); err != nil {
		return AppSpecApp{}, err
	}
	return app, nil
}

func decodeAppSpecSubsections(m map[string]*coreyaml.Node, app *AppSpecApp) error {
	subs := []struct {
		key string
		fn  func(*coreyaml.Node) error
	}{
		{"db", func(n *coreyaml.Node) error { var e error; app.DBDriver, app.DBURL, e = decodeAppSpecDB(n); return e }},
		{"theme", func(n *coreyaml.Node) error { var e error; app.Theme, app.ThemeDark, e = decodeappTheme(n); return e }},
		{"auth", func(n *coreyaml.Node) error { var e error; app.Auth, e = decodeAppSpecAuth(n); return e }},
		{"admin", func(n *coreyaml.Node) error { var e error; app.Admin, e = decodeAppSpecAdmin(n); return e }},
		{"pwa", func(n *coreyaml.Node) error { var e error; app.PWA, e = decodeAppSpecPWA(n); return e }},
	}
	for _, sub := range subs {
		if n := m[sub.key]; n != nil {
			if err := sub.fn(n); err != nil {
				return err
			}
		}
	}
	return nil
}

func decodeAppSpecDB(node *coreyaml.Node) (driver, url string, err error) {
	db, err := expectAllowedMap(node, "app.db", "driver", "url")
	if err != nil {
		return "", "", err
	}
	if err := requireScalars(db, "app.db", scalarDst{"driver", &driver}, scalarDst{"url", &url}); err != nil {
		return "", "", err
	}
	return driver, url, nil
}

func decodeAppSpecPWA(node *coreyaml.Node) (AppSpecPWA, error) {
	m, err := expectAllowedMap(node, "app.pwa",
		"enabled", "name", "short_name", "description", "start_url", "scope", "display", "theme_color", "background_color")
	if err != nil {
		return AppSpecPWA{}, err
	}
	return AppSpecPWA{
		Enabled: boolValue(m["enabled"]), Name: stringValue(m["name"]), ShortName: stringValue(m["short_name"]),
		Description: stringValue(m["description"]), StartURL: stringValue(m["start_url"]), Scope: stringValue(m["scope"]),
		Display: stringValue(m["display"]), ThemeColor: stringValue(m["theme_color"]), BackgroundColor: stringValue(m["background_color"]),
	}, nil
}

func decodeAppSpecAdmin(node *coreyaml.Node) (AppSpecAdmin, error) {
	m, err := expectAllowedMap(node, "app.admin", "enabled", "path", "role", "login_path", "seed_email", "seed_password")
	if err != nil {
		return AppSpecAdmin{}, err
	}
	adminRole, err := requireScalarString(m["role"], "app.admin", "role")
	if err != nil {
		return AppSpecAdmin{}, err
	}
	seedEmail, err := auth.CanonicalEmail(stringValue(m["seed_email"]))
	if err != nil {
		return AppSpecAdmin{}, fmt.Errorf("app.admin.seed_email: %w", err)
	}
	return AppSpecAdmin{
		Enabled: boolValue(m["enabled"]), Path: stringValue(m["path"]), Role: adminRole,
		LoginPath: stringValue(m["login_path"]), SeedEmail: seedEmail, SeedPassword: stringValue(m["seed_password"]),
	}, nil
}

func decodeAppSpecAuth(node *coreyaml.Node) (AppSpecAuth, error) {
	m, err := expectAllowedMap(node, "app.auth", "enabled", "dev_mode", "base_path", "jwt_secret")
	if err != nil {
		return AppSpecAuth{}, err
	}
	devMode := true
	if dm, ok := m["dev_mode"]; ok {
		v, err := strictBoolValue(dm)
		if err != nil {
			return AppSpecAuth{}, fmt.Errorf("app.auth.dev_mode %w", err)
		}
		devMode = v
	}
	enabled, err := protectiveBool(m, "enabled", "app.auth")
	if err != nil {
		return AppSpecAuth{}, err
	}
	return AppSpecAuth{Enabled: enabled, DevMode: devMode, BasePath: stringValue(m["base_path"]), JWTSecret: stringValue(m["jwt_secret"])}, nil
}

func decodeappTheme(node *coreyaml.Node) (light, dark map[string]string, err error) {
	m, err := expectMap(node, "app.theme")
	if err != nil {
		return nil, nil, err
	}
	light = make(map[string]string, len(m))
	for key, value := range m {
		if key == "dark" {
			if dark, err = decodeThemeScalars(value, "app.theme.dark", "CSS color value"); err != nil {
				return nil, nil, err
			}
			continue
		}
		if value == nil || value.Kind != coreyaml.Scalar {
			return nil, nil, fmt.Errorf("app.theme.%s must be a scalar CSS token value", key)
		}
		light[key] = stringValue(value)
	}
	return light, dark, nil
}

func decodeThemeScalars(node *coreyaml.Node, label, desc string) (map[string]string, error) {
	m, err := expectMap(node, label)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		if v == nil || v.Kind != coreyaml.Scalar {
			return nil, fmt.Errorf("%s.%s must be a scalar %s", label, k, desc)
		}
		out[k] = stringValue(v)
	}
	return out, nil
}

func decodeAppSpecScreens(node *coreyaml.Node) ([]AppSpecScreen, error) {
	return decodeListOf(node, "screens", decodeAppSpecScreen)
}

func decodeAppSpecScreen(item *coreyaml.Node, ctx string) (AppSpecScreen, error) {
	m, err := expectAllowedMap(item, ctx, "name", "route", "title", "description", "type", "layout", "access", "body")
	if err != nil {
		return AppSpecScreen{}, err
	}
	screen := AppSpecScreen{
		Name: stringValue(m["name"]), Route: stringValue(m["route"]), Title: stringValue(m["title"]),
		Description: stringValue(m["description"]), Type: stringValue(m["type"]), Layout: stringValue(m["layout"]),
	}
	if accNode := m["access"]; accNode != nil {
		if screen.Access, err = decodeScreenAccess(accNode, ctx+".access"); err != nil {
			return AppSpecScreen{}, err
		}
	}
	if screen.Body, err = decodeBlocks(m["body"]); err != nil {
		return AppSpecScreen{}, err
	}
	return screen, nil
}

func decodeScreenAccess(node *coreyaml.Node, ctx string) (AppSpecAccess, error) {
	m, err := expectAllowedMap(node, ctx, "auth", "role")
	if err != nil {
		return AppSpecAccess{}, err
	}
	authVal, err := protectiveBool(m, "auth", ctx)
	if err != nil {
		return AppSpecAccess{}, err
	}
	role, err := requireScalarString(m["role"], ctx, "role")
	if err != nil {
		return AppSpecAccess{}, err
	}
	return AppSpecAccess{Auth: authVal || role != "", Role: role}, nil
}

func decodeAppSpecNav(node *coreyaml.Node) ([]AppSpecNavItem, error) {
	return decodeListOf(node, "nav", decodeNavItem)
}

func decodeNavItem(item *coreyaml.Node, ctx string) (AppSpecNavItem, error) {
	m, err := expectAllowedMap(item, ctx, "label", "href", "icon", "role", "items")
	if err != nil {
		return AppSpecNavItem{}, err
	}
	navItem := AppSpecNavItem{
		Label: stringValue(m["label"]), Href: stringValue(m["href"]),
		Icon: stringValue(m["icon"]), Role: stringValue(m["role"]),
	}
	if child := m["items"]; child != nil {
		if navItem.Items, err = decodeListOf(child, ctx+".items", decodeNavItem); err != nil {
			return AppSpecNavItem{}, err
		}
	}
	return navItem, nil
}

func decodeBlocks(node *coreyaml.Node) ([]AppSpecBlock, error) {
	return decodeListOf(node, "body", decodeBlock)
}

func decodeBlock(item *coreyaml.Node, context string) (AppSpecBlock, error) {
	m, err := expectMap(item, context)
	if err != nil {
		return AppSpecBlock{}, err
	}
	kind := strings.ToLower(strings.TrimSpace(stringValue(m["kind"])))
	if kind == "" {
		kind = strings.ToLower(strings.TrimSpace(stringValue(m["type"])))
	}
	if err := refuseReplacedBlock(m, kind, context); err != nil {
		return AppSpecBlock{}, err
	}
	if err := rejectUnknownKeys(m, blockAllowedKeys, context); err != nil {
		return AppSpecBlock{}, err
	}
	level, limit, err := decodeBlockNumbers(m, kind, context)
	if err != nil {
		return AppSpecBlock{}, err
	}
	children, err := decodeBlocks(m["children"])
	if err != nil {
		return AppSpecBlock{}, err
	}
	actions, err := decodeActions(m["actions"])
	if err != nil {
		return AppSpecBlock{}, err
	}
	blockType, blockKind := stringValue(m["type"]), stringValue(m["kind"])
	if strings.TrimSpace(blockKind) == "" && typeNamesCatalogKind(blockType) {
		blockType, blockKind = "", blockType
	}
	return AppSpecBlock{
		Type: blockType, Kind: blockKind, Text: stringValue(m["text"]), Level: level,
		Class: stringValue(m["class"]), Href: stringValue(m["href"]), Entity: stringValue(m["entity"]),
		Fields: stringListValue(m["fields"]), Limit: limit, EmptyText: stringValue(m["empty_text"]),
		Mode: stringValue(m["mode"]), Create: boolValue(m["create"]), Bulk: boolValue(m["bulk"]),
		Filter: stringValue(m["filter"]), Props: normalizeControlProps(kind, mapValue(m["props"])),
		Children: children, Actions: actions, Island: stringValue(m["island"]), Widget: stringValue(m["widget"]),
	}, nil
}

var blockAllowedKeys = keySet(
	"type", "kind", "text", "level", "class", "href", "entity", "fields", "limit",
	"empty_text", "mode", "create", "bulk", "filter", "props", "children", "actions", "island", "widget",
)

func decodeBlockNumbers(m map[string]*coreyaml.Node, kind, context string) (level, limit int, err error) {
	if level, err = intValue(m, "level", context); err != nil {
		return 0, 0, err
	}
	if limit, err = intValue(m, "limit", context); err != nil {
		return 0, 0, err
	}
	if props := m["props"]; kind == "heading" && props != nil {
		_, err = intValue(props.Map, "level", context+".props")
	}
	return level, limit, err
}

func refuseReplacedBlock(m map[string]*coreyaml.Node, kind, context string) error {
	switch kind {
	case "entity_create":
		return fmt.Errorf("app spec: %s: entity_create is no longer a block kind; use the list's create: (a create screen is synthesized at <list>/create)", context)
	case "entity_edit":
		return fmt.Errorf("app spec: %s: entity_edit is no longer a block kind; use entity_detail (the record page holds the edit form)", context)
	}
	return refuseReplacedBlockKeys(m, kind, context)
}

func refuseReplacedBlockKeys(m map[string]*coreyaml.Node, kind, context string) error {
	entityBlock := kind == "entity_list" || kind == "entity_detail" || kind == "entity_form" ||
		kind == "entity_create" || kind == "entity_edit"
	for _, key := range []struct{ name, why string }{
		{"filters", "the entity's display: facets:"},
		{"transitions", "the entity's states:"},
		{"search", "the entity's search_fields:"},
		{"island", "lists are query-param pages, no island"},
		{"widget", "lists are query-param pages, no island"},
	} {
		if m[key.name] == nil || ((key.name == "island" || key.name == "widget") && !entityBlock) {
			continue
		}
		return fmt.Errorf("app spec: %s: %s is no longer a block key; use %s", context, key.name, key.why)
	}
	return nil
}

func decodeActions(node *coreyaml.Node) ([]AppSpecAction, error) {
	return decodeListOf(node, "actions", func(item *coreyaml.Node, ctx string) (AppSpecAction, error) {
		m, err := expectAllowedMap(item, ctx, "name", "event", "client_js")
		if err != nil {
			return AppSpecAction{}, err
		}
		return AppSpecAction{Name: stringValue(m["name"]), Event: stringValue(m["event"]), ClientJS: stringValue(m["client_js"])}, nil
	})
}

func decodeAppSpecHooks(node *coreyaml.Node) ([]AppSpecHook, error) {
	return decodeListOf(node, "hooks", func(item *coreyaml.Node, ctx string) (AppSpecHook, error) {
		m, err := expectAllowedMap(item, ctx, "id", "entity", "when", "handler", "description")
		if err != nil {
			return AppSpecHook{}, err
		}
		return AppSpecHook{
			ID: stringValue(m["id"]), Entity: stringValue(m["entity"]), When: stringValue(m["when"]),
			Handler: stringValue(m["handler"]), Description: stringValue(m["description"]),
		}, nil
	})
}

func decodeNamedStubs(node *coreyaml.Node, label string) ([]AppSpecNamedStub, error) {
	return decodeListOf(node, label, func(item *coreyaml.Node, ctx string) (AppSpecNamedStub, error) {
		if item.Kind == coreyaml.Scalar {
			return AppSpecNamedStub{Name: fmt.Sprint(item.Value)}, nil
		}
		m, err := expectAllowedMap(item, ctx, "name", "description")
		if err != nil {
			return AppSpecNamedStub{}, err
		}
		return AppSpecNamedStub{Name: stringValue(m["name"]), Description: stringValue(m["description"])}, nil
	})
}

func relationTypeFromString(value string) (framework.RelationType, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "many_to_one", "belongs_to", "belongsto":
		return framework.RelManyToOne, nil
	case "has_one", "hasone":
		return framework.RelHasOne, nil
	case "has_many", "hasmany":
		return framework.RelHasMany, nil
	case "many_to_many", "manytomany":
		return framework.RelManyToMany, nil
	default:
		return framework.RelManyToOne, fmt.Errorf("app spec: unknown relation type %q", value)
	}
}

type scalarDst struct {
	key string
	dst *string
}

type boolDst struct {
	key string
	dst *bool
}

func requireScalars(m map[string]*coreyaml.Node, ctx string, fields ...scalarDst) error {
	for _, f := range fields {
		v, err := requireScalarString(m[f.key], ctx, f.key)
		if err != nil {
			return err
		}
		*f.dst = v
	}
	return nil
}

func decodeProtectiveBools(m map[string]*coreyaml.Node, ctx string, fields ...boolDst) error {
	for _, f := range fields {
		v, err := protectiveBool(m, f.key, ctx)
		if err != nil {
			return err
		}
		*f.dst = v
	}
	return nil
}

func keySet(keys ...string) map[string]bool {
	s := make(map[string]bool, len(keys))
	for _, k := range keys {
		s[k] = true
	}
	return s
}

func expectAllowedMap(node *coreyaml.Node, label string, keys ...string) (map[string]*coreyaml.Node, error) {
	m, err := expectMap(node, label)
	if err != nil {
		return nil, err
	}
	if err := rejectUnknownKeys(m, keySet(keys...), label); err != nil {
		return nil, err
	}
	return m, nil
}

func decodeListOf[T any](node *coreyaml.Node, label string, decode func(*coreyaml.Node, string) (T, error)) ([]T, error) {
	if node == nil {
		return nil, nil
	}
	list, err := expectList(node, label)
	if err != nil {
		return nil, err
	}
	out := make([]T, 0, len(list))
	for i, item := range list {
		v, err := decode(item, fmt.Sprintf("%s[%d]", label, i))
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

func expectMap(node *coreyaml.Node, label string) (map[string]*coreyaml.Node, error) {
	if node == nil {
		return nil, fmt.Errorf("app spec: %s is required", label)
	}
	if node.Kind != coreyaml.Map {
		return nil, fmt.Errorf("app spec: %s must be a map at line %d", label, node.Line)
	}
	return node.Map, nil
}

func expectList(node *coreyaml.Node, label string) ([]*coreyaml.Node, error) {
	if node == nil {
		return nil, nil
	}
	if node.Kind != coreyaml.List {
		return nil, fmt.Errorf("app spec: %s must be a list at line %d", label, node.Line)
	}
	return node.List, nil
}

var appLevelKeys = keySet(
	"name", "description", "base_url", "module", "db", "static_dir", "output_dir",
	"api_prefix", "public_openapi", "theme", "auth", "admin", "pwa", "llm_md", "entity_llm_md", "locale_prefixes",
)

var topLevelKeys = keySet("entities", "screens", "nav", "seed", "endpoints", "middleware", "plugins", "helpers")

func unknownKeyLocationHint(key, label string) string {
	switch label {
	case "app spec":
		if settings.IsSection(key) {
			return fmt.Sprintf("%s is project configuration, not part of the app: move it under \"%s:\" in %s", key, key, settings.FileName)
		}
		if appLevelKeys[key] {
			return fmt.Sprintf("did you mean \"app.%s:\"? %s is an app-level setting and has no effect at the app spec root", key, key)
		}
	case "app":
		if topLevelKeys[key] {
			return fmt.Sprintf("did you mean \"%s:\" at the top level? %s is an app spec section, not an app setting", key, key)
		}
	}
	return ""
}

func rejectUnknownKeys(m map[string]*coreyaml.Node, allowed map[string]bool, label string) error {
	var unknown []string
	for key, node := range m {
		if !allowed[key] && !strings.HasPrefix(key, "x_") && !strings.HasPrefix(key, "x-") {
			msg := fmt.Sprintf("unknown key %q in %s at line %d", key, label, node.Line)
			if hint := unknownKeyLocationHint(key, label); hint != "" {
				msg += ": " + hint
			}
			unknown = append(unknown, msg)
		}
	}
	if len(unknown) == 0 {
		return nil
	}
	sort.Strings(unknown)
	if len(unknown) == 1 {
		return fmt.Errorf("app spec: %s", unknown[0])
	}
	return fmt.Errorf("app spec: %d unknown keys in %s:\n  - %s", len(unknown), label, strings.Join(unknown, "\n  - "))
}
