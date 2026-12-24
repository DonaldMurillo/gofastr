package appgen

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
)

func appSpecSeedFieldIsDecimal(bp appspec.AppSpec, entity, field string) bool {
	for _, decl := range bp.Entities {
		if decl.Name != entity {
			continue
		}
		for _, f := range decl.Fields {
			if f.Name == field {
				return strings.EqualFold(f.Type, "decimal")
			}
		}
	}
	return false
}

func RenderAppSpecStubs(bp appspec.AppSpec) string {
	var sb strings.Builder
	sb.WriteString("package main\n\n")
	writeStubImports(&sb, bp)
	for _, item := range bp.Middleware {
		if name, ok := stubName(item); ok {
			fmt.Fprintf(&sb, "func %sMiddleware(next http.Handler) http.Handler {\n", name)
			sb.WriteString("\treturn http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {\n\t\tnext.ServeHTTP(w, r)\n\t})\n")
			sb.WriteString("}\n\n")
		}
	}
	for _, item := range bp.Plugins {
		if name, ok := stubName(item); ok {
			fmt.Fprintf(&sb, "type %sPlugin struct{}\n\n", name)
			fmt.Fprintf(&sb, "func (%sPlugin) Name() string { return %q }\n", name, item.Name)
			fmt.Fprintf(&sb, "func (%sPlugin) Init(app *framework.App) error { return nil }\n\n", name)
		}
	}
	for _, item := range bp.Helpers {
		if name, ok := stubName(item); ok {
			fmt.Fprintf(&sb, "func %s() {\n\t// TODO: implement helper %q.\n}\n\n", name, item.Name)
		}
	}
	writeHookStubs(&sb, bp.Hooks)
	if len(bp.Seed) > 0 {
		writeSeedData(&sb, bp)
	}
	return sb.String()
}

func stubName(item appspec.AppSpecNamedStub) (name string, ok bool) {
	name = appspec.ToCamelCase(item.Name)
	return name, project.IsGoIdentifier(name)
}

func writeStubImports(sb *strings.Builder, bp appspec.AppSpec) {
	stubbed := func(items []appspec.AppSpecNamedStub) bool {
		return slices.ContainsFunc(items, func(item appspec.AppSpecNamedStub) bool {
			_, ok := stubName(item)
			return ok
		})
	}
	var imports []string
	if slices.ContainsFunc(bp.Hooks, func(hook appspec.AppSpecHook) bool {
		return project.IsGoIdentifier(strings.TrimSpace(hook.Handler))
	}) {
		imports = append(imports, "context")
	}
	if stubbed(bp.Middleware) {
		imports = append(imports, "net/http")
	}
	if stubbed(bp.Plugins) {
		imports = append(imports, "github.com/DonaldMurillo/gofastr/framework")
	}
	if len(imports) == 0 {
		return
	}
	sb.WriteString("import (\n")
	for _, path := range imports {
		fmt.Fprintf(sb, "\t%q\n", path)
	}
	sb.WriteString(")\n\n")
}

func writeHookStubs(sb *strings.Builder, hooks []appspec.AppSpecHook) {
	for _, hook := range hooks {
		handler := strings.TrimSpace(hook.Handler)
		if !project.IsGoIdentifier(handler) {
			continue
		}
		fmt.Fprintf(sb, "// %s implements hook %q (entity %s, %s): %s\n",
			handler, hook.ID, hook.Entity, hook.When, appSpecCommentSafe(hook.Description))
		sb.WriteString("// Registered in main.go; returning a non-nil error aborts the operation.\n")
		fmt.Fprintf(sb, "func %s(ctx context.Context, data any) error {\n", handler)
		sb.WriteString("\t_, _ = ctx, data // TODO: implement the hook's action here.\n")
		sb.WriteString("\treturn nil\n")
		sb.WriteString("}\n\n")
	}
}

func writeSeedData(sb *strings.Builder, bp appspec.AppSpec) {
	sb.WriteString("// seedEntity is one entity's ordered seed rows.\n")
	sb.WriteString("// Rows holds every row: the Authored leading rows the\n")
	sb.WriteString("// author wrote, then the Count rows the recipe generated.\n")
	sb.WriteString("// Count, Weights and Authored carry that recipe, so\n")
	sb.WriteString("// `gofastr pack` can tell two recipes that expand to the\n")
	sb.WriteString("// same rows apart and keep count:/weights: in the packed\n")
	sb.WriteString("// app spec instead of flattening it to explicit rows.\n")
	sb.WriteString("type seedEntity struct {\n")
	sb.WriteString("\tEntity   string\n")
	sb.WriteString("\tRows     []map[string]any\n")
	sb.WriteString("\tCount    int\n")
	sb.WriteString("\tAuthored int\n")
	sb.WriteString("\tWeights  map[string]map[string]int\n")
	sb.WriteString("}\n\n")
	sb.WriteString("// seedData returns the initial seed data in declared\n")
	sb.WriteString("// order (so entities that reference others are inserted after them).\n")
	sb.WriteString("func seedData() []seedEntity {\n")
	sb.WriteString("\treturn []seedEntity{\n")
	for _, seed := range bp.Seed {
		fmt.Fprintf(sb, "\t\t{Entity: %q, Count: %d, Authored: %d,", seed.Entity, seed.Count, seed.Authored)
		if len(seed.Weights) > 0 {
			sb.WriteString(" Weights: " + appSpecSeedWeightsLiteral(seed.Weights) + ",")
		}
		sb.WriteString(" Rows: []map[string]any{\n")
		for _, row := range seed.Rows {
			sb.WriteString("\t\t\t{" + seedRowLiteral(bp, seed.Entity, row) + "},\n")
		}
		sb.WriteString("\t\t}},\n")
	}
	sb.WriteString("\t}\n}\n\n")
}

func seedRowLiteral(bp appspec.AppSpec, entity string, row map[string]any) string {
	cells := make([]string, 0, len(row))
	for _, k := range slices.Sorted(maps.Keys(row)) {
		v := row[k]
		if v != nil && appSpecSeedFieldIsDecimal(bp, entity, k) {
			v = appspec.AppSpecDecimalLiteral(v)
		}
		cells = append(cells, fmt.Sprintf("%q: %s", k, appSpecSeedGoLiteral(v)))
	}
	return strings.Join(cells, ", ")
}

func appSpecSeedGoLiteral(v any) string {
	switch val := v.(type) {
	case string:
		return fmt.Sprintf("%q", val)
	case int:
		return strconv.Itoa(val)
	case int64:
		return strconv.FormatInt(val, 10)
	case float64:
		return fmt.Sprintf("%v", val)
	case bool:
		return fmt.Sprintf("%t", val)
	case nil:
		return "nil"
	case []any:
		parts := make([]string, len(val))
		for i, item := range val {
			parts[i] = appSpecSeedGoLiteral(item)
		}
		return "[]any{" + strings.Join(parts, ", ") + "}"
	case map[string]any:
		parts := make([]string, 0, len(val))
		for _, k := range slices.Sorted(maps.Keys(val)) {
			parts = append(parts, fmt.Sprintf("%q: %s", k, appSpecSeedGoLiteral(val[k])))
		}
		return "map[string]any{" + strings.Join(parts, ", ") + "}"
	default:
		return fmt.Sprintf("nil // unsupported type %T", val)
	}
}

func appSpecSeedWeightsLiteral(w map[string]map[string]int) string {
	var parts []string
	for _, col := range slices.Sorted(maps.Keys(w)) {
		var vals []string
		for _, v := range slices.Sorted(maps.Keys(w[col])) {
			vals = append(vals, fmt.Sprintf("%q: %d", v, w[col][v]))
		}
		parts = append(parts, fmt.Sprintf("%q: {%s}", col, strings.Join(vals, ", ")))
	}
	return "map[string]map[string]int{" + strings.Join(parts, ", ") + "}"
}
