package packcmd

import (
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/core/settings"
	coreyaml "github.com/DonaldMurillo/gofastr/core/yaml"
	"github.com/DonaldMurillo/gofastr/framework"
	fwentity "github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/dsnredact"
	"github.com/DonaldMurillo/gofastr/internal/fileperm"
	"github.com/DonaldMurillo/gofastr/kiln/freeze"
)

func decodeAppSpecString(yml string) (appspec.AppSpec, error) {
	node, err := coreyaml.Parse(yml)
	if err != nil {
		return appspec.AppSpec{}, err
	}
	return appspec.DecodeAppSpec(node)
}

func encodeAppSpecYAML(bp appspec.AppSpec) (string, error) {
	for _, entity := range bp.Entities {
		for i, index := range entity.Indices {
			if index.Expression != "" {
				return "", fmt.Errorf("entity %q: indices[%d] %q: the app spec supports only column indexes, so it cannot store Expression", entity.Name, i, index.Name)
			}
		}
	}
	root := appSpecToMap(bp)
	if at := invalidUTF8At(reflect.ValueOf(root), "app spec"); at != "" {
		return "", fmt.Errorf("%s holds a byte that is not UTF-8; YAML cannot carry it", at)
	}
	var sb strings.Builder
	if err := writeYAMLMap(&sb, root, 0, topLevelOrder, ""); err != nil {
		return "", err
	}
	return sb.String(), nil
}

func appSpecToMap(bp appspec.AppSpec) map[string]any {
	m := map[string]any{}
	if app := appToMap(bp.App); len(app) > 0 && !bp.IsFragment() {
		m["app"] = app
	}
	putSlice(m, "entities", bp.Entities, func(e framework.EntityDeclaration) any { return entityToMap(e) })
	putSlice(m, "screens", bp.Screens, func(s appspec.AppSpecScreen) any { return screenToMap(s) })
	putSlice(m, "nav", bp.Nav, navItemToAny)
	putSlice(m, "seed", bp.Seed, seedEntityToAny)
	putSlice(m, "endpoints", bp.Endpoints, func(e settings.Endpoint) any { return endpointToMap(e) })
	putFieldSlice(m, "hooks", bp.Hooks, "ID", "Entity", "When", "Handler", "Description")
	putSlice(m, "middleware", bp.Middleware, stubToAny)
	putSlice(m, "plugins", bp.Plugins, stubToAny)
	putSlice(m, "helpers", bp.Helpers, stubToAny)
	return m
}

func seedEntityToAny(s appspec.AppSpecSeedEntity) any {
	sm := map[string]any{"entity": s.Entity}
	putInt(sm, "count", s.Count)
	if len(s.Weights) > 0 {
		w := make(map[string]any, len(s.Weights))
		for col, vals := range s.Weights {
			vw := make(map[string]any, len(vals))
			for val, weight := range vals {
				vw[val] = weight
			}
			w[col] = vw
		}
		sm["weights"] = w
	}
	putSlice(sm, "rows", s.Rows, func(r map[string]any) any { return anyMap(r) })
	return sm
}

func stubToAny(s appspec.AppSpecNamedStub) any {
	if s.Description == "" {
		return s.Name
	}
	return map[string]any{"name": s.Name, "description": s.Description}
}

func appToMap(a appspec.AppSpecApp) map[string]any {
	m := packFields(nil, a,
		"Name", "Description", "BaseURL", "Module", "StaticDir", "OutputDir",
		"PublicOpenAPI:public_openapi", "LLMMD:llm_md", "EntityLLMMD:entity_llm_md", "LocalePrefixes",
	)
	if a.DBDriver != "" || a.DBURL != "" {
		m["db"] = packFields(nil, a, "DBDriver:driver", "DBURL:url")
	}
	if a.APIPrefix != "api" {
		m["api_prefix"] = a.APIPrefix
	}
	if len(a.Theme) > 0 || len(a.ThemeDark) > 0 {
		m["theme"] = freeze.ThemeMap(a.Theme, a.ThemeDark)
	}
	if a.Auth.Enabled || a.Auth.BasePath != "" || a.Auth.JWTSecret != "" || !a.Auth.DevMode {
		auth := packFields(nil, a.Auth, "Enabled", "BasePath", "JWTSecret")
		auth["dev_mode"] = a.Auth.DevMode
		m["auth"] = auth
	}
	if a.Admin != (appspec.AppSpecAdmin{}) {
		m["admin"] = packFields(nil, a.Admin, "Enabled", "Path", "Role", "LoginPath", "SeedEmail", "SeedPassword")
	}
	if a.PWA.Enabled {
		m["pwa"] = packFields(nil, a.PWA, "Enabled", "Name", "ShortName", "Description", "StartURL", "Scope", "Display", "ThemeColor", "BackgroundColor")
	}
	return m
}

func entityToMap(e framework.EntityDeclaration) map[string]any {
	m := packFields(nil, e, "Name", "Table", "PrimaryKey", "SearchFields", "StrictInput", "Timestamps", "Properties", "Renames")
	if e.Scope != nil {
		m["scope"] = packFields(nil, e.Scope, "SoftDelete", "MultiTenant", "TenantField", "OwnerField", "CrossOwnerRead")
	}
	if e.Exposure != nil {
		m["exposure"] = exposureToMap(e.Exposure)
	}
	if e.Display != nil {
		m["display"] = displayToMap(e.Display)
	}
	if e.States != nil {
		m["states"] = statesToMap(e.States)
	}
	if e.Pagination != nil {
		m["pagination"] = packFields(nil, e.Pagination, "CursorField", "CursorFields", "MaxListLimit")
	}
	putFieldSlice(m, "indices", e.Indices, "Name", "Columns", "Unique")
	if fields := packedFields(e); len(fields) > 0 {
		m["fields"] = fields
	}
	putSlice(m, "relations", e.Relations, relationToAny)
	return m
}

func exposureToMap(x *framework.ExposureDeclaration) map[string]any {
	exposure := packFields(nil, x, "CRUD", "MCP", "Public", "Reader")
	if x.Access != nil {
		exposure["access"] = packFields(nil, x.Access, "Read", "Create", "Update", "Delete")
	}
	if x.ReadScope != nil {
		rs := packFields(nil, x.ReadScope, "Unrestricted")
		putFieldSlice(rs, "filter", x.ReadScope.Filter, "Field", "Op", "Value", "Values")
		exposure["read_scope"] = rs
	}
	return exposure
}

func renamesToMap(renames map[string]string) map[string]any {
	rn := make(map[string]any, len(renames))
	for k, v := range renames {
		rn[k] = v
	}
	return rn
}

func packedFields(e framework.EntityDeclaration) []any {
	fields := make([]any, 0, len(e.Fields))
	for _, f := range e.Fields {
		if e.Scope != nil && e.Scope.OwnerField != "" && f.Name == e.Scope.OwnerField && f.Hidden {
			continue
		}
		fields = append(fields, fieldToMap(f))
	}
	return fields
}

func relationToAny(r framework.Relation) any {
	rm := packFields(nil, r, "Name", "Entity", "Through", "LocalKey", "ForeignKeyTarget", "OnDelete", "CascadeWrite", "Hidden")
	putStr(rm, "type", appgen.RelationKindFor(r.Type).Yaml)
	if len(r.ForeignKey) == 1 {
		putStr(rm, "foreign_key", r.ForeignKey[0])
	} else {
		putStrs(rm, "foreign_key", r.ForeignKey)
	}
	return rm
}

func fieldToMap(f framework.FieldDeclaration) map[string]any {
	return packFields(nil, f,
		"Name", "Type", "Required", "Unique", "Default", "Max", "Min",
		"Pattern", "Values", "To", "Many", "AutoGenerate", "ReadOnly", "Hidden", "NoQuery",
	)
}

func screenToMap(s appspec.AppSpecScreen) map[string]any {
	m := packFields(nil, s, "Name", "Route", "Title", "Description", "Type", "Layout")
	if s.Access.Auth || s.Access.Role != "" {
		m["access"] = packFields(nil, s.Access, "Auth", "Role")
	}
	putSlice(m, "body", s.Body, func(b appspec.AppSpecBlock) any { return blockToMap(b) })
	return m
}

func blockToMap(b appspec.AppSpecBlock) map[string]any {
	m := packFields(nil, b,
		"Kind", "Type", "Text", "Level", "Entity", "Fields", "Limit",
		"Create", "Bulk", "Filter", "EmptyText", "Class", "Href", "Mode", "Island", "Widget", "Props",
	)
	putSlice(m, "children", b.Children, func(c appspec.AppSpecBlock) any { return blockToMap(c) })
	putFieldSlice(m, "actions", b.Actions, "Name", "Event", "ClientJS")
	return m
}

func navItemToAny(n appspec.AppSpecNavItem) any {
	nm := packFields(nil, n, "Label", "Href", "Icon", "Role")
	putSlice(nm, "items", n.Items, navItemToAny)
	return nm
}

func displayToMap(d *fwentity.DisplayConfig) map[string]any {
	m := packFields(nil, d, "Singular", "Plural", "TitleFields", "Description", "Columns", "Facets", "PageSizes", "NoDuplicate", "NoBulk")
	if d.Nav != nil {
		m["nav"] = packFields(nil, d.Nav, "Group", "Icon", "Order", "Hide", "HideCount")
	}
	putFieldSlice(m, "views", d.Views, "Key", "Label", "Where", "Sort", "As", "Default")
	if d.Form != nil && (len(d.Form.Main) > 0 || len(d.Form.Side) > 0) {
		form := map[string]any{}
		putSlice(form, "main", d.Form.Main, formItemToAny)
		putSlice(form, "side", d.Form.Side, formItemToAny)
		m["form"] = form
	}
	if d.Card != nil {
		m["card"] = packFields(nil, d.Card, "Title", "Subtitle", "Badge", "Meta")
	}
	if len(d.Fields) > 0 {
		fields := make(map[string]any, len(d.Fields))
		for name, h := range d.Fields {
			fields[name] = packFields(nil, h, "Label", "Help", "Placeholder", "Locked", "Omit", "ShowWhen", "Input")
		}
		m["fields"] = fields
	}
	return m
}

func formItemToAny(it fwentity.FormItem) any {
	switch {
	case it.Field != "":
		return it.Field
	case len(it.Row) > 0:
		return map[string]any{"row": strsToAny(it.Row)}
	default:
		im := packFields(nil, it, "Section", "Help", "Collapsed")
		putSlice(im, "items", it.Items, formItemToAny)
		return im
	}
}

func strsToAny(values []string) []any {
	return mapSlice(values, func(v string) any { return v })
}

func endpointToMap(e settings.Endpoint) map[string]any {
	m := packFields(nil, e, "Name", "Entity", "Method", "Path", "Handler", "Description", "MCP", "Public")
	if h := e.Hints; h != (settings.EndpointHints{}) {
		hm := packFields(nil, h, "Title")
		for _, hint := range []struct {
			key string
			v   settings.Hint
		}{{"read_only", h.ReadOnly}, {"destructive", h.Destructive}, {"idempotent", h.Idempotent}, {"open_world", h.OpenWorld}} {
			if hint.v != settings.HintUnset {
				hm[hint.key] = hint.v == settings.HintTrue
			}
		}
		m["hints"] = hm
	}
	return m
}

func statesToMap(st *fwentity.StatesConfig) map[string]any {
	m := packFields(nil, st, "Field", "Initial", "Advisory")
	putFieldSlice(m, "transitions", st.Transitions, "Key", "Label", "From", "To", "Stamp", "Variant", "Permission", "System")
	return m
}

func packFields(m map[string]any, s any, fields ...string) map[string]any {
	if m == nil {
		m = map[string]any{}
	}
	rv := reflect.ValueOf(s)
	if rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return m
		}
		rv = rv.Elem()
	}
	for _, spec := range fields {
		goName, key, hasAlias := strings.Cut(spec, ":")
		if !hasAlias {
			key = appspec.ToSnakeCase(goName)
		}
		if v, ok := packedValue(rv.FieldByName(goName)); ok {
			m[key] = v
		}
	}
	return m
}

func packedValue(fv reflect.Value) (any, bool) {
	switch fv.Kind() {
	case reflect.String:
		return fv.String(), fv.String() != ""
	case reflect.Bool:
		return true, fv.Bool()
	case reflect.Int, reflect.Int64:
		return fv.Int(), fv.Int() != 0
	case reflect.Pointer:
		if fv.IsNil() {
			return nil, false
		}
		return fv.Elem().Interface(), true
	case reflect.Interface:
		return fv.Interface(), !fv.IsNil()
	case reflect.Slice, reflect.Map:
		return packCollection(fv)
	}
	return nil, false
}

func packCollection(fv reflect.Value) (any, bool) {
	if fv.Len() == 0 {
		return nil, false
	}
	switch v := fv.Interface().(type) {
	case []string:
		return strsToAny(v), true
	case []int:
		return mapSlice(v, func(n int) any { return n }), true
	case map[string]any:
		return anyMap(v), true
	case map[string]string:
		return renamesToMap(v), true
	}
	return nil, false
}

func mapSlice[T any](items []T, fn func(T) any) []any {
	out := make([]any, len(items))
	for i, item := range items {
		out[i] = fn(item)
	}
	return out
}

func putSlice[T any](m map[string]any, key string, items []T, fn func(T) any) {
	if len(items) > 0 {
		m[key] = mapSlice(items, fn)
	}
}

func putFieldSlice[T any](m map[string]any, key string, items []T, fields ...string) {
	if len(items) > 0 {
		m[key] = mapSlice(items, func(item T) any { return packFields(nil, item, fields...) })
	}
}

func anyMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func putStr(m map[string]any, k, v string) {
	if v != "" {
		m[k] = v
	}
}

func putBool(m map[string]any, k string, v bool) {
	if v {
		m[k] = true
	}
}

func putInt(m map[string]any, k string, v int) {
	if v != 0 {
		m[k] = int64(v)
	}
}

func putStrs(m map[string]any, k string, v []string) {
	if len(v) > 0 {
		m[k] = strsToAny(v)
	}
}

func secretsInAppSpec(bp appspec.AppSpec) bool {
	return bp.App.Auth.JWTSecret != "" ||
		bp.App.Admin.SeedPassword != "" ||
		dsnredact.HasSecret(bp.App.DBURL)
}

func packAppSpec(dir string) (appspec.AppSpec, error) {
	var bp appspec.AppSpec
	app, err := packReadApp(dir)
	if err != nil {
		return bp, err
	}
	bp.App = app
	if bp.Entities, err = appgen.PackReadEntities(dir); err != nil {
		return bp, err
	}
	withoutDescription := bp
	withoutDescription.App.Description = ""
	if bp.App.Description == appgen.AppSpecSiteDescription(withoutDescription) {
		bp.App.Description = ""
	}
	if bp.Screens, err = packReadScreens(dir); err != nil {
		return bp, err
	}
	read := bp
	bp.Screens = slices.DeleteFunc(slices.Clone(bp.Screens), func(s appspec.AppSpecScreen) bool {
		return appspec.IsSynthesizedLoginScreen(read, s)
	})
	packReconcileAppHome(bp.Screens, packReadAppHome(dir))
	packResolveOmits(bp)
	packFoldRecordKeys(bp)
	if bp.Nav, err = packReadNav(dir); err != nil {
		return bp, err
	}
	seedEntities := make(map[string]framework.EntityDeclaration, len(bp.Entities))
	for _, d := range bp.Entities {
		seedEntities[d.Name] = d
	}
	if bp.Seed, err = packReadSeed(dir, seedEntities); err != nil {
		return bp, err
	}
	if err = packReadStubs(dir, &bp); err != nil {
		return bp, err
	}
	if bp.Endpoints, _, err = appgen.ExistingEndpoints(dir); err != nil {
		return bp, err
	}
	return bp, nil
}

const packOmitProp = "\x00omit"

func packResolveOmits(bp appspec.AppSpec) {
	fieldsOf := map[string][]framework.FieldDeclaration{}
	for _, d := range bp.Entities {
		fieldsOf[d.Name] = d.Fields
	}
	for i := range bp.Screens {
		resolveBlockOmits(bp.Screens[i].Body, fieldsOf)
	}
}

func resolveBlockOmits(blocks []appspec.AppSpecBlock, fieldsOf map[string][]framework.FieldDeclaration) {
	for i := range blocks {
		b := &blocks[i]
		if omit, ok := b.Props[packOmitProp].([]string); ok {
			delete(b.Props, packOmitProp)
			if len(b.Props) == 0 {
				b.Props = nil
			}
			for _, f := range fieldsOf[b.Entity] {
				if !slices.Contains(omit, f.Name) {
					b.Fields = append(b.Fields, f.Name)
				}
			}
		}
		resolveBlockOmits(b.Children, fieldsOf)
	}
}

func packFoldRecordKeys(bp appspec.AppSpec) {
	for i := range bp.Screens {
		s := &bp.Screens[i]
		keys := appspec.ScreenRecordKeys(bp, *s)
		if keys == nil {
			continue
		}
		run := "/{" + strings.Join(keys, "}/{") + "}"
		if j := strings.Index(s.Route+"/", run+"/"); j >= 0 {
			s.Route = s.Route[:j] + "/{id}" + s.Route[j+len(run):]
		}
	}
}

const packUsage = "Usage: gofastr pack [app-dir] [-o out.yml]"

type packArgs struct {
	dir  string
	out  string
	help bool
}

// AppDir returns the project directory for a pack invocation.
func AppDir(args []string) (string, error) {
	opts, err := parsePackArgs(args)
	return opts.dir, err
}

func parsePackArgs(args []string) (packArgs, error) {
	var opts packArgs
	for i := 0; i < len(args); i++ {
		if args[i] == "-h" || args[i] == "--help" {
			return packArgs{help: true}, nil
		}
		consumed, err := applyPackArg(&opts, args, i)
		if err != nil {
			return packArgs{}, err
		}
		i += consumed
	}
	if opts.dir == "" {
		opts.dir = "."
	}
	return opts, nil
}

func applyPackArg(opts *packArgs, args []string, i int) (int, error) {
	arg := args[i]
	if arg == "-o" || arg == "--out" {
		if i+1 >= len(args) || args[i+1] == "" || strings.HasPrefix(args[i+1], "-") {
			return 0, fmt.Errorf("%s needs a file name", arg)
		}
		opts.out = args[i+1]
		return 1, nil
	}
	if name, value, ok := strings.Cut(arg, "="); ok && (name == "-o" || name == "--out") {
		if value == "" {
			return 0, fmt.Errorf("%s needs a file name", name)
		}
		opts.out = value
		return 0, nil
	}
	if strings.HasPrefix(arg, "-") {
		return 0, fmt.Errorf("unknown flag %s (%s)", arg, packUsage)
	}
	if opts.dir != "" {
		return 0, fmt.Errorf("expected at most one app directory (%s)", packUsage)
	}
	if arg == "" {
		return 0, fmt.Errorf("app directory must not be empty (%s)", packUsage)
	}
	opts.dir = arg
	return 0, nil
}

// RunPack reconstructs a best-effort app spec from a generated app's Go source.
func RunPack(args []string) {
	opts, err := parsePackArgs(args)
	if err != nil {
		cli.UsageFail("pack: %v", err)
		return
	}
	if opts.help {
		cli.Info(packUsage)
		cli.Info("Reconstructs a best-effort gofastr.yml from a generated app's Go source")
		cli.Info("(entities, app config, theme, screens, nav, seed). Lossy: not a round-trip")
		cli.Info("inverse of `gofastr generate`; hand-written handlers/hooks/business logic")
		cli.Info("are not recovered. Pack is one-way by policy (see primitives/northstars/architecture.yml).")
		cli.Info("Pack then regenerates from the packed spec and checks the Go files at the")
		cli.Info("app root and directly under entities/ (tests aside): it names each one it")
		cli.Info("does not reproduce, could not read, or left out as hand-written.")
		return
	}
	dir, out := opts.dir, opts.out
	toStderr := out == ""
	bp, err := packAppSpec(dir)
	if err != nil {
		packFail(toStderr, "pack: %v", err)
		return
	}
	yml, err := encodeAppSpecYAML(bp)
	if err != nil {
		packFail(toStderr, "pack: %v", err)
		return
	}
	decoded, err := decodeAppSpecString(yml)
	if err != nil {
		packFail(toStderr, "pack: could not decode the packed YAML: %v", err)
		return
	}
	if bp.App.Admin.SeedEmail != "" && bp.App.Admin.SeedPassword == "" {
		packNote(toStderr, "pack: the app seeds admin %s, but %s holds no ADMIN_SEED_PASSWORD, so the packed spec seeds no admin; add seed_password under app.admin before generating from it", bp.App.Admin.SeedEmail, filepath.Join(dir, ".env"))
	}
	if c, err := checkPack(dir, decoded); err != nil {
		packNote(toStderr, "pack: could not check the packed spec against %s: %v", dir, err)
	} else {
		reportPackCheck(c, toStderr)
	}
	if secretsInAppSpec(bp) {
		packNote(toStderr, "pack: output contains secrets recovered from .env (jwt_secret, seed_password, db.url): do NOT commit it")
	}
	if out == "" {
		cli.Print(yml)
		return
	}
	if err := writeSecretFile(out, yml); err != nil {
		cli.Fail("pack: write %s: %v", out, err)
		cli.OsExit(1)
		return
	}
	cli.Success("Packed %s → %s (%d entities, %d screens)", dir, out, len(bp.Entities), len(bp.Screens))
}

func writeSecretFile(path, content string) error {
	return fileperm.ReplaceOwnerOnly(path, []byte(content))
}

func invalidUTF8At(v reflect.Value, path string) string {
	switch v.Kind() {
	case reflect.String:
		if !utf8.ValidString(v.String()) {
			return path
		}
	case reflect.Interface, reflect.Pointer:
		if !v.IsNil() {
			return invalidUTF8At(v.Elem(), path)
		}
	case reflect.Slice, reflect.Array:
		return invalidUTF8Slice(v, path)
	case reflect.Map:
		return invalidUTF8Map(v, path)
	case reflect.Struct:
		return invalidUTF8Struct(v, path)
	}
	return ""
}

func invalidUTF8Slice(v reflect.Value, path string) string {
	for i := range v.Len() {
		if at := invalidUTF8At(v.Index(i), fmt.Sprintf("%s[%d]", path, i)); at != "" {
			return at
		}
	}
	return ""
}

func invalidUTF8Map(v reflect.Value, path string) string {
	keys := v.MapKeys()
	slices.SortFunc(keys, func(a, b reflect.Value) int { return strings.Compare(fmt.Sprint(a), fmt.Sprint(b)) })
	for _, k := range keys {
		kp := fmt.Sprintf("%s.%v", path, k)
		if at := invalidUTF8At(k, kp); at != "" {
			return at
		}
		if at := invalidUTF8At(v.MapIndex(k), kp); at != "" {
			return at
		}
	}
	return ""
}

func invalidUTF8Struct(v reflect.Value, path string) string {
	for i := range v.NumField() {
		if at := invalidUTF8At(v.Field(i), path+"."+v.Type().Field(i).Name); at != "" {
			return at
		}
	}
	return ""
}
