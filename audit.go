package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/framework/ui"

	"local/fieldops/entities"
)

const auditPageSize = 50

type auditRow struct {
	entity, op, record, actor string
	at                        time.Time
	before, after             map[string]any
}

// auditTrail reads one page of the caller's company's audit log, newest first.
func (m *memberStore) auditTrail(ctx context.Context, entity string, page int) (rows []auditRow, total int, err error) {
	company := tenant.GetTenantID(ctx)
	if err := m.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE tenant_id = $1 AND ($2 = '' OR entity = $2)`, company, entity).Scan(&total); err != nil {
		return nil, 0, err
	}
	res, err := m.db.QueryContext(ctx, `SELECT a.entity, a.op, a.record_id, a.created_at, COALESCE(a.diff, ''), COALESCE(u.email, a.actor_id, '')
		FROM audit_log a LEFT JOIN auth_users u ON u.id = a.actor_id
		WHERE a.tenant_id = $1 AND ($2 = '' OR a.entity = $2)
		ORDER BY a.created_at DESC, a.id LIMIT $3 OFFSET $4`, company, entity, auditPageSize, (page-1)*auditPageSize)
	if err != nil {
		return nil, 0, err
	}
	defer res.Close()
	for res.Next() {
		var r auditRow
		var diff string
		if err := res.Scan(&r.entity, &r.op, &r.record, &r.at, &diff, &r.actor); err != nil {
			return nil, 0, err
		}
		var sides struct{ Old, New map[string]any }
		if diff != "" {
			dec := json.NewDecoder(strings.NewReader(diff))
			dec.UseNumber()
			if err := dec.Decode(&sides); err != nil {
				return nil, 0, err
			}
		}
		r.before, r.after = sides.Old, sides.New
		rows = append(rows, r)
	}
	return rows, total, res.Err()
}

// AuditScreen shows who changed what and when.
type AuditScreen struct {
	component.ContextOnly
	members *memberStore
	ui      *entityui.UI
}

func (s *AuditScreen) ScreenTitle(context.Context) string { return "Audit log" }
func (s *AuditScreen) ScreenDescription(context.Context) string {
	return "Who changed what in your company, newest first."
}
func (s *AuditScreen) ScreenType() app.ScreenType { return app.ScreenPage }

func (s *AuditScreen) RenderCtx(ctx context.Context) render.HTML {
	q := app.QueryFromContext(ctx)
	entity := ""
	if i := slices.Index(entities.Audited, q.Get("entity")); i >= 0 {
		entity = entities.Audited[i]
	}
	page, _ := strconv.Atoi(q.Get("p"))
	page = min(max(page, 1), 100000)
	rows, total, err := s.members.auditTrail(ctx, entity, page)
	if err != nil {
		slog.ErrorContext(ctx, "read audit log", "error", err)
		return ui.Callout(ui.CalloutConfig{Variant: ui.StatusDanger, Title: "The audit log could not be loaded."})
	}
	pages := max(1, (total+auditPageSize-1)/auditPageSize)
	links := []ui.SegmentLink{{Text: "All", Href: "/audit", Current: entity == ""}}
	for _, e := range entities.Audited {
		links = append(links, ui.SegmentLink{Text: auditNames[e], Href: "/audit?entity=" + e, Current: entity == e})
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG},
		ui.PageHeader(ui.PageHeaderConfig{Title: "Audit log", Subtitle: "Who changed what in your company, newest first."}),
		ui.SegmentedLinks(ui.SegmentedLinksConfig{Label: "Record type", Items: links}),
		ui.DataTable(ui.DataTableConfig{
			Ctx: ctx, Caption: "Audit log", CaptionHidden: true,
			Pagination: &ui.PaginationConfig{Ctx: ctx, Page: min(page, pages), Pages: pages, Path: "/audit", Query: url.Values{"entity": {entity}}},
			Empty:      ui.EmptyStateConfig{Title: "No changes yet"},
		}, rows,
			ui.HTMLColumn(ui.Column{Key: "at", Header: "When"}, func(r auditRow) render.HTML {
				return html.Time(html.TimeConfig{Datetime: r.at.UTC().Format(time.RFC3339)}, render.Text(r.at.UTC().Format("2 Jan 2006, 15:04:05 UTC")))
			}),
			ui.TextColumn(ui.Column{Key: "actor", Header: "Who"}, func(r auditRow) string {
				if r.actor == "" {
					return "System"
				}
				return r.actor
			}),
			ui.TextColumn(ui.Column{Key: "op", Header: "Action"}, func(r auditRow) string { return r.op }),
			ui.TextColumn(ui.Column{Key: "record", Header: "Record", Wrap: true}, func(r auditRow) string {
				row := r.after
				if row == nil {
					row = r.before
				}
				title, ok := s.ui.SnapshotTitle(ctx, r.entity, row)
				if !ok || title == "" {
					title = r.record
				}
				return auditNames[r.entity] + ": " + title
			}),
			ui.HTMLColumn(ui.Column{Key: "changes", Header: "Changes", Wrap: true}, func(r auditRow) render.HTML {
				return s.ui.Changes(ctx, r.entity, nonNil(r.before), nonNil(r.after))
			}),
		),
	)
}

var auditNames = map[string]string{
	"jobs": "Jobs", "job_notes": "Notes", "job_files": "Files", "customers": "Customers", "sites": "Sites",
	"technicians": "Technicians", "memberships": "Team", "emails": "Emails",
}

func nonNil(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}
