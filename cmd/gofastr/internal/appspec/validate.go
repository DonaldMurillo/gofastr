package appspec

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework"
	fwentity "github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

var authBasePathRE = regexp.MustCompile(`^(/[A-Za-z0-9_-][A-Za-z0-9._-]*)+$`)

func validateDetailRoutes(bp AppSpec) error {
	var errs schemaErrors
	for _, s := range bp.Screens {
		for _, entity := range entityDetailsOn(s.Body) {
			base := strings.TrimRight(s.Route, "/")
			base = strings.TrimSuffix(base, "/{id}")
			base = strings.TrimSuffix(base, "/:id")
			var listRoutes []string
			underList := false
			for _, ls := range bp.Screens {
				if found, _ := entityListOn(ls.Body, entity); found {
					route := strings.TrimRight(ls.Route, "/")
					listRoutes = append(listRoutes, route)
					underList = underList || route == base
				}
			}
			if len(listRoutes) > 0 && !underList {
				errs.add(fmt.Errorf("app spec: screen %q shows entity %q at route %q, but no list of it lives at %q: the detail screen must sit at %q/{id}, where the list's record links point", s.Name, entity, s.Route, base, listRoutes[0]))
			}
		}
	}
	return errs.err()
}

type schemaErrors struct{ errs []error }

func (s *schemaErrors) add(err error) {
	if err != nil {
		s.errs = append(s.errs, err)
	}
}

func (s *schemaErrors) err() error {
	switch len(s.errs) {
	case 0:
		return nil
	case 1:
		return s.errs[0]
	default:
		msgs := make([]string, len(s.errs))
		for i, err := range s.errs {
			msgs[i] = err.Error()
		}
		return fmt.Errorf("app spec has %d validation errors:\n  - %s", len(s.errs), strings.Join(msgs, "\n  - "))
	}
}

func ValidateAppSpec(bp AppSpec) error {
	var errs schemaErrors
	validateAppSettings(&errs, bp)
	for _, s := range bp.Screens {
		validateOneListPerEntity(&errs, s)
	}
	createFor := validateCreateRoutes(&errs, bp)
	errs.add(validateDetailRoutes(bp))
	validateAuthFormActions(bp, &errs)
	if bp.App.PWA.Enabled {
		validatePWA(&errs, bp.App.PWA)
	}
	validateThemeTokens(&errs, bp.App)
	entities := validateEntities(&errs, bp.Entities)
	errs.add(validateAppSpecSQLNames(bp))
	for _, decl := range bp.Entities {
		validateRelationFields(&errs, decl, entities)
		validateRenames(&errs, decl)
		validateIndices(&errs, decl)
		validateRelations(&errs, decl, entities)
	}
	errs.add(validateAppSpecSeedTypes(bp, entities))
	errs.add(ValidateAppSpecSeedStructure(bp, entities))
	validateScreens(&errs, bp, entities)
	for _, screen := range bp.Screens {
		if e, ok := createFor[strings.TrimRight(screen.Route, "/")]; ok {
			errs.add(fmt.Errorf("app spec: screen %q route %q is where the %s list's create: true adds the create screen, so the authored screen would replace the create form and New would open a page without one; move the screen, or drop the list's create: true to keep your own", screen.Name, screen.Route, e))
		}
	}
	errs.add(ValidateAppSpecEndpoints(bp))
	validateHooks(&errs, bp.Hooks, entities)
	validateNavIcons(&errs, bp.Nav)
	validateStubNames(&errs, bp)
	return errs.err()
}

func validateAppSettings(errs *schemaErrors, bp AppSpec) {
	if bp.App.Auth.Enabled && !bp.App.Auth.DevMode && bp.App.Auth.JWTSecret == "" {
		errs.add(fmt.Errorf("app spec: app.auth has dev_mode: false but no jwt_secret: the generated app would refuse to boot (production auth requires a signing key); set jwt_secret from your secret store, or set dev_mode: true for local development"))
	}
	if p := bp.App.Auth.BasePath; p != "" && !authBasePathRE.MatchString(p) {
		errs.add(fmt.Errorf("app spec: app.auth.base_path %q must be an absolute path such as /account: segments of letters, digits, '-', '_' and '.', none starting with a dot, and no trailing slash", p))
	}
	if why := staticDirProblem(bp.App.StaticDir, bp.App.DBURL, bp.App.OutputDir); why != "" {
		errs.add(fmt.Errorf("app spec: app.static_dir %q %s", bp.App.StaticDir, why))
	}
	if p := bp.App.Admin.Path; p != "" && !authBasePathRE.MatchString(p) {
		errs.add(fmt.Errorf("app spec: app.admin.path %q must be an absolute path such as /admin: segments of letters, digits, '-', '_' and '.', none starting with a dot, and no trailing slash; / is refused because the back office needs a prefix of its own", p))
	}
	if why := uihost.InvalidSitemapBaseURL(bp.App.BaseURL); bp.App.BaseURL != "" && why != "" {
		errs.add(fmt.Errorf("app spec: app.base_url %q must be a bare origin, with no path, query or fragment: write an origin such as https://demo.example (the generated app uses it for sitemap URLs)", bp.App.BaseURL))
	}
	for _, decl := range bp.Entities {
		if EntityDeclarationScope(decl).MultiTenant {
			errs.add(fmt.Errorf("app spec: entity %q sets multi_tenant: true, but the generator cannot emit a tenant resolver (the strategy, subdomain, JWT claim, user's org, is app-specific). A generated app with none reads empty and stamps an empty tenant on every write. Wire tenant.TenantMiddleware + SetTenantID in your own main (see `gofastr docs multi-tenant`) and drop multi_tenant from the app spec, or use owner_field for per-user scoping", decl.Name))
		}
	}
}

func validateOneListPerEntity(errs *schemaErrors, s AppSpecScreen) {
	seen := map[string]bool{}
	var walk func(blocks []AppSpecBlock)
	walk = func(blocks []AppSpecBlock) {
		for _, b := range blocks {
			if IsEntityListBlock(b) {
				e := strings.Trim(b.Entity, "/")
				if seen[e] {
					errs.add(fmt.Errorf("app spec: screen %q lists entity %q more than once: two lists of one entity share its query params, so sorting either rewrites both; split them across screens", s.Name, e))
				}
				seen[e] = true
			}
			walk(b.Children)
		}
	}
	walk(s.Body)
}

func validateCreateRoutes(errs *schemaErrors, bp AppSpec) map[string]string {
	createFor := map[string]string{}
	for _, s := range bp.Screens {
		for _, b := range AppSpecBlocksDeep(s.Body) {
			e := strings.Trim(b.Entity, "/")
			if !IsEntityListBlock(b) || !b.Create || e == "" {
				continue
			}
			home := AppSpecEntityListScreen(bp, e)
			if home == nil {
				continue
			}
			route := strings.TrimRight(home.Route, "/") + "/create"
			if other, ok := createFor[route]; ok && other != e {
				errs.add(fmt.Errorf("app spec: entities %q and %q both create from lists on screen %q, so both create screens would sit at %s and one entity's New would open the other's form; move one list to its own screen or drop its create: true", other, e, home.Name, route))
				continue
			}
			createFor[route] = e
		}
	}
	return createFor
}

func validatePWA(errs *schemaErrors, pwa AppSpecPWA) {
	switch pwa.Display {
	case "", "standalone", "fullscreen", "minimal-ui", "browser":
	default:
		errs.add(fmt.Errorf("app spec: app.pwa.display %q is not a web-app-manifest display mode; use standalone, fullscreen, minimal-ui, or browser (or omit it for standalone)", pwa.Display))
	}
	if u := pwa.StartURL; u != "" && !strings.HasPrefix(u, "/") {
		errs.add(fmt.Errorf("app spec: app.pwa.start_url %q must be a root-relative path (start with /)", u))
	}
	if s := pwa.Scope; s != "" && !strings.HasPrefix(s, "/") {
		errs.add(fmt.Errorf("app spec: app.pwa.scope %q must be a root-relative path (start with /)", s))
	}
}

func validateThemeTokens(errs *schemaErrors, app AppSpecApp) {
	for _, key := range slices.Sorted(maps.Keys(app.Theme)) {
		value := app.Theme[key]
		if _, ok := AppSpecThemeColorPath(key); ok {
			if err := style.ValidateColorValue(value); err != nil {
				errs.add(fmt.Errorf("app spec: app.theme %s %q: %w", key, value, err))
			}
			continue
		}
		if key == "font_body" || key == "font_heading" || key == "font_display" {
			continue
		}
		errs.add(fmt.Errorf("app spec: app.theme has unsupported token %q", key))
	}
	for _, key := range slices.Sorted(maps.Keys(app.ThemeDark)) {
		value := app.ThemeDark[key]
		if _, ok := AppSpecThemeColorPath(key); !ok {
			errs.add(fmt.Errorf("app spec: app.theme.dark has unsupported color token %q", key))
			continue
		}
		if err := style.ValidateColorValue(value); err != nil {
			errs.add(fmt.Errorf("app spec: app.theme.dark %s %q: %w", key, value, err))
		}
	}
}

func validateEntities(errs *schemaErrors, decls []framework.EntityDeclaration) map[string]framework.EntityDeclaration {
	entities := map[string]framework.EntityDeclaration{}
	for i, decl := range decls {
		if !validateEntityName(errs, decl, entities) {
			continue
		}
		entities[decl.Name] = decl
		validateFieldNames(errs, decl)
		validateEntityConfig(errs, i, decl)
	}
	return entities
}

func validateEntityName(errs *schemaErrors, decl framework.EntityDeclaration, entities map[string]framework.EntityDeclaration) bool {
	if decl.Name == "" {
		errs.add(fmt.Errorf("app spec: entity name is required"))
		return false
	}
	if !project.IsGoIdentifier(ToCamelCase(decl.Name)) {
		errs.add(fmt.Errorf("app spec: entity %q does not produce a valid Go identifier: the generated code would not compile; rename it to start with a letter (e.g. \"two_fa_tokens\" instead of \"2fa_tokens\")", decl.Name))
		return false
	}
	if decl.Table != "" {
		if _, err := query.SafeIdent(decl.Table); err != nil {
			errs.add(fmt.Errorf("app spec: entity %q table %q must be letters, digits and underscores (it becomes a SQL identifier and is emitted into generated Go)", decl.Name, decl.Table))
		}
	}
	if _, dup := entities[decl.Name]; dup {
		errs.add(fmt.Errorf("app spec: duplicate entity %q", decl.Name))
		return false
	}
	return true
}

func validateFieldNames(errs *schemaErrors, decl framework.EntityDeclaration) {
	seenField := map[string]bool{}
	for _, f := range decl.Fields {
		if seenField[f.Name] {
			errs.add(fmt.Errorf("app spec: entity %q declares field %q twice: remove or rename one", decl.Name, f.Name))
		}
		seenField[f.Name] = true
	}
	errs.add(ownerScopedKeyProblem(decl))
	fieldOwner := map[string]string{}
	for _, f := range decl.Fields {
		validateFieldSpelling(errs, decl.Name, f, fieldOwner)
		validateEnumValues(errs, decl.Name, f)
		if _, err := regexp.Compile(f.Pattern); err != nil && appSpecTextType(f.Type) {
			errs.add(fmt.Errorf("app spec: entity %q field %q has the pattern %q, which is not a regular expression, so the app would refuse every value: write it in Go's regexp syntax, which has no look-ahead and no back-references", decl.Name, f.Name, f.Pattern))
		}
	}
}

func validateFieldSpelling(errs *schemaErrors, entity string, f framework.FieldDeclaration, fieldOwner map[string]string) {
	if !project.IsGoIdentifier(ToCamelCase(f.Name)) {
		errs.add(fmt.Errorf("app spec: entity %q field %q does not produce a valid Go identifier: rename it to letters, digits and underscores starting with a letter", entity, f.Name))
	} else {
		for _, key := range []string{"go:" + ToCamelCase(f.Name), "sql:" + asciicase.Lower(f.Name)} {
			if prev, dup := fieldOwner[key]; dup && prev != f.Name {
				errs.add(fmt.Errorf("app spec: entity %q field %q collides with field %q: both become one Go struct field or one Postgres column; rename one", entity, f.Name, prev))
				break
			}
			fieldOwner[key] = f.Name
		}
	}
}

func validateEnumValues(errs *schemaErrors, entity string, f framework.FieldDeclaration) {
	for _, v := range f.Values {
		if strings.ContainsAny(v, "`\"\\\n\r") {
			errs.add(fmt.Errorf("app spec: entity %q field %q enum value %q contains a quote, backtick, backslash or newline: these break the generated Go source", entity, f.Name, v))
		}
		if strings.ContainsFunc(v, textsafe.IsC1) || textsafe.ContainsInvisible(v) {
			errs.add(fmt.Errorf("app spec: entity %q field %q enum value %q contains a C1 control or invisible character (bidi overrides, zero-width, BOM, U+0080–U+009F): it would reach llm.md and the OpenAPI enum verbatim", entity, f.Name, v))
		}
	}
}

func validateEntityConfig(errs *schemaErrors, entityIndex int, decl framework.EntityDeclaration) {
	cfg, err := decl.Config()
	if err != nil {
		errs.add(fmt.Errorf("app spec: entity %q: %w", decl.Name, err))
		return
	}
	if err := framework.ValidateExposure(decl.Name, cfg); err != nil {
		errs.add(fmt.Errorf("app spec: entities[%d].exposure: %w", entityIndex, err))
	}
	if decl.Display != nil {
		if err := framework.ValidateDisplay(decl.Name, cfg); err != nil {
			errs.add(fmt.Errorf("app spec: %w", err))
		}
	}
	if slices.ContainsFunc(decl.Fields, func(f framework.FieldDeclaration) bool { return f.Default != nil }) {
		if err := fwentity.ValidateDefaults(decl.Name, cfg); err != nil {
			errs.add(fmt.Errorf("app spec: %w", err))
		}
	}
}

func validateRelationFields(errs *schemaErrors, decl framework.EntityDeclaration, entities map[string]framework.EntityDeclaration) {
	for _, field := range decl.Fields {
		if !strings.EqualFold(strings.TrimSpace(field.Type), "relation") {
			continue
		}
		if strings.TrimSpace(field.To) == "" {
			errs.add(fmt.Errorf("app spec: entity %q field %q has type \"relation\" but no target: add `to: <entity>` naming a declared entity", decl.Name, field.Name))
			continue
		}
		if _, known := entities[field.To]; !known {
			errs.add(fmt.Errorf("app spec: entity %q field %q is a relation to unknown entity %q: declare an entity named %q under entities: (or fix the field's to: value)", decl.Name, field.Name, field.To, field.To))
		}
	}
}

func validateRenames(errs *schemaErrors, decl framework.EntityDeclaration) {
	declaredFields := map[string]bool{}
	for _, field := range decl.Fields {
		declaredFields[field.Name] = true
	}
	for _, old := range slices.Sorted(maps.Keys(decl.Renames)) {
		next := decl.Renames[old]
		if _, err := query.SafeIdent(old); err != nil {
			errs.add(fmt.Errorf("app spec: entity %q rename key %q is not a safe column name: %w", decl.Name, old, err))
		}
		if _, err := query.SafeIdent(next); err != nil {
			errs.add(fmt.Errorf("app spec: entity %q rename target %q is not a safe column name: %w", decl.Name, next, err))
		}
		if old == next {
			errs.add(fmt.Errorf("app spec: entity %q renames %q to itself: drop the entry", decl.Name, old))
		}
		if !declaredFields[next] {
			errs.add(fmt.Errorf("app spec: entity %q renames %q to %q, but %q is not a declared field: a rename only fires when the new name is declared on the entity", decl.Name, old, next, next))
		}
		if declaredFields[old] {
			errs.add(fmt.Errorf("app spec: entity %q renames %q to %q while still declaring %q as a field: the diff would see both columns; remove the old field, or remove the hint if the rename has already run", decl.Name, old, next, old))
		}
	}
}

func validateIndices(errs *schemaErrors, decl framework.EntityDeclaration) {
	for i, idx := range decl.Indices {
		label := idx.Name
		if label == "" {
			label = fmt.Sprintf("indices[%d]", i)
		}
		if len(idx.Columns) == 0 {
			errs.add(fmt.Errorf("app spec: entity %q index %q names no columns: list at least one under columns:", decl.Name, label))
		}
		seenCol := map[string]bool{}
		for _, col := range idx.Columns {
			if seenCol[col] {
				errs.add(fmt.Errorf("app spec: entity %q index %q lists column %q twice", decl.Name, label, col))
				continue
			}
			seenCol[col] = true
			if !appSpecIndexableColumn(decl, col) {
				errs.add(fmt.Errorf("app spec: entity %q index %q names column %q, which the entity does not have: an index covers declared fields and the columns the framework adds (created_at, updated_at, deleted_at, the tenant column)", decl.Name, label, col))
			}
		}
	}
}

func validateRelations(errs *schemaErrors, decl framework.EntityDeclaration, entities map[string]framework.EntityDeclaration) {
	relNames := map[string]string{}
	for _, field := range decl.Fields {
		relNames[ToCamelCase(field.Name)] = "field " + field.Name
	}
	for _, rel := range decl.Relations {
		if rel.Name == "" {
			errs.add(fmt.Errorf("app spec: entity %q has a relation with no name: add `name: <name>`; it becomes a struct field and an include name in the generated Go", decl.Name))
			continue
		}
		camel := ToCamelCase(rel.Name)
		if !project.IsGoIdentifier(camel) {
			errs.add(fmt.Errorf("app spec: entity %q relation %q does not produce a valid Go identifier: it is emitted as a struct field name and an include constant, so the generated code would not compile; use letters, digits and underscores (e.g. \"author\" or \"line_items\")", decl.Name, rel.Name))
			continue
		}
		if owner, dup := relNames[camel]; dup {
			errs.add(fmt.Errorf("app spec: entity %q relation %q collides with %s: both become the Go struct field %s, which would not compile; rename one", decl.Name, rel.Name, owner, camel))
			continue
		}
		relNames[camel] = "relation " + rel.Name
		if rel.Entity == "" {
			errs.add(fmt.Errorf("app spec: entity %q relation %q target entity is required: add `entity: <name>` referencing a declared entity", decl.Name, rel.Name))
			continue
		}
		target, known := entities[rel.Entity]
		if !known {
			errs.add(fmt.Errorf("app spec: entity %q relation %q targets unknown entity %q: declare an entity named %q under entities: (or fix the relation's entity: value)", decl.Name, rel.Name, rel.Entity, rel.Entity))
			continue
		}
		errs.add(appSpecRelationKeys(decl, rel, target))
	}
}

type screenClaims struct {
	errs                          *schemaErrors
	bp                            AppSpec
	routes                        map[string]bool
	shapes, files, types, routeOf map[string]string
}

func validateScreens(errs *schemaErrors, bp AppSpec, entities map[string]framework.EntityDeclaration) {
	c := screenClaims{errs: errs, bp: bp, routes: map[string]bool{}, shapes: map[string]string{}, files: map[string]string{}, types: map[string]string{}, routeOf: map[string]string{}}
	for _, screen := range bp.Screens {
		if !c.claimRoute(screen) {
			continue
		}
		c.claimFile(screen)
		c.claimType(screen)
		validateScreenBody(errs, bp, screen, entities)
		validateScreenParams(errs, bp, screen)
		errs.add(validateAppSpecActions(screen.Name, screen.Body))
	}
	for _, screen := range AppSpecSynthesizeCRUDScreens(bp).Screens[len(bp.Screens):] {
		c.claimFile(screen)
		typeName := ToCamelCase(screen.Name) + "Screen"
		if prev, dup := c.types[typeName]; dup {
			errs.add(fmt.Errorf("app spec: screen %q (%s) and the create screen a writable %s list adds at %s both generate the type %s, so the app would not build; rename the screen", prev, c.routeOf[prev], screen.Body[0].Entity, screen.Route, typeName))
		}
	}
}

func (c screenClaims) claimRoute(screen AppSpecScreen) bool {
	if screen.Name == "" {
		c.errs.add(fmt.Errorf("app spec: screen name is required"))
		return false
	}
	if !project.IsGoIdentifier(ToCamelCase(screen.Name)) {
		c.errs.add(fmt.Errorf("app spec: screen %q does not produce a valid Go identifier", screen.Name))
		return false
	}
	if screen.Route == "" {
		c.errs.add(fmt.Errorf("app spec: screen %q route is required", screen.Name))
		return false
	}
	if why := screenRouteProblem(screen.Route); why != "" {
		c.errs.add(fmt.Errorf("app spec: screen %q route %q %s", screen.Name, screen.Route, why))
		return false
	}
	if mount := screenRouteOnEntityAPI(c.bp, screen.Route); mount != "" {
		c.errs.add(fmt.Errorf("app spec: screen %q route %q is at or under %s, where an entity's CRUD API mounts: the app would refuse to boot or its API would answer instead of the screen; move the screen", screen.Name, screen.Route, mount))
		return false
	}
	if owner := screenRouteOnFrameworkRoute(c.bp, screen.Route); owner != "" {
		c.errs.add(fmt.Errorf("app spec: screen %q route %q is at or under %s, a route the framework serves itself: the screen would never render, or would take the route over; move the screen", screen.Name, screen.Route, owner))
		return false
	}
	if app := c.bp.RouteApp(); app.Auth.Enabled {
		base := app.Auth.BasePath
		if base == "" {
			base = "/auth"
		}
		if strings.TrimRight(screen.Route, "/") == base+"/me" {
			c.errs.add(fmt.Errorf("app spec: screen %q route %q is the auth battery's GET %s/me route; move the screen", screen.Name, screen.Route, base))
			return false
		}
	}
	if c.routes[screen.Route] {
		c.errs.add(fmt.Errorf("app spec: duplicate screen route %q", screen.Route))
		return false
	}
	c.routes[screen.Route] = true
	shape := RouteShape(screen.Route)
	if prev, dup := c.shapes[shape]; dup {
		c.errs.add(fmt.Errorf("app spec: screen routes %q and %q differ only in parameter names, so the router always matches the first and screen %q never renders; give one a literal segment or remove it", prev, screen.Route, screen.Name))
		return false
	}
	c.shapes[shape] = screen.Route
	return true
}

func (c screenClaims) claimFile(screen AppSpecScreen) {
	file, owner := ScreenFileName(screen.Name), fmt.Sprintf("screen %q", screen.Name)
	if e, ok := ScreenEntityRef(screen); ok {
		file, owner = ScreenFileName(e+"_crud"), fmt.Sprintf("the %s entity's screens", e)
	}
	if file == "" {
		return
	}
	if prev, dup := c.files[file]; dup && prev != owner {
		c.errs.add(fmt.Errorf("app spec: %s and %s both write the screen file %s: the second write would replace the first and its routes would never mount; rename the screen", prev, owner, file))
	} else {
		c.files[file] = owner
	}
}

func (c screenClaims) claimType(screen AppSpecScreen) {
	typeName := ToCamelCase(screen.Name) + "Screen"
	if prev, dup := c.types[typeName]; dup {
		c.errs.add(fmt.Errorf("app spec: screens %q (%s) and %q (%s) both generate the type %s, so the app would not build; rename one", prev, c.routeOf[prev], screen.Name, screen.Route, typeName))
	} else {
		c.types[typeName] = screen.Name
		c.routeOf[screen.Name] = screen.Route
	}
}

func validateScreenBody(errs *schemaErrors, bp AppSpec, screen AppSpecScreen, entities map[string]framework.EntityDeclaration) {
	if _, err := ScreenTypeConst(screen.Type); err != nil {
		errs.add(err)
	}
	switch screen.Layout {
	case "", "app", "marketing":
	default:
		errs.add(fmt.Errorf("app spec: screen %q layout %q is not a layout; use \"app\", \"marketing\", or omit it", screen.Name, screen.Layout))
	}
	for _, block := range screen.Body {
		errs.add(validateAppSpecBlock(screen.Name, entities, block))
	}
	for _, block := range AppSpecBlocksDeep(screen.Body) {
		errs.add(validateCreateFormCoversRequired(screen.Name, entities, bp.Hooks, block))
	}
}

func validateScreenParams(errs *schemaErrors, bp AppSpec, screen AppSpecScreen) {
	if detail, edit := ScreenNeedsRouteID(screen); detail || edit {
		if len(RouteParamNames(screen.Route)) == 0 {
			what := "entity_detail"
			if !detail {
				what = "entity_form (mode: edit)"
			}
			errs.add(fmt.Errorf("app spec: screen %q has an %s block but its route %q has no {id} parameter: add {id} (e.g. %s/{id}) so the record id is in the URL", screen.Name, what, screen.Route, strings.TrimRight(screen.Route, "/")))
		}
	}
	if keys := ScreenRecordKeys(bp, screen); keys != nil {
		param := ScreenParamName(screen)
		for _, n := range RouteParamNames(screen.Route) {
			if n != param && slices.Contains(keys, n) {
				errs.add(fmt.Errorf("app spec: screen %q route %q has a {%s} parameter, but %s is a key column of the record it shows and {%s} expands to one segment per key column: rename the parameter", screen.Name, screen.Route, n, n, param))
			}
		}
	}
}

func validateHooks(errs *schemaErrors, hooks []AppSpecHook, entities map[string]framework.EntityDeclaration) {
	hookHandlers := map[string]bool{}
	for _, hook := range hooks {
		if hook.Entity == "" {
			errs.add(fmt.Errorf("app spec: hook %q entity is required: name the entity whose lifecycle the hook runs on (it becomes the HookRegistry the generated app registers the handler on)", hook.ID))
			continue
		}
		if _, known := entities[hook.Entity]; !known {
			errs.add(fmt.Errorf("app spec: hook %q targets unknown entity %q: declare an entity named %q under entities: (or fix the hook's entity: value)", hook.ID, hook.Entity, hook.Entity))
			continue
		}
		if _, ok := AppSpecHookTypes[hook.When]; !ok {
			errs.add(fmt.Errorf("app spec: hook %q when %q is not a lifecycle point; use one of %s", hook.ID, hook.When, strings.Join(slices.Sorted(maps.Keys(AppSpecHookTypes)), ", ")))
			continue
		}
		handler := strings.TrimSpace(hook.Handler)
		if handler == "" {
			errs.add(fmt.Errorf("app spec: hook %q handler is required: name the owned-Go func the generated app calls (a stub is emitted for you to implement)", hook.ID))
			continue
		}
		if !project.IsGoIdentifier(handler) {
			errs.add(fmt.Errorf("app spec: hook %q handler %q does not produce a valid Go identifier: it is emitted as the stub func the app registers, so the generated code would not compile; use letters, digits and underscores starting with a letter", hook.ID, hook.Handler))
			continue
		}
		if hookHandlers[handler] {
			errs.add(fmt.Errorf("app spec: duplicate hook handler %q: two hooks would emit the same stub func, which would not compile", hook.Handler))
			continue
		}
		hookHandlers[handler] = true
	}
}

func validateNavIcons(errs *schemaErrors, items []AppSpecNavItem) {
	for _, item := range items {
		if item.Icon != "" && !AppSpecNavIconSafe(item.Icon) {
			errs.add(fmt.Errorf("app spec: nav item %q icon %q contains markup or control characters: the icon renders as raw HTML in the sidebar icon slot, so only plain text or an emoji is allowed (write markup in your own sidebar code)", item.Label, item.Icon))
		}
		validateNavIcons(errs, item.Items)
	}
}

func validateStubNames(errs *schemaErrors, bp AppSpec) {
	for _, group := range []struct {
		label string
		items []AppSpecNamedStub
	}{
		{"middleware", bp.Middleware},
		{"plugins", bp.Plugins},
		{"helpers", bp.Helpers},
	} {
		names := map[string]bool{}
		for _, item := range group.items {
			if item.Name == "" {
				errs.add(fmt.Errorf("app spec: %s name is required", group.label))
				continue
			}
			if !project.IsGoIdentifier(ToCamelCase(item.Name)) {
				errs.add(fmt.Errorf("app spec: %s %q does not produce a valid Go identifier", group.label, item.Name))
				continue
			}
			if names[item.Name] {
				errs.add(fmt.Errorf("app spec: duplicate %s %q", group.label, item.Name))
				continue
			}
			names[item.Name] = true
		}
	}
}

// AppSpecHookTypes maps each hook when spelling kiln's world.HookTypes admits to the framework constant the generated app registers.
var AppSpecHookTypes = func() map[string]string {
	out := make(map[string]string, len(world.HookTypes))
	for when := range world.HookTypes {
		name := "framework."
		for _, part := range strings.Split(when, "_") {
			name += strings.ToUpper(part[:1]) + part[1:]
		}
		out[when] = name
	}
	return out
}()

// AppSpecNavIconSafe reports whether a nav icon holds no markup or control character.
func AppSpecNavIconSafe(icon string) bool {
	for _, r := range icon {
		switch {
		case r < 0x20 || r == 0x7f:
			return false
		case r == '<' || r == '>' || r == '&' || r == '"' || r == '\'' || r == '`' || r == '\\':
			return false
		}
	}
	return true
}
