package admin

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	appui "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/browserzone"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
	"github.com/DonaldMurillo/gofastr/internal/listfilter"
)

type auditRow struct {
	ID, Entity, Op, RecordID string
	ActorID                  sql.NullString
	CreatedAt                time.Time
	Diff                     sql.NullString
}

var (
	auditOps = []string{
		"create", "update", "delete", "restore", "purge", "state_override", "bulk",
		"replay", "grant", "revoke", "assign-roles", "set-name",
		opModuleEnable, opModuleDisable, opModuleBump, opModuleRevoke,
	}
	auditFilterParams = []string{"actor", "entity", "op", "from", "to"}
	accessGrantKeys   = map[string]i18n.Phrase{
		"grant":          i18nui.AdminAuditGranted,
		"revoke":         i18nui.AdminAuditRevoked,
		"grant-refused":  i18nui.AdminAuditGrantRefused,
		"revoke-refused": i18nui.AdminAuditRevokeRefused,
	}
	bulkAuditVerbs = map[string]i18n.Phrase{
		"delete":  i18nui.AdminAuditBulkDeleted,
		"restore": i18nui.AdminAuditBulkRestored,
		"update":  i18nui.AdminAuditBulkUpdated,
	}
)

const (
	auditDayLayout = "2006-01-02"
	maxAuditActor  = 200
)

type auditFilter struct {
	actor, entity, op string
	from, to          time.Time
	hasFrom, hasTo    bool
}

func parseAuditField(raw string, valid func(string) bool, set func(string)) bool {
	if raw == "" {
		return true
	}
	if !valid(raw) {
		return false
	}
	set(raw)
	return true
}

func parseAuditDay(raw string, addDays int, target *time.Time, flag *bool) bool {
	if raw == "" {
		return true
	}
	d, err := time.Parse(auditDayLayout, raw)
	if err != nil {
		return false
	}
	*target, *flag = d.AddDate(0, 0, addDays), true
	return true
}

func (b *Battery) parseAuditFilter(q url.Values) (auditFilter, []string) {
	var f auditFilter
	var warned []string
	check := func(name string, ok bool) {
		if !ok {
			warned = append(warned, name)
		}
	}
	check("actor", parseAuditField(q.Get("actor"), func(a string) bool {
		return len(a) <= maxAuditActor && textsafe.Storable(a) && !textsafe.HasControlBytes(a)
	}, func(a string) { f.actor = a }))
	check("entity", parseAuditField(q.Get("entity"), func(e string) bool {
		_, ok := b.exposedNamed(e)
		return ok
	}, func(e string) { f.entity = e }))
	check("op", parseAuditField(q.Get("op"), func(op string) bool {
		return slices.Contains(auditOps, op)
	}, func(op string) { f.op = op }))
	check("from", parseAuditDay(q.Get("from"), 0, &f.from, &f.hasFrom))
	check("to", parseAuditDay(q.Get("to"), 1, &f.to, &f.hasTo))
	return f, warned
}

func (b *Battery) renderAudit(ctx context.Context, _ map[string]string) render.HTML {
	dropped, q := false, url.Values(nil)
	if r := appui.RequestFromContext(ctx); r != nil {
		q = r.URL.Query()
		dropped = listfilter.DroppedNarrowing(r.URL.RawQuery, func(name string) bool { return slices.Contains(auditFilterParams, name) })
	}
	page, limit := decodePage(q, b.cfg.AuditListLimit, opsMaxLimit)
	f, warned := b.parseAuditFilter(q)
	q.Del(pageParam)
	header := ui.PageHeader(ui.PageHeaderConfig{Title: i18nui.AdminAudit.Text(ctx), Subtitle: i18nui.AdminAuditSub.Text(ctx)})
	total, err := b.countAuditWhere(ctx, f)
	var rows []auditRow
	pages := 1
	if err == nil {
		pages = pageCount(total, limit)
		page = min(page, pages)
		rows, err = b.queryAuditWhere(ctx, limit, (page-1)*limit, f)
	}
	if err != nil {
		return b.loadFailed(ctx, "admin: load audit rows", i18nui.AdminAuditLoadFailed, err, []render.HTML{header}, "table", b.cfg.AuditTable)
	}
	above := []render.HTML{header, b.auditFilterForm(ctx, f)}
	if dropped {
		above = append(above, listfilter.Warning(ctx))
	}
	for _, param := range warned {
		above = append(above, callout(ui.StatusWarning, i18nui.AdminAuditBadFilter.Text(ctx, map[string]any{"param": param})))
	}
	pager := pagePager(ctx, b.cfg.PathPrefix+"/audit", q, page, pages)
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG}, append(above, b.auditTable(ctx, rows, 2, pager))...)
}

func (b *Battery) auditFilterForm(ctx context.Context, f auditFilter) render.HTML {
	entityOpts := []ui.FacetOption{{Value: "", Label: i18nui.AdminAuditAnyEntity.Text(ctx)}}
	for _, e := range b.ents {
		entityOpts = append(entityOpts, ui.FacetOption{Value: e.GetName(), Label: b.plural(ctx, e)})
	}
	opOpts := []ui.FacetOption{{Value: "", Label: i18nui.AdminAuditAnyOp.Text(ctx)}}
	for _, op := range auditOps {
		opOpts = append(opOpts, ui.FacetOption{Value: op, Label: op})
	}
	applied := 0
	for _, set := range []bool{f.actor != "", f.hasFrom, f.hasTo} {
		if set {
			applied++
		}
	}
	return ui.FilterToolbar(ui.FilterToolbarConfig{
		Action: b.cfg.PathPrefix + "/audit", Dropdown: true, Applied: applied, Ctx: ctx,
		Facets: []ui.Facet{
			{Name: "entity", Label: i18nui.AdminColEntity.Text(ctx), Options: entityOpts, Value: f.entity},
			{Name: "op", Label: i18nui.AdminColOperation.Text(ctx), Options: opOpts, Value: f.op},
		},
		Extra: []render.HTML{
			ui.TextField(ui.TextFieldConfig{Ctx: ctx, Name: "actor", Label: i18nui.AdminColActor.Text(ctx), Value: f.actor}),
			ui.DateField(ui.DateFieldConfig{Ctx: ctx, Name: "from", Label: i18nui.AdminAuditFrom.Text(ctx), Value: dayValue(f.hasFrom, f.from)}),
			ui.DateField(ui.DateFieldConfig{Ctx: ctx, Name: "to", Label: i18nui.AdminAuditTo.Text(ctx), Value: dayValue(f.hasTo, f.to.AddDate(0, 0, -1))}),
		},
	})
}

func dayValue(set bool, t time.Time) string {
	if !set {
		return ""
	}
	return t.Format(auditDayLayout)
}

func (b *Battery) queryAudit(ctx context.Context, limit int) ([]auditRow, error) {
	return b.queryAuditWhere(ctx, limit, 0, auditFilter{})
}

func (b *Battery) auditTableSQL() (string, error) {
	safe, err := query.SafeIdent(b.cfg.AuditTable)
	if err != nil {
		return "", fmt.Errorf("admin: audit table: %w", err)
	}
	return query.QuoteFolded(safe), nil
}

func (b *Battery) countAuditWhere(ctx context.Context, f auditFilter) (int, error) {
	table, err := b.auditTableSQL()
	if err != nil {
		return 0, err
	}
	where, args := auditWhere(ctx, f)
	var n int
	return n, b.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table+where, args...).Scan(&n)
}

func (b *Battery) queryAuditWhere(ctx context.Context, limit, offset int, f auditFilter) ([]auditRow, error) {
	table, err := b.auditTableSQL()
	if err != nil {
		return nil, err
	}
	where, args := auditWhere(ctx, f)
	q := `SELECT id, entity, op, record_id, actor_id, created_at, diff FROM ` + table + where +
		" ORDER BY created_at DESC, id DESC LIMIT " + strconv.Itoa(limit) + " OFFSET " + strconv.Itoa(offset)
	rows, err := b.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []auditRow
	for rows.Next() {
		var r auditRow
		if err := rows.Scan(&r.ID, &r.Entity, &r.Op, &r.RecordID, &r.ActorID, &r.CreatedAt, &r.Diff); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func auditWhere(ctx context.Context, f auditFilter) (string, []any) {
	var conds []string
	var args []any
	add := func(cond string, v any) {
		conds = append(conds, fmt.Sprintf("%s $%d", cond, len(args)+1))
		args = append(args, v)
	}
	for _, s := range []struct{ col, val string }{
		{"tenant_id =", tenant.GetTenantID(ctx)}, {"actor_id =", f.actor}, {"entity =", f.entity}, {"op =", f.op},
	} {
		if s.val != "" {
			add(s.col, s.val)
		}
	}
	if f.hasFrom {
		add("created_at >=", f.from)
	}
	if f.hasTo {
		add("created_at <", f.to)
	}
	if len(conds) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

func (b *Battery) auditTable(ctx context.Context, rows []auditRow, emptyLevel int, pager *ui.PaginationConfig) render.HTML {
	cols := []ui.Column{
		{Key: "time", Header: i18nui.AdminColTime.Text(ctx)},
		{Key: "actor", Header: i18nui.AdminColActor.Text(ctx)},
		{Key: "op", Header: i18nui.AdminColOperation.Text(ctx)},
		{Key: "record", Header: i18nui.AdminColRecord.Text(ctx)},
		{Key: "changes", Header: i18nui.AdminColChanges.Text(ctx)},
	}
	names, now, data := b.actorNames(ctx, rows), time.Now(), make([]ui.Row, len(rows))
	ctx = entityui.WithChangeCache(ctx)
	for i, r := range rows {
		before, after := b.scopedSides(ctx, r)
		record, changes := b.auditRecord(ctx, r, before, after)
		data[i] = ui.Row{ID: r.ID, Cells: map[string]render.HTML{
			"time": agoCell(ctx, now, r.CreatedAt), "actor": render.Text(actorLabel(ctx, names, r)),
			"op":     ui.StatusBadge(ui.StatusBadgeConfig{Label: r.Op, Variant: opVariant(r.Op)}),
			"record": record, "changes": changes,
		}}
	}
	return ui.DataTableRows(ui.DataTableConfig{
		Caption: i18nui.AdminAudit.Text(ctx), CaptionHidden: true, Responsive: ui.ResponsiveCards, Pagination: pager, Ctx: ctx,
		Empty: ui.EmptyStateConfig{Title: i18nui.AdminAuditEmpty.Text(ctx), Description: i18nui.AdminAuditEmptyDesc.Text(ctx), HeadingLevel: emptyLevel},
	}, cols, data)
}

func (b *Battery) auditRecord(ctx context.Context, r auditRow, before, after map[string]any) (record, changes render.HTML) {
	if r.Entity == "access" {
		if rec, chg, ok := b.accessAudit(ctx, r); ok {
			return rec, chg
		}
	}
	e, ok := b.exposedNamed(r.Entity)
	if ok && r.Op == "bulk" {
		if rec, chg, ok := bulkAudit(ctx, e, r); ok {
			return rec, chg
		}
	}
	if !ok || b.ui == nil {
		return render.Join(render.Text(r.Entity+" "), html.Code(html.TextConfig{}, render.Text(r.RecordID))), ui.EmptyValue()
	}
	var title render.HTML
	href := b.recordHref(e, r.RecordID)
	switch t, live := b.auditTitle(ctx, e, r, before, after); {
	case live && href != "":
		title = ui.Link(ui.LinkConfig{Href: href, Text: t, Variant: ui.LinkTitle})
	case t != "":
		title = render.Text(t)
	default:
		title = html.Code(html.TextConfig{}, render.Text(r.RecordID))
	}
	record = render.Join(ui.Muted(render.Text(b.singular(ctx, e)+" · ")), title)
	changes = cmp.Or(b.ui.Changes(b.elevate(ctx), e.GetName(), before, after), ui.EmptyValue())
	return record, changes
}

func (b *Battery) accessAudit(ctx context.Context, r auditRow) (record, changes render.HTML, ok bool) {
	var d struct {
		Permission  string   `json:"permission"`
		Roles       []string `json:"roles"`
		RefusedRole string   `json:"refused_role"`
	}
	if !r.Diff.Valid || json.Unmarshal([]byte(r.Diff.String), &d) != nil {
		return "", "", false
	}
	if key, isGrant := accessGrantKeys[r.Op]; isGrant {
		if d.Permission == "" {
			return "", "", false
		}
		record = render.Join(ui.Muted(render.Text(i18nui.AdminAuditRole.Text(ctx)+" · ")), render.Text(r.RecordID))
		return record, i18nui.HTML(ctx, key, map[string]render.HTML{"permission": ui.InlineCode(d.Permission)}), true
	}
	if r.Op != "assign-roles" && r.Op != "assign-roles-refused" {
		return "", "", false
	}
	who := cmp.Or(b.actorName(ctx, r.RecordID), r.RecordID)
	record = render.Join(ui.Muted(render.Text(i18nui.AdminAuditUser.Text(ctx)+" · ")), render.Text(who))
	if r.Op == "assign-roles-refused" {
		return record, i18nui.HTML(ctx, i18nui.AdminAuditAssignRefused, map[string]render.HTML{"role": ui.InlineCode(d.RefusedRole)}), true
	}
	return record, cmp.Or(tagCluster(ctx, d.Roles), ui.Muted(render.Text(i18nui.AdminAuditNoRoles.Text(ctx)))), true
}

func bulkAudit(ctx context.Context, e *entity.Entity, r auditRow) (record, changes render.HTML, ok bool) {
	if !r.Diff.Valid {
		return "", "", false
	}
	var d struct {
		Action                 string `json:"action"`
		Count, Skipped, Failed int
	}
	if json.Unmarshal([]byte(r.Diff.String), &d) != nil || d.Count < 0 || d.Skipped < 0 || d.Failed < 0 {
		return "", "", false
	}
	verb, ok := bulkAuditVerbs[bulkOperation(d.Action)]
	if !ok {
		return "", "", false
	}
	record = i18nui.HTML(ctx, i18nui.AdminAuditBulkRecord, map[string]render.HTML{
		"count": render.Text(i18n.Number(ctx, d.Count)), "entity": render.Text(entityNoun(ctx, e, d.Count)),
	})
	parts := []render.HTML{render.Text(verb.Text(ctx))}
	if d.Skipped > 0 {
		parts = append(parts, ui.Muted(render.Text(i18nui.AdminAuditBulkSkipped.Text(ctx, map[string]any{"count": d.Skipped}))))
	}
	if d.Failed > 0 {
		parts = append(parts, ui.Muted(render.Text(i18nui.AdminAuditBulkFailed.Text(ctx, map[string]any{"count": d.Failed}))))
	}
	return record, ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM}, parts...), true
}

func bulkOperation(action string) string {
	switch {
	case action == "delete", action == "restore":
		return action
	case strings.HasPrefix(action, "set:"), strings.HasPrefix(action, "move:"):
		return "update"
	}
	return ""
}

func hasRawRecordID(id string) bool { return id != "" && !framework.AuditDigestID(id) }

func (b *Battery) auditTitle(ctx context.Context, e *entity.Entity, r auditRow, before, after map[string]any) (string, bool) {
	if b.ui == nil {
		return "", false
	}
	ectx := b.elevate(ctx)
	if hasRawRecordID(r.RecordID) && r.Op != "delete" && r.Op != "purge" {
		if t, ok := b.ui.RecordTitle(ectx, e.GetName(), r.RecordID); ok && t != "" {
			return t, true
		}
	}
	snap := before
	if snap == nil {
		snap = after
	}
	if snap == nil {
		return "", false
	}
	t, _ := b.ui.SnapshotTitle(ectx, e.GetName(), snap)
	return t, false
}

func auditSides(r auditRow) (before, after map[string]any) {
	if !r.Diff.Valid {
		return nil, nil
	}
	var d struct {
		Before map[string]any `json:"old"`
		After  map[string]any `json:"new"`
	}
	if jsonexact.Unmarshal([]byte(r.Diff.String), &d) != nil {
		return nil, nil
	}
	return d.Before, d.After
}

func ownerMatchesSide(field string, me any, sides ...map[string]any) bool {
	for _, side := range sides {
		if v, ok := side[field]; ok && v != nil && fmt.Sprint(v) == fmt.Sprint(me) {
			return true
		}
	}
	return false
}

func (b *Battery) scopedSides(ctx context.Context, r auditRow) (before, after map[string]any) {
	before, after = auditSides(r)
	e, ok := b.exposedNamed(r.Entity)
	if !ok || b.ui == nil {
		return before, after
	}
	if hasRawRecordID(r.RecordID) && b.ui.RecordHidden(b.elevate(ctx), e.GetName(), r.RecordID) {
		return nil, nil
	}
	if e.Config.Scope == nil || e.Config.Scope.OwnerField == "" || owner.IsCrossOwner(ctx) {
		return before, after
	}
	if me, ok := owner.Get(ctx); ok && ownerMatchesSide(e.Config.Scope.OwnerField, me, before, after) {
		return before, after
	}
	if hasRawRecordID(r.RecordID) {
		if _, ok := b.ui.RecordTitle(b.elevate(ctx), e.GetName(), r.RecordID); ok {
			return before, after
		}
	}
	return nil, nil
}

func agoCell(ctx context.Context, now, t time.Time) render.HTML {
	if t.IsZero() {
		return ui.EmptyValue()
	}
	return html.Time(html.TimeConfig{Datetime: t.UTC().Format(time.RFC3339), ExtraAttrs: html.Attrs{"title": i18n.DateTime(ctx, browserzone.In(ctx, t), i18n.DateMedium, i18n.TimeLong)}},
		render.Text(ui.Ago(ctx, now, t)))
}

func opKind(op string) string {
	switch {
	case strings.HasPrefix(op, "transition:"):
		return "transition"
	case op == "state_override":
		return "override"
	case slices.Contains([]string{opModuleEnable, opModuleDisable, opModuleBump, opModuleRevoke}, op):
		return strings.TrimPrefix(op, "module_")
	}
	return op
}

func opVariant(op string) ui.StatusVariant {
	switch opKind(op) {
	case "create", "restore", "grant", "enable":
		return ui.StatusSuccess
	case "delete", "purge", "revoke", "disable":
		return ui.StatusDanger
	case "update", "transition", "override", "replay", "bump":
		return ui.StatusInfo
	}
	return ui.StatusNeutral
}

func (b *Battery) appendAudit(ctx context.Context, entity, op, recordID, actorID string, diff map[string]any) {
	if b.db == nil {
		b.logger().Error("admin: no audit database; the change committed unrecorded",
			"entity", entity, "op", op, "record", recordID, "actor", actorID)
		return
	}
	if err := framework.AppendAuditEvent(ctx, b.db, b.cfg.AuditTable, entity, op, recordID, actorID, diff); err != nil {
		b.logger().Error("admin: audit write failed after the change committed",
			"entity", entity, "op", op, "record", recordID, "actor", actorID, "error", err)
	}
}

func sortedKeys[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }
