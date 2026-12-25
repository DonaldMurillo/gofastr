package crud

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/filter"
)

// LLMMDOptions controls what EntityLLMMD documents.
type LLMMDOptions struct {
	// ReadOnly documents only the routes a CrudRouteOptions{ReadOnly: true} mount serves.
	ReadOnly bool
	// Path is the full mount path; empty means "/<table>" behind the entity's Version.
	Path string
	// JSONCase selects the wire keys; a field's WireName takes precedence.
	JSONCase JSONCase
}

func llmResourcePath(ent *entity.Entity, override string) string {
	if override != "" {
		return override
	}
	if ent.Version != "" {
		return ent.Version + "/" + ent.GetTable()
	}
	return "/" + ent.GetTable()
}

// EntityLLMMD renders the markdown page describing ent's CRUD routes,
// fields, filters, includes, events and custom endpoints.
func EntityLLMMD(ent *entity.Entity, opts ...LLMMDOptions) string {
	var opt LLMMDOptions
	if len(opts) > 0 {
		opt = opts[0]
	}
	var b strings.Builder
	fields := ent.GetFields()
	wireKey := NewCrudHandler(ent, nil).WithJSONCase(opt.JSONCase).WireKey
	resourcePath := llmResourcePath(ent, opt.Path)
	keyCols := ent.KeyColumns()
	recordPath := resourcePath + KeyPath(keyCols)

	fmt.Fprintf(&b, "# %s\n\nResource: `%s`\n\n", ent.GetName(), resourcePath)
	if len(keyCols) > 1 {
		fmt.Fprintf(&b, "Records are keyed on (`%s`): a record's path takes one segment per key column, each value path-escaped, and a batch id joins the escaped values with `/`.\n\n", strings.Join(keyCols, "`, `"))
	}
	if opt.ReadOnly {
		b.WriteString("This resource is served read-only: only the list, get-by-ID and `_events` endpoints are mounted. There are no create, update, delete or batch routes.\n\n")
	}

	writeLLMMDFields(&b, ent, fields, wireKey, opt.ReadOnly)
	writeLLMMDIncludes(&b, ent)
	writeLLMMDReadEndpoints(&b, ent, resourcePath, recordPath, keyCols, fields)
	if !opt.ReadOnly {
		writeLLMMDWriteEndpoints(&b, ent, resourcePath, recordPath, keyCols, fields, wireKey)
		writeLLMMDStates(&b, ent, recordPath, fields, wireKey)
	}
	fmt.Fprintf(&b, "### GET %s/_events\n\nServer-Sent Events stream for real-time entity changes.\n\n**Event types:** `entity.created`, `entity.updated`, `entity.deleted`\n\n", resourcePath)
	writeLLMMDExtras(&b, ent, wireKey)
	return b.String()
}

func writeLLMMDFields(b *strings.Builder, ent *entity.Entity, fields []schema.Field, wireKey func(string) string, readOnly bool) {
	b.WriteString("## Fields\n\n")
	if readOnly {
		b.WriteString("| Field | Type | Notes |\n|-------|------|-------|\n")
	} else {
		b.WriteString("| Field | Type | Create | Update | Notes |\n|-------|------|--------|--------|-------|\n")
	}
	for _, f := range fields {
		if f.Hidden {
			continue
		}
		notes := llmFieldNotes(ent, f)
		if readOnly {
			fmt.Fprintf(b, "| `%s` | %s | %s |\n", wireKey(f.Name), schema.FieldTypeLabel(f.Type, false), notes)
			continue
		}
		createCol, updateCol := llmFieldMutability(f)
		fmt.Fprintf(b, "| `%s` | %s | %s | %s | %s |\n", wireKey(f.Name), schema.FieldTypeLabel(f.Type, false), createCol, updateCol, notes)
	}
	b.WriteString("\n")
}

func llmFieldNotes(ent *entity.Entity, f schema.Field) string {
	var parts []string
	if f.Unique {
		parts = append(parts, "unique")
	}
	if f.Default != nil {
		parts = append(parts, "default: "+sanitizeDefault(f.Default))
	}
	if len(f.Values) > 0 {
		escaped := make([]string, len(f.Values))
		for i, v := range f.Values {
			escaped[i] = strings.ReplaceAll(v, "|", `\|`)
		}
		parts = append(parts, "values: "+strings.Join(escaped, `\|`))
	}
	if f.NoQuery {
		parts = append(parts, "not filterable/sortable")
	} else if key, ok := controlNamedKey(ent, f); ok {
		parts = append(parts, fmt.Sprintf("filter with `%s[eq]=`: a bare `%s=` is the list control", key, key))
	}
	return strings.Join(parts, ", ")
}

func llmFieldMutability(f schema.Field) (string, string) {
	if f.AutoGenerate != schema.AutoNone {
		return "auto", "auto"
	}
	if f.ReadOnly {
		return "—", "—"
	}
	if f.Required && f.Default == nil {
		return "**required**", "optional"
	}
	return "optional", "optional"
}

func writeLLMMDIncludes(b *strings.Builder, ent *entity.Entity) {
	var includable []entity.Relation
	for _, rel := range ent.Config.Relations {
		if !ent.HidesRelation(rel) {
			includable = append(includable, rel)
		}
	}
	if len(includable) == 0 {
		return
	}
	b.WriteString("## Includes\n\nUse `?include=relationName` to eager-load related data. Separate multiple with commas. Use dots for nested includes.\n\n| Name | Type | Target | Key |\n|------|------|--------|-----|\n")
	for _, rel := range includable {
		fmt.Fprintf(b, "| `%s` | %s | `%s` | `%s` |\n", rel.Name, relationTypeLabel(rel.Type), rel.Entity, strings.Join(rel.ForeignKey, ", "))
	}
	fmt.Fprintf(b, "\nExamples:\n- `?include=%s`\n", includable[0].Name)
	if len(includable) > 1 {
		fmt.Fprintf(b, "- `?include=%s,%s`\n", includable[0].Name, includable[1].Name)
	}
	for _, rel := range includable {
		if rel.Type == entity.RelHasMany || rel.Type == entity.RelManyToMany {
			fmt.Fprintf(b, "- `?include=%s(status=published)`: scoped eager-load\n", rel.Name)
			break
		}
	}
	b.WriteString("\n")
}

func writeLLMMDReadEndpoints(b *strings.Builder, ent *entity.Entity, resourcePath, recordPath string, keyCols []string, fields []schema.Field) {
	defLimit, maxLimit := ListLimits(ent.Config.Pagination.MaxListLimit)
	fmt.Fprintf(b, "## Endpoints\n\n### GET %s\n\nList records with optional filtering, sorting, and pagination.\n\n**Query parameters:**\n\n| Parameter | Type | Description |\n|-----------|------|-------------|\n| `page` | integer | Page number (offset mode, default 1) |\n| `limit` | integer | Items per page (default %d, max %d) |\n| `per_page` | integer | Alias for `limit`; `limit` wins when both are sent (same default %d, max %d) |\n| `offset` | integer | Rows to skip, replacing the page-derived skip (offset mode only; refused past %d rows) |\n| `sort` | string | Sort field (prefix with `-` for descending, e.g. `-created_at`) |\n| `cursor` | string | Opaque cursor for keyset pagination. Presence switches to cursor mode. |\n| `direction` | string | Cursor walk direction: `forward` (default) or `backward` |\n| `include` | string | Comma-separated relations to eager-load |\n\n",
		resourcePath, defLimit, maxLimit, defLimit, maxLimit, maxLimit*1000)

	writeLLMMDFilterOps(b, fields)
	b.WriteString("**Offset response:**\n```json\n{\n  \"data\": [...],\n  \"total\": 42,\n  \"page\": 1,\n  \"perPage\": 20,\n  \"totalPages\": 3\n}\n```\n\n**Cursor response** (when `?cursor=` is present):\n```json\n{\n  \"data\": [...],\n  \"cursor\": \"opaque-string-for-next-page\",\n  \"hasMore\": true\n}\n```\n\n")

	fmt.Fprintf(b, "### GET %s\n\nRetrieve a single record by ID.\n\n| Parameter | Location | Description |\n|-----------|----------|-------------|\n", recordPath)
	if len(keyCols) > 1 {
		for i, c := range keyCols {
			fmt.Fprintf(b, "| `%s` | path | Primary-key column %d of %d |\n", c, i+1, len(keyCols))
		}
	} else {
		b.WriteString("| `id` | path | Record primary key |\n")
	}
	b.WriteString("| `include` | query | Comma-separated relations to eager-load |\n\n**Response:** `200` with `{\"data\": { ... }}`.\n**Error:** `404` if not found.\n\n")
}

func writeLLMMDFilterOps(b *strings.Builder, fields []schema.Field) {
	var visible []schema.Field
	for _, f := range fields {
		if !f.Hidden && !f.NoQuery {
			visible = append(visible, f)
		}
	}
	if len(visible) == 0 {
		return
	}
	b.WriteString("**Filter operators** (append one to a filterable field; the parser refuses it on a type it does not suit, with a 400):\n\n| Suffix | Operator | Applies to | Example |\n|--------|----------|------------|----------|\n")
	spell := filter.SpellerFor(fields)
	writeLLMOpRow(b, "", filter.OpEq, filterOpLabel(filter.OpEq), llmOpSample(filter.OpEq), visible, spell)
	for _, s := range filter.FilterSuffixes {
		writeLLMOpRow(b, s.Suffix, s.Op, filterOpLabel(s.Op), llmOpSample(s.Op), visible, spell)
	}
	b.WriteString("\nOr name the operator by word in brackets after the whole field name: `?<field>[op]=value`, op one of `eq`, `ne`, `gt`, `gte`, `lt`, `lte`, `like`, `in`.\n")
	writeLLMAmbiguousKeys(b, fields, spell)
	b.WriteString("\n")
}

func writeLLMMDWriteEndpoints(b *strings.Builder, ent *entity.Entity, resourcePath, recordPath string, keyCols []string, fields []schema.Field, wireKey func(string) string) {
	var sampleLines []string
	for _, f := range fields {
		if f.AutoGenerate == schema.AutoNone && !f.ReadOnly && !f.Hidden {
			key, _ := json.Marshal(wireKey(f.Name))
			sampleLines = append(sampleLines, fmt.Sprintf("  %s: \"<value>\"", key))
		}
	}
	fmt.Fprintf(b, "### POST %s\n\nCreate a new record.\n\n**Request body:** JSON object with writable fields.\n```json\n{\n%s\n}\n```\n**Response:** `201` with `{\"data\": { ... }}`.\n**Error:** `400` with validation errors.\n\n", resourcePath, strings.Join(sampleLines, ",\n"))
	fmt.Fprintf(b, "### PUT %s\n\nUpdate an existing record.\n\n**Request body:** JSON object with fields to update.\n**Response:** `200` with `{\"data\": { ... }}`.\n**Error:** `400` validation errors, `404` not found.\n\n", recordPath)
	fmt.Fprintf(b, "### PATCH %s\n\nSparsely update an existing record. Only fields present in the JSON body are validated and changed.\n\n**Request body:** JSON object with one or more fields to update.\n**Response:** `200` with `{\"data\": { ... }}`.\n**Error:** `400` validation errors, `404` not found.\n\n", recordPath)
	fmt.Fprintf(b, "### DELETE %s\n\nDelete a record.\n\n", recordPath)
	if ent.Config.Scope.SoftDelete {
		fmt.Fprintf(b, "**Note:** This entity uses soft-delete: sets `%s` instead of removing the row.\n\n", wireKey("deleted_at"))
	}
	b.WriteString("**Response:** `204` No Content.\n**Error:** `404` not found.\n\n")

	wireKeyCols, itemKeys := make([]string, len(keyCols)), make([]string, len(keyCols))
	for i, c := range keyCols {
		wk := wireKey(c)
		wireKeyCols[i] = wk
		itemKeys[i] = fmt.Sprintf("%q: \"...\"", wk)
	}
	fmt.Fprintf(b, "### POST %s/_batch\n\nBatch create (atomic, all-or-nothing).\n\n```json\n{\n  \"items\": [ { ... }, { ... } ]\n}\n```\nMaximum %d items per batch.\n\n### PATCH %s/_batch\n\nBatch update (atomic). Each item must include `%s` plus fields to update.\n\n```json\n{\n  \"items\": [ {%s, \"...\": \"...\"} ]\n}\n```\n\n### DELETE %s/_batch\n\nBatch delete (atomic).\n\n```json\n{\n  \"ids\": [ \"id1\", \"id2\" ]\n}\n```\n\n**Batch response** (200 committed, 400 rolled back):\n```json\n{\n  \"committed\": true,\n  \"results\": [\n    { \"index\": 0, \"data\": { ... } },\n    { \"index\": 1, \"error\": \"validation: ...\", \"fields\": { \"name\": [\"is required\"] } }\n  ]\n}\n```\n\n",
		resourcePath, MaxBatchSize, resourcePath, strings.Join(wireKeyCols, "`, `"), strings.Join(itemKeys, ", "), resourcePath)
}

func writeLLMMDStates(b *strings.Builder, ent *entity.Entity, recordPath string, fields []schema.Field, wireKey func(string) string) {
	st := ent.Config.States
	routable := RoutableTransitions(st)
	if st == nil || len(routable) == 0 {
		return
	}
	fmt.Fprintf(b, "## States\n\n`%s` starts at one of: %s.\n\n| Move | Route | From → To | Stamp |\n|------|-------|-----------|-------|\n", wireKey(st.Field), quoteValues(st.InitialValues(fields)))
	for _, t := range routable {
		move, stamp := "`"+t.Key+"`", "—"
		if t.Label != "" {
			move += " (" + t.Label + ")"
		}
		if t.Stamp != "" {
			stamp = "`" + wireKey(t.Stamp) + "`"
		}
		fmt.Fprintf(b, "| %s | `POST %s/transitions/%s` | `%s` → `%s` | %s |\n", move, recordPath, t.Key, strings.Join(t.From, "`, `"), t.To, stamp)
	}
	b.WriteString("\n")
	if !st.Advisory {
		fmt.Fprintf(b, "`%s` and every stamp change only through these moves: a create may start at an initial value, and an update that sends the stored value back is not a change (any other write answers 422).\n\n", wireKey(st.Field))
	}
}

func writeLLMMDExtras(b *strings.Builder, ent *entity.Entity, wireKey func(string) string) {
	if len(ent.Config.Endpoints) > 0 {
		b.WriteString("## Custom Endpoints\n\n")
		for _, ep := range ent.Config.Endpoints {
			fmt.Fprintf(b, "### %s %s\n\n", ep.Method, ep.Path)
			if ep.Description != "" {
				b.WriteString(ep.Description + "\n\n")
			}
		}
	}
	if ent.Config.Scope.MultiTenant {
		fmt.Fprintf(b, "## Multi-tenancy\n\nAll endpoints are scoped by `%s`. The tenant context is derived from the request (middleware-injected).\n\n", wireKey(ent.Config.TenantColumn()))
	}
}

// MountInfo reports how the app mounted an entity's auto-CRUD routes.
type MountInfo struct {
	// Mounted reports whether the auto-CRUD routes are registered at all.
	Mounted bool
	// ReadOnly reports a CrudRouteOptions{ReadOnly: true} mount.
	ReadOnly bool
	// Path is the full mount path; empty derives it from the table and Version.
	Path string
}

// RegistryLLMMD renders the markdown index of every registered entity
// with routes, unfiltered: a handler serving it filters per caller through
// registryLLMMD. crudMount reports each entity's mount, nil meaning
// standard CRUD; an empty pagesIndex omits the Pages section.
func RegistryLLMMD(registry entity.Registry, appName string, crudMount func(*entity.Entity) MountInfo, pagesIndex string) string {
	return registryLLMMD(registry, appName, nil, crudMount, pagesIndex)
}

// registryLLMMD renders the index of the entities keep accepts (nil keeps all).
func registryLLMMD(registry entity.Registry, appName string, keep func(*entity.Entity) bool, crudMount func(*entity.Entity) MountInfo, pagesIndex string) string {
	var b strings.Builder
	title := appName
	if title == "" {
		title = "API"
	}
	fmt.Fprintf(&b, "# %s: API Reference\n\nAuto-generated LLM-friendly documentation for all registered resources.\n\n", title)
	entities := registry.AllSorted()
	if len(entities) == 0 {
		b.WriteString("No entities registered.\n")
		return b.String()
	}
	b.WriteString("## Resources\n\n| Resource | Base Path | Endpoints | Description |\n|----------|-----------|-----------|-------------|\n")
	for _, ent := range entities {
		if keep == nil || keep(ent) {
			writeRegistryResourceRow(&b, ent, crudMount)
		}
	}
	b.WriteString("\n")
	if pagesIndex != "" {
		fmt.Fprintf(&b, "## Pages\n\nThis site also has UI pages with their own documentation. See [%s](%s) for a full index of all screens and pages.\n\n", pagesIndex, pagesIndex)
	}
	fmt.Fprintf(&b, "## Quick Reference\n\n### Filtering\nAppend field operators as query parameters: `?status=active&created_at_gt=2024-01-01`\n\n### Sorting\nUse `?sort=field` (ascending) or `?sort=-field` (descending).\n\n### Pagination\n- **Offset:** `?page=1&limit=20`: returns `{data, total, page, perPage, totalPages}`\n- **Cursor:** `?cursor=xxx&limit=20`: returns `{data, cursor, hasMore}`\n\n### Includes\nEager-load relations: `?include=author,comments`\nNested includes: `?include=author.profile`\nScoped includes: `?include=comments(status=published)`\n\n### Batch Operations\nAll batch endpoints are atomic (all-or-nothing). Maximum batch size: %d items.\n", MaxBatchSize)
	return b.String()
}

func writeRegistryResourceRow(b *strings.Builder, ent *entity.Entity, crudMount func(*entity.Entity) MountInfo) {
	mount := MountInfo{Mounted: true}
	if crudMount != nil {
		mount = crudMount(ent)
	}
	numEndpoints := len(ent.Config.Endpoints)
	if mount.Mounted {
		if mount.ReadOnly {
			numEndpoints += 3
		} else {
			numEndpoints += 8
		}
	}
	if numEndpoints == 0 {
		return
	}
	basePath := llmResourcePath(ent, mount.Path)
	var desc []string
	if mount.ReadOnly {
		desc = append(desc, "read-only")
	}
	if ent.Config.Scope.SoftDelete {
		desc = append(desc, "soft-delete")
	}
	if ent.Config.Scope.MultiTenant {
		desc = append(desc, "multi-tenant")
	}
	label := ent.GetName()
	if mount.Mounted {
		label = fmt.Sprintf("[%s](%s/llm.md)", label, basePath)
	}
	fmt.Fprintf(b, "| %s | `%s` | %d | %s |\n", label, basePath, numEndpoints, strings.Join(desc, ", "))
}

func serveLLMMD(w http.ResponseWriter, r *http.Request, md func(context.Context) string) {
	w.Header().Set("Cache-Control", "no-store")
	if _, ok := handler.GetUser(r.Context()); !ok {
		i18n.HTTPError(w, r, http.StatusUnauthorized, i18n.StatusPhrase(http.StatusUnauthorized))
		return
	}
	body := md(r.Context())
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.Write([]byte(body))
}

// LLMMDHandler serves ent's llm.md page to an authenticated caller; any
// other gets 401.
func LLMMDHandler(ent *entity.Entity, opts ...LLMMDOptions) http.Handler {
	md := EntityLLMMD(ent, opts...)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveLLMMD(w, r, func(context.Context) string { return md })
	})
}

// LLMMDHandlerFor is [LLMMDHandler] behind the read gate of ch's List
// route, the form the CRUD routes register.
func LLMMDHandlerFor(ch *CrudHandler, opts ...LLMMDOptions) http.Handler {
	var options LLMMDOptions
	if len(opts) > 0 {
		options = opts[0]
	}
	options.JSONCase = ch.JSONCase
	docs := LLMMDHandler(ch.Entity, options)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !ch.requireScope(w, r, opRead) {
			return
		}
		docs.ServeHTTP(w, r)
	})
}

// RegistryLLMMDHandler serves the llm.md index to an authenticated caller,
// listing only the entities that caller can list.
func RegistryLLMMDHandler(registry entity.Registry, appName string, crudMount func(*entity.Entity) MountInfo, pagesIndex string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveLLMMD(w, r, func(ctx context.Context) string {
			return registryLLMMD(registry, appName, func(ent *entity.Entity) bool {
				return canListEntity(ctx, ent)
			}, crudMount, pagesIndex)
		})
	})
}

// canListEntity reports whether ctx passes the read gates of ent's List
// route other than the session check.
func canListEntity(ctx context.Context, ent *entity.Entity) bool {
	ch := &CrudHandler{Entity: ent}
	return ch.checkInProcessScope(ctx) == nil && access.ScopeAllows(ctx, access.Permission(ent.GetTable()+":read")) && ch.CanRead(ctx)
}

// sanitizeDefault renders a default value: a scalar as itself, a string cut
// to 50 runes, anything else as its type name.
func sanitizeDefault(v any) string {
	switch val := v.(type) {
	case string:
		if runes := []rune(val); len(runes) > 50 {
			return string(runes[:50]) + "…"
		}
		return val
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64, bool:
		return fmt.Sprintf("%v", val)
	default:
		return fmt.Sprintf("%T", val)
	}
}

func quoteValues(values []string) string {
	quoted := make([]string, len(values))
	for i, v := range values {
		quoted[i] = "`" + v + "`"
	}
	return strings.Join(quoted, ", ")
}

var relationTypeLabels = map[entity.RelationType]string{
	entity.RelHasOne:     "has-one",
	entity.RelHasMany:    "has-many",
	entity.RelManyToOne:  "belongs-to",
	entity.RelManyToMany: "many-to-many",
}

func relationTypeLabel(t entity.RelationType) string {
	if s, ok := relationTypeLabels[t]; ok {
		return s
	}
	return "unknown"
}

// llmOpSample is an operator's text sample value for the llm.md table;
// writeLLMOpRow retypes it for the field the example names.
func llmOpSample(op filter.FilterOp) string {
	switch op {
	case filter.OpGt, filter.OpGte, filter.OpLt, filter.OpLte:
		return "100"
	case filter.OpLike:
		return "search"
	case filter.OpIn:
		return "a,b,c"
	}
	return "active"
}

var llmTypeSamples = map[schema.FieldType][2]string{
	schema.Int:       {"100", "1,2,3"},
	schema.Float:     {"100", "1,2,3"},
	schema.Decimal:   {"100", "1,2,3"},
	schema.Relation:  {"100", "1,2,3"},
	schema.Bool:      {"true", "true,false"},
	schema.Timestamp: {"2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z,2026-02-01T00:00:00Z"},
	schema.Date:      {"2026-01-01", "2026-01-01,2026-02-01"},
}

// llmFilterSample is a sample value of type t that filter.CoerceValue accepts.
func llmFilterSample(t schema.FieldType, op filter.FilterOp, text string) string {
	pair, ok := llmTypeSamples[t]
	if !ok {
		return text
	}
	if op == filter.OpIn {
		return pair[1]
	}
	return pair[0]
}

var llmAllFieldTypes = []schema.FieldType{
	schema.String, schema.Text, schema.Int, schema.Float, schema.Decimal,
	schema.Bool, schema.Enum, schema.UUID, schema.Timestamp, schema.Date,
	schema.JSON, schema.Relation, schema.Image, schema.File,
}

// writeLLMOpRow writes op's filter-table row, its example naming the first
// visible field op suits.
func writeLLMOpRow(b *strings.Builder, suffix string, op filter.FilterOp, label, sample string, visible []schema.Field, spell filter.KeySpeller) {
	var applies []string
	for _, t := range llmAllFieldTypes {
		if filter.OpSuitsType(op, t) {
			applies = append(applies, schema.FieldTypeLabel(t, false))
		}
	}
	key := "<field>" + suffix
	for _, f := range visible {
		if filter.OpSuitsType(op, f.Type) {
			key = spell.Key(f.Name, op)
			sample = llmFilterSample(f.Type, op, sample)
			break
		}
	}
	fmt.Fprintf(b, "| `%s` | %s | %s | `%s=%s` |\n", suffix, label, strings.Join(applies, ", "), key, sample)
}

// writeLLMAmbiguousKeys gives the bracket spellings of each bare key that
// reads two ways.
func writeLLMAmbiguousKeys(b *strings.Builder, fields []schema.Field, spell filter.KeySpeller) {
	for _, f := range fields {
		if f.Hidden {
			continue
		}
		writeLLMAmbiguousKey(b, f.Name, spell)
		if f.WireName != "" && f.WireName != f.Name {
			writeLLMAmbiguousKey(b, f.WireName, spell)
		}
	}
}

func writeLLMAmbiguousKey(b *strings.Builder, name string, spell filter.KeySpeller) {
	if !filter.IsAmbiguousKey(name, spell.Named) {
		return
	}
	for _, s := range filter.FilterSuffixes {
		if base, ok := strings.CutSuffix(name, s.Suffix); ok {
			fmt.Fprintf(b, "`?%s=` reads two ways and answers 400: send `?%s=` (the `%s` field) or `?%s=` (`%s` on `%s`).\n",
				name, filter.BracketKey(name, filter.OpEq), name, filter.BracketKey(base, s.Op), s.Op, base)
			return
		}
	}
}
