package analyzers

import (
	"fmt"
	"go/ast"
	"sort"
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
	var out []contracts.Diagnostic
	out = append(out, handrolledCRUD(p)...)
	out = append(out, handrolledBattery(p)...)
	out = append(out, rawSQLOverRepo(p)...)
	return out, nil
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

	type resource struct {
		verbs map[string]bool
		first Route
	}
	byResource := map[string]*resource{}
	var order []string
	for _, r := range table.Routes {
		collection := collectionPath(r.Pattern)
		if collection == "" {
			continue
		}
		res, ok := byResource[collection]
		if !ok {
			res = &resource{verbs: map[string]bool{}, first: r}
			byResource[collection] = res
			order = append(order, collection)
		}
		res.verbs[strings.ToUpper(r.Method)] = true
	}

	var out []contracts.Diagnostic
	for _, collection := range order {
		res := byResource[collection]
		crud := 0
		for _, verb := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
			if res.verbs[verb] {
				crud++
			}
		}
		if crud < 3 {
			continue
		}
		name := strings.Trim(collection, "/")
		if i := strings.LastIndex(name, "/"); i >= 0 {
			name = name[i+1:]
		}
		if declared[strings.ToLower(name)] {
			continue
		}
		verbs := make([]string, 0, len(res.verbs))
		for v := range res.verbs {
			verbs = append(verbs, v)
		}
		sort.Strings(verbs)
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
	for len(segments) > 0 {
		last := segments[len(segments)-1]
		if strings.HasPrefix(last, "{") || strings.HasPrefix(last, ":") {
			segments = segments[:len(segments)-1]
			continue
		}
		break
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
	{[]string{
		"net/smtp",
		"github.com/resend/resend-go", "github.com/resend/resend-go/v2",
		"github.com/sendgrid/sendgrid-go",
		"github.com/mailgun/mailgun-go", "github.com/mailgun/mailgun-go/v4",
		"gopkg.in/gomail.v2", "github.com/wneessen/go-mail",
	}, "battery/email", "transactional email"},
	{[]string{"golang.org/x/crypto/bcrypt", "golang.org/x/crypto/argon2", "golang.org/x/crypto/scrypt"},
		"battery/auth", "password hashing and session management"},
	{[]string{"github.com/aws/aws-sdk-go-v2/service/s3", "github.com/minio/minio-go/v7"},
		"battery/storage", "file storage with signed URLs"},
	{[]string{"github.com/robfig/cron", "github.com/robfig/cron/v3", "github.com/go-co-op/gocron"},
		"framework/cron", "scheduled jobs"},
	{[]string{"github.com/hibiken/asynq", "github.com/riverqueue/river", "github.com/RichardKnop/machinery"},
		"battery/queue", "background job queue"},
	{[]string{"github.com/svix/svix-webhooks"},
		"battery/webhook", "signed webhook delivery"},
	{[]string{"github.com/patrickmn/go-cache", "github.com/dgraph-io/ristretto", "github.com/allegro/bigcache"},
		"battery/cache", "application cache"},
	{[]string{"github.com/blevesearch/bleve", "github.com/meilisearch/meilisearch-go"},
		"battery/search", "full-text search"},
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
		out = append(out, fileBatteryDiagnostics(p, f.Rel, file)...)
	}
	return out
}

func fileBatteryDiagnostics(p *contracts.Pass, rel string, file *ast.File) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	for _, signal := range batterySignals {
		if !importsAny(file, signal.Imports...) || importsAny(file, signal.Battery) || unmountedCopyOf(p, rel, signal.Battery) {
			continue
		}
		d := diag(p, contracts.RuleHandrolledBattery, rel, file.Pos(), fmt.Sprintf(
			"this file implements %s directly: %s already provides it", signal.What, signal.Battery))
		d.Suggestion = fmt.Sprintf("register %s and keep the custom parts in a hook", signal.Battery)
		d.Evidence = map[string]string{"battery": signal.Battery, "subsystem": signal.What}
		out = append(out, d)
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
		file, ok := p.AST(f.Rel)
		if !ok {
			continue
		}
		lines := p.Lines(f.Rel)
		comments := legacyCommentLines(p.FileSet(), file)
		ast.Inspect(file, func(n ast.Node) bool {
			recv, method, call, isCall := selectorCall(n)
			if !isCall || !queryMethods[method] || len(call.Args) == 0 {
				return true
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
				pos := p.Position(call.Pos())
				if hasLegacyAnnotation(lines, comments, pos.Line, "safe-sql:", "reporting-query:") {
					return true
				}
				d := diag(p, contracts.RuleRawSQLOverRepo, f.Rel, call.Pos(), fmt.Sprintf(
					"raw %s against %q, which is a declared entity: the entity's scoping does not apply here",
					method, table))
				d.Evidence = map[string]string{"table": table, "receiver": exprText(recv)}
				out = append(out, d)
				return true
			}
			return true
		})
	}
	return out
}

func tableInStatement(sql string, tables map[string]string) string {
	fields := strings.FieldsFunc(strings.ToLower(sql), func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '(' || r == ')' || r == ',' || r == ';'
	})
	for i, word := range fields {
		switch word {
		case "from", "into", "update", "join":
			if i+1 < len(fields) {
				candidate := strings.Trim(fields[i+1], `"'`+"`")
				if name, ok := tables[candidate]; ok {
					return name
				}
			}
		}
	}
	return ""
}
