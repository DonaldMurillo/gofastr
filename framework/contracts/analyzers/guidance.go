package analyzers

import (
	"fmt"
	"go/ast"
	"strings"

	"github.com/DonaldMurillo/gofastr/codegen"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

func init() {
	contracts.Register(&contracts.Analyzer{
		Name: "guidance",
		Doc:  "Hand-rolled code where a framework primitive already exists.",
		Rules: []string{
			contracts.RuleHandrolledCRUD,
			contracts.RuleHandrolledBattery,
			contracts.RuleRawSQLOverRepo,
		},
		Run: runGuidance,
	})
}

func runGuidance(p *contracts.Pass) ([]contracts.Diagnostic, error) {
	out := handrolledCRUD(p)
	out = append(out, handrolledBattery(p)...)
	out = append(out, rawSQLOverRepo(p)...)
	return out, nil
}

type routeResource struct {
	verbs map[string]bool
	first Route
}

func collectRouteResources(routes []Route) (map[string]*routeResource, []string) {
	byResource := map[string]*routeResource{}
	var order []string
	for _, r := range routes {
		collection := collectionPath(r.Pattern)
		if collection == "" {
			continue
		}
		res, ok := byResource[collection]
		if !ok {
			res = &routeResource{verbs: map[string]bool{}, first: r}
			byResource[collection] = res
			order = append(order, collection)
		}
		res.verbs[strings.ToUpper(r.Method)] = true
	}
	return byResource, order
}

func countCRUDVerbs(verbs map[string]bool) int {
	n := 0
	for _, v := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
		if verbs[v] {
			n++
		}
	}
	return n
}

func handrolledCRUD(p *contracts.Pass) []contracts.Diagnostic {
	table := Routes(p)
	if !table.Registered {
		return nil
	}
	declared := map[string]bool{}
	for _, e := range Entities(p) {
		declared[strings.ToLower(e.Name)] = true
	}
	byResource, order := collectRouteResources(table.Routes)
	var out []contracts.Diagnostic
	for _, collection := range order {
		res := byResource[collection]
		if countCRUDVerbs(res.verbs) < 3 {
			continue
		}
		name := strings.Trim(collection, "/")
		if i := strings.LastIndex(name, "/"); i >= 0 {
			name = name[i+1:]
		}
		if declared[strings.ToLower(name)] {
			continue
		}
		verbs := sortedKeys(res.verbs)
		d := diag(p, contracts.RuleHandrolledCRUD, res.first.File, res.first.Pos, fmt.Sprintf(
			"%s has hand-written %s handlers and no declared entity", collection, strings.Join(verbs, "/")))
		d.Suggestion = fmt.Sprintf(
			"declare the entity: app.Entity(%q, …) mounts the same surface plus filtering, pagination, includes, OpenAPI, and MCP tools", name)
		d.Evidence = map[string]string{"collection": collection, "methods": strings.Join(verbs, ",")}
		out = append(out, d)
	}
	return out
}

func collectionPath(pattern string) string {
	segments := strings.Split(strings.Trim(pattern, "/"), "/")
	if len(segments) == 0 || segments[0] == "" {
		return ""
	}
	for len(segments) > 0 && (strings.HasPrefix(segments[len(segments)-1], "{") || strings.HasPrefix(segments[len(segments)-1], ":")) {
		segments = segments[:len(segments)-1]
	}
	if len(segments) == 0 {
		return ""
	}
	joined := "/" + strings.Join(segments, "/")
	for _, reserved := range []string{"/__gofastr", "/mcp", "/health", "/metrics", "/.well-known"} {
		if strings.HasPrefix(joined, reserved) {
			return ""
		}
	}
	return joined
}

var batterySignals = []struct {
	Imports []string
	Battery string
	What    string
}{
	{[]string{"net/smtp"}, "battery/email", "transactional email"},
	{[]string{"golang.org/x/crypto/bcrypt", "golang.org/x/crypto/argon2", "golang.org/x/crypto/scrypt"}, "battery/auth", "password hashing and session management"},
	{[]string{"github.com/aws/aws-sdk-go-v2/service/s3", "github.com/minio/minio-go/v7"}, "battery/storage", "file storage with signed URLs"},
	{[]string{"github.com/robfig/cron", "github.com/robfig/cron/v3", "github.com/go-co-op/gocron"}, "framework/cron", "scheduled jobs"},
}

func handrolledBattery(p *contracts.Pass) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	for _, f := range p.AppFiles() {
		if strings.HasPrefix(f.Rel, "battery/") || strings.HasPrefix(f.Rel, "framework/") {
			continue
		}
		file, ok := p.AST(f.Rel)
		if !ok {
			continue
		}
		for _, signal := range batterySignals {
			if !importsAny(file, signal.Imports...) || importsAny(file, signal.Battery) || unmountedCopyOf(p, f.Rel, signal.Battery) {
				continue
			}
			d := diag(p, contracts.RuleHandrolledBattery, f.Rel, file.Pos(), fmt.Sprintf(
				"this file implements %s directly: %s already provides it", signal.What, signal.Battery))
			d.Suggestion = fmt.Sprintf("register %s and keep the custom parts in a hook", signal.Battery)
			d.Evidence = map[string]string{"battery": signal.Battery, "subsystem": signal.What}
			out = append(out, d)
		}
	}
	return out
}

func unmountedCopyOf(p *contracts.Pass, rel, pkg string) bool {
	src, ok := p.Source(rel)
	if !ok {
		return false
	}
	m, _, ok := codegen.ReadMarker(rel, string(src))
	root := "github.com/DonaldMurillo/gofastr/" + pkg
	return ok && m.Generator == "unmount" && (m.Source == root || strings.HasPrefix(m.Source, root+"/"))
}

func rawSQLOverRepo(p *contracts.Pass) []contracts.Diagnostic {
	entities := Entities(p)
	if len(entities) == 0 {
		return nil
	}
	tables := map[string]string{}
	for _, e := range entities {
		tables[strings.ToLower(e.Name)] = e.Name
	}
	var out []contracts.Diagnostic
	for _, f := range p.AppFiles() {
		if file, ok := p.AST(f.Rel); ok {
			out = append(out, rawSQLOverRepoFile(p, f.Rel, file, tables)...)
		}
	}
	return out
}

func rawSQLOverRepoFile(p *contracts.Pass, rel string, file *ast.File, tables map[string]string) []contracts.Diagnostic {
	lines := p.Lines(rel)
	comments := legacyCommentLines(p.FileSet(), file)
	var out []contracts.Diagnostic
	ast.Inspect(file, func(n ast.Node) bool {
		if d, ok := rawSQLCallDiag(p, rel, n, lines, comments, tables); ok {
			out = append(out, d)
		}
		return true
	})
	return out
}

func rawSQLCallDiag(p *contracts.Pass, rel string, n ast.Node, lines []string, comments map[int][]string, tables map[string]string) (contracts.Diagnostic, bool) {
	recv, method, call, ok := selectorCall(n)
	if !ok || !queryMethods[method] || len(call.Args) == 0 {
		return contracts.Diagnostic{}, false
	}
	for _, arg := range call.Args {
		sql, litOK := stringLit(arg)
		if !litOK {
			continue
		}
		table := tableInStatement(sql, tables)
		if table == "" {
			continue
		}
		if hasLegacyAnnotation(lines, comments, p.Position(call.Pos()).Line, "safe-sql:", "reporting-query:") {
			return contracts.Diagnostic{}, false
		}
		d := diag(p, contracts.RuleRawSQLOverRepo, rel, call.Pos(), fmt.Sprintf(
			"raw %s against %q, which is a declared entity: the entity's scoping does not apply here", method, table))
		d.Evidence = map[string]string{"table": table, "receiver": exprText(recv)}
		return d, true
	}
	return contracts.Diagnostic{}, false
}

func tableInStatement(sql string, tables map[string]string) string {
	fields := strings.FieldsFunc(strings.ToLower(sql), func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '(' || r == ')' || r == ',' || r == ';'
	})
	for i, word := range fields {
		switch word {
		case "from", "into", "update", "join":
			if i+1 < len(fields) {
				if name, ok := tables[strings.Trim(fields[i+1], `"'`+"`")]; ok {
					return name
				}
			}
		}
	}
	return ""
}
