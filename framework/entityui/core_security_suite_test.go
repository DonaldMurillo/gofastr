package entityui

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"math"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/fieldtext"
)

// --- Shared Core Helpers ---

var anyHref = regexp.MustCompile(`href="([^"]*)"`)

func parsedQuery(t *testing.T, href string) url.Values {
	t.Helper()
	_, query, _ := strings.Cut(href, "?")
	q, err := url.ParseQuery(strings.ReplaceAll(query, "&amp;", "&"))
	if err != nil {
		t.Fatalf("parse href %q: %v", href, err)
	}
	return q
}

func hrefWith(t *testing.T, html string, want func(url.Values) bool) url.Values {
	t.Helper()
	for _, m := range anyHref.FindAllStringSubmatch(html, -1) {
		if q := parsedQuery(t, m[1]); want(q) {
			return q
		}
	}
	return nil
}

func testPhrase(s string) i18n.Phrase {
	key := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '_'
	}, s)
	return i18n.Define("entityui_test."+key, s)
}

func inSpanish(ctx context.Context) context.Context {
	return i18n.WithContext(ctx, i18n.Locale{Tag: "es"})
}

func captureLogs(t *testing.T, min slog.Level) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: min})))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

func usersPostsWorld(t *testing.T, userRows []map[string]any) *testUI {
	t.Helper()
	users := entity.EntityConfig{Fields: fields(schema.Field{Name: "name", Type: schema.String})}.WithTimestamps(false)
	posts := entity.EntityConfig{
		Fields: fields(
			schema.Field{Name: "title", Type: schema.String},
			schema.Field{Name: "author_id", Type: schema.Relation, To: "users"},
		),
		Relations: []entity.Relation{entity.BelongsTo("author", "users", "author_id")},
		Exposure:  &entity.ExposureConfig{Public: true},
	}.WithTimestamps(false)
	return newTestUI(t,
		map[string]entity.EntityConfig{"users": users, "posts": posts},
		map[string][]map[string]any{"users": userRows, "posts": {{"id": "pst-1", "title": "Hello", "author_id": "usr-7k2"}}},
	)
}

func eventsWorld(t *testing.T) *testUI {
	t.Helper()
	events := entity.EntityConfig{
		Fields: fields(schema.Field{Name: "kind", Type: schema.Enum, Values: []string{"click", "view"}}),
	}.WithTimestamps(false)
	return newTestUI(t,
		map[string]entity.EntityConfig{"events": events},
		map[string][]map[string]any{"events": {{"id": "e1", "kind": "click"}, {"id": "e2", "kind": "view"}}},
	)
}

func paymentsConfig() entity.EntityConfig {
	return entity.EntityConfig{
		Fields: fields(
			schema.Field{Name: "invoice_id", Type: schema.Relation, To: "invoices"},
			schema.Field{Name: "ref", Type: schema.String},
		),
		Relations: []entity.Relation{entity.BelongsTo("invoice", "invoices", "invoice_id")},
	}.WithTimestamps(false)
}

func invoicesConfig() entity.EntityConfig {
	return entity.EntityConfig{
		Fields:   fields(schema.Field{Name: "number", Type: schema.String}),
		Exposure: &entity.ExposureConfig{Public: true},
		Display:  &entity.DisplayConfig{Singular: "Invoice", Plural: "Invoices", TitleFields: []string{"number"}},
	}.WithTimestamps(false)
}

func fiveOrderRows() []map[string]any {
	rows := make([]map[string]any, 0, 5)
	for i, name := range []string{"aa&b1", "aa&b2", "aa&b3", "aa&b4", "aa&b5"} {
		rows = append(rows, map[string]any{"id": fmt.Sprintf("o%d", i+1), "name": name, "status": "open", "amount": "1", "memo": "m"})
	}
	return rows
}

// --- Ported Resource Security Baseline ---

func TestPortedRelationLabelRendersReadable(t *testing.T) {
	x := usersPostsWorld(t, []map[string]any{{"id": "usr-7k2", "name": "Jane Author"}})
	if html := listHTML(t, x.ui.List("posts"), x.userCtx("/posts", "", "u1")); !strings.Contains(html, "Jane Author") {
		t.Fatalf("readable relation did not resolve:\n%s", html)
	}
}

func TestPortedGatedRelationMutedNeverRawID(t *testing.T) {
	x := usersPostsWorld(t, []map[string]any{{"id": "usr-7k2", "name": "Jane Author"}})
	html := listHTML(t, x.ui.List("posts"), x.ctx("/posts", ""))
	if !strings.Contains(html, "Hello") || strings.Contains(html, "Jane Author") || strings.Contains(html, "usr-7k2") {
		t.Fatalf("gated relation leaked or hid row:\n%s", html)
	}
}

func TestPortedStatsRefuseGatedEntity(t *testing.T) {
	x := eventsWorld(t)
	ctx := x.ctx("/dash", "")
	if got := x.ui.StatValue(ctx, "events", "count", "", "", ""); got != "—" {
		t.Errorf("StatValue = %q, want —", got)
	}
	if bars := x.ui.GroupBars(ctx, "events", "kind"); len(bars) != 0 {
		t.Errorf("GroupBars leaked %v", bars)
	}
}

func TestPortedStatsCountReadableEntity(t *testing.T) {
	x := eventsWorld(t)
	ctx := x.userCtx("/dash", "", "u1")
	if got := x.ui.StatValue(ctx, "events", "count", "", "", ""); got != "2" {
		t.Errorf("StatValue = %q, want 2", got)
	}
	if bars := x.ui.GroupBars(ctx, "events", "kind"); len(bars) != 2 {
		t.Fatalf("GroupBars = %d, want 2", len(bars))
	}
}

func TestPortedCreateFormHidesGatedOptions(t *testing.T) {
	users := entity.EntityConfig{Fields: fields(schema.Field{Name: "name", Type: schema.String})}.WithTimestamps(false)
	notes := entity.EntityConfig{
		Fields: fields(
			schema.Field{Name: "title", Type: schema.String},
			schema.Field{Name: "owner_id", Type: schema.Relation, To: "users"},
		),
		Relations: []entity.Relation{entity.BelongsTo("owner", "users", "owner_id")},
		Exposure:  &entity.ExposureConfig{Public: true},
	}.WithTimestamps(false)
	x := newTestUI(t,
		map[string]entity.EntityConfig{"users": users, "notes": notes},
		map[string][]map[string]any{"users": {{"id": "usr-9q", "name": "Jane Author"}}},
		withAPI(map[string]string{"notes": "/api/notes"}),
	)
	render := func(ctx context.Context) string { return string(x.ui.Create("notes").Base("/notes").RenderCtx(ctx)) }
	anon := render(x.ctx("/notes/create", ""))
	if !strings.Contains(anon, `name="title"`) || strings.Contains(anon, "Jane Author") || strings.Contains(anon, `value="usr-9q"`) {
		t.Fatalf("create form leaked gated options or failed:\n%s", anon)
	}
	if signed := render(x.userCtx("/notes/create", "", "u1")); !strings.Contains(signed, "Jane Author") {
		t.Fatalf("readable relation options vanished:\n%s", signed)
	}
}

func TestPortedRelatedTabGatedEntityNoRows(t *testing.T) {
	x := newTestUI(t,
		map[string]entity.EntityConfig{"invoices": invoicesConfig(), "payments": paymentsConfig()},
		map[string][]map[string]any{
			"invoices": {{"id": "inv-9", "number": "INV-9"}},
			"payments": {{"id": "pay-1", "invoice_id": "inv-9", "ref": "PAY-77"}},
		},
	)
	render := func(ctx context.Context) string {
		return string(x.ui.Record("invoices", "inv-9").Base("/eui/invoices").Related("payments").RenderCtx(ctx))
	}
	anon := render(x.ctx("/eui/invoices/inv-9", "?tab=related"))
	if !strings.Contains(anon, "INV-9") || strings.Contains(anon, "PAY-77") || strings.Contains(anon, "?tab=related") {
		t.Fatalf("gated related entity leaked:\n%s", anon)
	}
	signed := render(x.userCtx("/eui/invoices/inv-9", "?tab=related", "u1"))
	if !strings.Contains(signed, "PAY-77") || tabBadge(t, signed, "related") != "1" {
		t.Fatalf("readable related entity vanished:\n%s", signed)
	}
}

func TestPortedGatedRelationInRelatedList(t *testing.T) {
	build := func(plans entity.EntityConfig) string {
		t.Helper()
		payments := paymentsConfig()
		payments.Fields = append(payments.Fields, schema.Field{Name: "plan_id", Type: schema.Relation, To: "plans"})
		x := newTestUI(t,
			map[string]entity.EntityConfig{"invoices": invoicesConfig(), "payments": payments, "plans": plans},
			map[string][]map[string]any{
				"invoices": {{"id": "inv-9", "number": "INV-9"}},
				"payments": {{"id": "pay-1", "invoice_id": "inv-9", "ref": "PAY-77", "plan_id": "pln-3x"}},
				"plans":    {{"id": "pln-3x", "name": "Enterprise"}},
			},
		)
		return string(x.ui.Record("invoices", "inv-9").Base("/eui/invoices").Related("payments").
			RenderCtx(x.userCtx("/eui/invoices/inv-9", "?tab=related", "u1")))
	}
	gated := build(entity.EntityConfig{
		Fields:   fields(schema.Field{Name: "name", Type: schema.String}),
		Exposure: &entity.ExposureConfig{Access: entity.AccessControl{Read: "plans:read"}},
	}.WithTimestamps(false))
	if !strings.Contains(gated, "PAY-77") || strings.Contains(gated, "Enterprise") || strings.Contains(gated, "pln-3x") {
		t.Fatalf("gated relation in related list failed:\n%s", gated)
	}
	open := build(entity.EntityConfig{Fields: fields(schema.Field{Name: "name", Type: schema.String})}.WithTimestamps(false))
	if !strings.Contains(open, "Enterprise") {
		t.Fatalf("readable relation in related list lost label:\n%s", open)
	}
}

func checkListHrefCarry(t *testing.T, query, search string, rows []map[string]any, expectPage2 bool) {
	t.Helper()
	x := newTestUI(t, map[string]entity.EntityConfig{"orders": ordersConfig()}, map[string][]map[string]any{"orders": rows})
	html := listHTML(t, x.ui.List("orders").PageSize(4), x.ctx("/orders", query))
	if strings.Contains(html, "%!") {
		t.Errorf("SECURITY: [fmt-carry] href carries fmt directive: %s", html[:min(len(html), 400)])
	}
	sortHref := hrefWith(t, html, func(q url.Values) bool { return q.Get("sort") == "name" && len(q["sort"]) == 1 })
	if sortHref == nil || sortHref.Get("q") != search {
		t.Fatalf("sort href = %v, want q=%q", sortHref, search)
	}
	if !expectPage2 {
		return
	}
	pq := hrefWith(t, html, func(q url.Values) bool { return q.Get("page") == "2" })
	if pq == nil || pq.Get("q") != search {
		t.Fatalf("page-2 href = %v, want q=%q", pq, search)
	}
}

func TestPortedListHrefsKeepRequestValues(t *testing.T) {
	t.Run("search-amp", func(t *testing.T) {
		checkListHrefCarry(t, "?q=a%26b", "a&b", fiveOrderRows(), true)
	})
	t.Run("search-percent", func(t *testing.T) {
		rows := fiveOrderRows()
		for i, r := range rows {
			r["name"] = fmt.Sprintf("50%% off %d", i+1)
		}
		checkListHrefCarry(t, "?q=50%25+off", "50% off", rows, false)
	})
}

func TestPortedPagerKeepsActiveSort(t *testing.T) {
	x := newTestUI(t, map[string]entity.EntityConfig{"orders": ordersConfig()}, map[string][]map[string]any{"orders": fiveOrderRows()})
	html := listHTML(t, x.ui.List("orders").PageSize(4), x.ctx("/orders", "?sort=name&dir=desc"))
	pq := hrefWith(t, html, func(q url.Values) bool { return q.Get("page") == "2" })
	if pq == nil || pq.Get("sort") != "name" || pq.Get("dir") != "desc" || len(pq["sort"]) != 1 || len(pq["dir"]) != 1 {
		t.Fatalf("page-2 href lost active sort: %v", pq)
	}
}

func TestPortedPageBoundsLandInsideRun(t *testing.T) {
	rows := []map[string]any{
		{"id": "o1", "name": "alpha", "status": "open", "amount": "1", "memo": "m"},
		{"id": "o2", "name": "zeta", "status": "paid", "amount": "2", "memo": "m"},
	}
	for _, tc := range []struct{ query, want, gone string }{
		{fmt.Sprintf("?page=%d", int64(1)<<62+2), "zeta", "alpha"},
		{"?page=0", "alpha", "zeta"},
		{"?page=-3", "alpha", "zeta"},
	} {
		t.Run(tc.query, func(t *testing.T) {
			x := newTestUI(t, map[string]entity.EntityConfig{"orders": ordersConfig()}, map[string][]map[string]any{"orders": rows})
			html := listHTML(t, x.ui.List("orders").PageSize(1), x.ctx("/orders", tc.query))
			if !strings.Contains(html, ">"+tc.want+"<") || strings.Contains(html, ">"+tc.gone+"<") {
				t.Errorf("%q rendered wrong page:\n%s", tc.query, html[:min(len(html), 400)])
			}
		})
	}
}

func TestPortedEnumFacetBindsStringTrue(t *testing.T) {
	cfg := ordersConfig()
	cfg.Fields[1] = schema.Field{Name: "status", Type: schema.Enum, Values: []string{"true", "draft"}, Default: "draft"}
	cfg.Display = &entity.DisplayConfig{Facets: []string{"status"}}
	x := newTestUI(t, map[string]entity.EntityConfig{"orders": cfg}, map[string][]map[string]any{"orders": {
		{"id": "o1", "name": "alpha", "status": "true", "amount": "1", "memo": "m"},
		{"id": "o2", "name": "zeta", "status": "draft", "amount": "2", "memo": "m"},
	}})
	html := listHTML(t, x.ui.List("orders"), x.ctx("/orders", "?f_status=true"))
	if !strings.Contains(html, "alpha") || strings.Contains(html, "zeta") {
		t.Fatalf("enum facet true failed:\n%s", html)
	}
}

func findBoolInputs(body, name string) (hidden, box string) {
	for _, seg := range strings.Split(body, "<input") {
		if !strings.Contains(seg, `name="`+name+`"`) {
			continue
		}
		if strings.Contains(seg, `type="hidden"`) {
			hidden = seg
		}
		if strings.Contains(seg, `type="checkbox"`) {
			box = seg
		}
	}
	return hidden, box
}

func TestPortedFormBoolSubmitsTrueFalse(t *testing.T) {
	cfg := ordersConfig()
	cfg.Fields = append(cfg.Fields, schema.Field{Name: "notify", Type: schema.Bool})
	x := newTestUI(t, map[string]entity.EntityConfig{"orders": cfg}, nil, withAPI(map[string]string{"orders": "/api/orders"}))
	for _, tc := range []struct {
		query   string
		checked bool
	}{{"?prefill_notify=true", true}, {"", false}} {
		body := string(x.ui.Create("orders").Base("/orders").RenderCtx(x.userCtx("/orders/create", tc.query, "u1")))
		hidden, box := findBoolInputs(body, "notify")
		if !strings.Contains(hidden, `value="false"`) || !strings.Contains(box, `value="true"`) || strings.Contains(box, "checked") != tc.checked {
			t.Fatalf("query %q: hidden=%q box=%q checked=%v", tc.query, hidden, box, tc.checked)
		}
	}
}

func TestPortedRelationFacetOptionsSorted(t *testing.T) {
	names := map[string]string{
		"u1": "Grace Hopper", "u2": "Ada Lovelace", "u3": "Edsger Dijkstra",
		"u4": "Blaise Pascal", "u5": "Alan Turing", "u6": "Cain",
	}
	var users []map[string]any
	for _, id := range []string{"u1", "u2", "u3", "u4", "u5", "u6"} {
		users = append(users, map[string]any{"id": id, "name": names[id]})
	}
	posts := entity.EntityConfig{
		Fields:    fields(schema.Field{Name: "title", Type: schema.String}, schema.Field{Name: "author_id", Type: schema.Relation, To: "users"}),
		Relations: []entity.Relation{entity.BelongsTo("author", "users", "author_id")},
		Exposure:  &entity.ExposureConfig{Public: true},
		Display:   &entity.DisplayConfig{Facets: []string{"author_id"}},
	}.WithTimestamps(false)
	x := newTestUI(t,
		map[string]entity.EntityConfig{"users": entity.EntityConfig{Fields: fields(schema.Field{Name: "name", Type: schema.String})}.WithTimestamps(false), "posts": posts},
		map[string][]map[string]any{"users": users, "posts": {{"id": "p1", "title": "Hello", "author_id": "u2"}}},
	)
	first := listHTML(t, x.ui.List("posts"), x.userCtx("/posts", "", "u1"))
	if second := listHTML(t, x.ui.List("posts"), x.userCtx("/posts", "", "u1")); first != second {
		t.Fatalf("two renders differ")
	}
	opts := regexp.MustCompile(`<option[^>]*value="(u\d)"[^>]*>([^<]*)</option>`).FindAllStringSubmatch(first, -1)
	if len(opts) != len(names) {
		t.Fatalf("facet options = %d, want %d", len(opts), len(names))
	}
	for i := 1; i < len(opts); i++ {
		if opts[i][2] < opts[i-1][2] {
			t.Errorf("facet options unsorted: %q before %q", opts[i-1][2], opts[i][2])
		}
	}
}

func TestPortedUnknownVariantRendersSecondary(t *testing.T) {
	entities := invoiceEntities()
	inv := entities["invoices"]
	inv.States.Transitions = append(inv.States.Transitions, entity.Transition{Key: "bogus", From: []string{"draft"}, To: "paid", Variant: "bogus"})
	entities["invoices"] = inv
	x := newTestUI(t, entities, invoiceRows(), withAPI(map[string]string{"invoices": "/api/invoices", "payments": "/api/payments", "customers": "/api/customers"}))
	body := renderRecord(t, x, "inv-1", nil)
	btn := regexp.MustCompile(`<button[^>]*transitions/bogus[^>]*>`).FindString(body)
	if btn == "" || !strings.Contains(btn, "fui-button--secondary") || strings.Contains(btn, "fui-button--primary") {
		t.Errorf("bogus variant button = %q", btn)
	}
}

func TestPortedActionsCarryErrorToast(t *testing.T) {
	x := newInvoiceUI(t)
	body := renderRecord(t, x, "inv-1", func(b *RecordBuilder) { b.Delete() })
	for _, want := range []string{`data-cui-rpc-error-toast="Could not send."`, `data-cui-rpc-error-toast="Could not delete this Invoice."`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s:\n%s", want, body)
		}
	}
}

func TestPortedHeadingShiftsTitleAndEmpty(t *testing.T) {
	x := newTestUI(t, map[string]entity.EntityConfig{"orders": ordersConfig()}, nil)
	html := listHTML(t, x.ui.List("orders").Heading("Overdue", 2), x.ctx("/orders", ""))
	if !strings.Contains(html, "<h2") || !strings.Contains(html, "<h3") || strings.Contains(html, "<h1") {
		t.Errorf("HeadingLevel 2 failed:\n%s", html)
	}
}

// --- Composite Titles ---

func subscriptionUI(t *testing.T, plansExposure *entity.ExposureConfig) *testUI {
	t.Helper()
	public := &entity.ExposureConfig{Public: true}
	return newTestUI(t,
		map[string]entity.EntityConfig{
			"customers": {Fields: fields(schema.Field{Name: "name", Type: schema.String}), Exposure: public},
			"plans":     {Fields: fields(schema.Field{Name: "name", Type: schema.String}), Exposure: plansExposure},
			"subscriptions": {
				Fields: fields(
					schema.Field{Name: "customer_id", Type: schema.Relation, To: "customers"},
					schema.Field{Name: "plan_id", Type: schema.Relation, To: "plans"},
					schema.Field{Name: "seats", Type: schema.Int},
				),
				Exposure: public,
				Display:  &entity.DisplayConfig{TitleFields: []string{"customer_id", "plan_id"}},
			},
			"invoices": {
				Fields:   fields(schema.Field{Name: "number", Type: schema.String}, schema.Field{Name: "subscription_id", Type: schema.Relation, To: "subscriptions"}),
				Exposure: public,
			},
		},
		map[string][]map[string]any{
			"customers":     {{"id": "c1", "name": "Ada Lovelace"}, {"id": "c2", "name": "Grace Hopper"}},
			"plans":         {{"id": "p1", "name": "Pro"}, {"id": "p2", "name": "Team"}},
			"subscriptions": {{"id": "s1", "customer_id": "c1", "plan_id": "p1", "seats": 3}, {"id": "s2", "customer_id": "c2", "plan_id": "p2", "seats": 9}, {"id": "s3", "customer_id": "c1", "plan_id": "p2", "seats": 1}},
			"invoices":      {{"id": "i1", "number": "INV-1", "subscription_id": "s1"}},
		},
		withAPI(map[string]string{"customers": "/api/customers", "plans": "/api/plans", "subscriptions": "/api/subscriptions", "invoices": "/api/invoices"}),
	)
}

func TestTitleJoinsRelationTitles(t *testing.T) {
	x := subscriptionUI(t, &entity.ExposureConfig{Public: true})
	ctx := x.ctx("/subscriptions/s1", "")
	if got, ok := x.ui.RecordTitle(ctx, "subscriptions", "s1"); !ok || got != "Ada Lovelace · Pro" {
		t.Fatalf("RecordTitle = %q, %v", got, ok)
	}
	if got, _ := x.ui.SnapshotTitle(ctx, "subscriptions", map[string]any{"id": "s9", "customer_id": "c2", "plan_id": "p1"}); got != "Grace Hopper · Pro" {
		t.Fatalf("SnapshotTitle = %q", got)
	}
	if h := string(x.ui.Record("subscriptions", "s1").RenderCtx(ctx)); !strings.Contains(h, "Ada Lovelace · Pro</h1>") {
		t.Fatalf("record heading missing composite title:\n%s", h)
	}
}

func TestTitleDropsRefusedPart(t *testing.T) {
	x := subscriptionUI(t, nil)
	if got, ok := x.ui.RecordTitle(x.ctx("/subscriptions/s1", ""), "subscriptions", "s1"); !ok || got != "Ada Lovelace" {
		t.Fatalf("RecordTitle = %q, %v; want Ada Lovelace", got, ok)
	}
}

func TestTitlePageReadsOncePerPart(t *testing.T) {
	x := subscriptionUI(t, &entity.ExposureConfig{Public: true})
	ch, err := x.host.Crud(mustEntity(t, x, "plans"))
	if err != nil {
		t.Fatal(err)
	}
	reads := 0
	ch.Hooks = hook.NewHookRegistry()
	ch.Hooks.RegisterHook(hook.AfterList, func(context.Context, any) error { reads++; return nil })
	h := listHTML(t, x.ui.List("subscriptions").Bulk(), x.ctx("/subscriptions", ""))
	for _, want := range []string{"Actions for Ada Lovelace · Pro", "Actions for Grace Hopper · Team", "Select Ada Lovelace · Team"} {
		if !strings.Contains(h, want) {
			t.Errorf("list missing %q", want)
		}
	}
	if reads != 2 {
		t.Errorf("plans read %d times, want 2", reads)
	}
	if inv := listHTML(t, x.ui.List("invoices"), x.ctx("/invoices", "")); !strings.Contains(inv, "Ada Lovelace · Pro") {
		t.Errorf("subscription cell not composite title:\n%s", inv)
	}
}

func TestTitleFollowsOneHop(t *testing.T) {
	public := &entity.ExposureConfig{Public: true}
	x := newTestUI(t,
		map[string]entity.EntityConfig{
			"teams":  {Fields: fields(schema.Field{Name: "lead_id", Type: schema.Relation, To: "people"}, schema.Field{Name: "code", Type: schema.String}), Exposure: public, Display: &entity.DisplayConfig{TitleFields: []string{"lead_id", "code"}}},
			"people": {Fields: fields(schema.Field{Name: "team_id", Type: schema.Relation, To: "teams"}, schema.Field{Name: "name", Type: schema.String}), Exposure: public, Display: &entity.DisplayConfig{TitleFields: []string{"name", "team_id"}}},
		},
		map[string][]map[string]any{"teams": {{"id": "t1", "code": "CORE"}}, "people": {{"id": "h1", "name": "Hedy"}}},
		withAPI(map[string]string{"teams": "/api/teams", "people": "/api/people"}),
	)
	for _, q := range []string{`UPDATE teams SET lead_id = 'h1' WHERE id = 't1'`, `UPDATE people SET team_id = 't1' WHERE id = 'h1'`} {
		if _, err := x.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	ctx := x.ctx("/teams/t1", "")
	if got, _ := x.ui.RecordTitle(ctx, "teams", "t1"); got != "Hedy · CORE" {
		t.Fatalf("team title = %q", got)
	}
	if got, _ := x.ui.RecordTitle(ctx, "people", "h1"); got != "Hedy · CORE" {
		t.Fatalf("person title = %q", got)
	}
}

// --- Core Extensions, Panic Safety, Locale Formatting, Enum Tone & Bounds ---

func sweepKindUI(t *testing.T, k Kind, mutate func(*Extensions)) *testUI {
	t.Helper()
	cfg := dealsConfig()
	cfg.Display.Fields["name"] = entity.FieldDisplay{Input: "probe"}
	ext := Extensions{Kinds: map[string]Kind{"probe": k}}
	x := newTestUIExt(t, map[string]entity.EntityConfig{"deals": cfg},
		map[string][]map[string]any{"deals": {{"id": "d1", "name": "alpha", "amount": "1", "fee": "0"}}},
		ext, withAPI(map[string]string{"deals": "/api/deals"}))
	if mutate != nil {
		mutate(&ext)
	}
	return x
}

func TestSweepCoreSlotPanicLogsTypeOnly(t *testing.T) {
	buf := captureLogs(t, slog.LevelDebug)
	x := sweepKindUI(t, Kind{Cell: func(CellContext) render.HTML { panic("secret-cell-text") }}, nil)
	body := string(x.ui.List("deals").Base("/deals").Columns("name", "amount").RenderCtx(x.userCtx("/deals", "", "u1")))
	if strings.Contains(body, "secret-cell-text") || strings.Contains(buf.String(), "secret-cell-text") || !strings.Contains(buf.String(), "slot panicked") {
		t.Fatalf("panic handling failed:\nbody: %s\nlog: %s", body, buf.String())
	}
}

func TestSweepCoreKindTextPanicIsEmpty(t *testing.T) {
	buf := captureLogs(t, slog.LevelDebug)
	x := sweepKindUI(t, Kind{
		Cell: func(cc CellContext) render.HTML { return render.HTML(fieldtext.Cell(cc.Value)) },
		Text: func(CellContext) string { panic("secret-text") },
	}, nil)
	body := string(x.ui.List("deals").Base("/deals").Columns("name", "amount").RenderCtx(x.userCtx("/deals", "", "u1")))
	if strings.Contains(body, "secret-text") || strings.Contains(buf.String(), "secret-text") || !strings.Contains(body, ">d1<") {
		t.Fatalf("kind Text panic failed:\nbody: %s\nlog: %s", body, buf.String())
	}
}

func TestSweepCoreNewRefusesBadFilesURL(t *testing.T) {
	for _, bad := range []string{"uploads/", "/uploads", "//evil.example/", "https://evil.example/"} {
		x := newTestHost(t, map[string]entity.EntityConfig{"deals": dealsConfig()}, nil)
		if _, err := New(x.host, Extensions{FilesURL: bad}); err == nil {
			t.Errorf("New accepted FilesURL %q", bad)
		}
	}
	x := newTestHost(t, map[string]entity.EntityConfig{"deals": dealsConfig()}, nil)
	if _, err := New(x.host, Extensions{FilesURL: "/uploads/"}); err != nil {
		t.Fatalf("New refused /uploads/: %v", err)
	}
}

func TestSweepCoreNewClonesExtensions(t *testing.T) {
	x := sweepKindUI(t, Kind{Cell: func(cc CellContext) render.HTML { return render.HTML("<b>" + fieldtext.Cell(cc.Value) + "</b>") }}, func(ext *Extensions) {
		ext.Kinds["probe"] = Kind{Cell: func(CellContext) render.HTML { return "MUTATED" }}
	})
	if body := string(x.ui.List("deals").Base("/deals").Columns("name", "amount").RenderCtx(x.userCtx("/deals", "", "u1"))); strings.Contains(body, "MUTATED") {
		t.Fatalf("caller mutation reached screen:\n%s", body)
	}
}

func TestSweepCoreNewRefusesBuiltinTabKey(t *testing.T) {
	for _, key := range builtinTabs {
		x := newTestHost(t, map[string]entity.EntityConfig{"deals": dealsConfig()}, nil)
		ext := Extensions{Entities: map[string]Extension{"deals": {Tabs: []Tab{{Key: key, Build: func(TabContext) (component.Component, error) { return nil, nil }}}}}}
		if _, err := New(x.host, ext); err == nil {
			t.Errorf("New accepted builtin tab key %q", key)
		}
	}
}

func TestSweepCoreKindCellIsNotElevated(t *testing.T) {
	ran, leaked := false, false
	var x *testUI
	ext := Extensions{Kinds: map[string]Kind{"probe": {Cell: func(cc CellContext) render.HTML {
		ran = true
		if _, ok := x.ui.Count(cc.Ctx, "invoices", ""); ok {
			leaked = true
		}
		return render.HTML(fieldtext.Cell(cc.Value))
	}}}}
	ents := invoiceEntities()
	inv := ents["invoices"]
	inv.Exposure = &entity.ExposureConfig{Access: entity.AccessControl{Read: "invoices:read"}}
	inv.Display.Fields["memo"] = entity.FieldDisplay{Input: "probe"}
	ents["invoices"] = inv
	x = newTestUIExt(t, ents, invoiceRows(), ext, withAPI(map[string]string{"invoices": "/api/invoices"}))
	policy := access.NewRolePolicy()
	policy.Register("invoices:read")
	x.ui.List("invoices").Base("/invoices").Columns("number", "memo").RenderCtx(elevatedClerk(x, policy, "/invoices", ""))
	if !ran || leaked {
		t.Fatalf("ran=%v leaked=%v", ran, leaked)
	}
}

func TestFloatCellIsPlainDecimal(t *testing.T) {
	if got := fieldtext.Cell(1e6); got != "1000000" {
		t.Errorf("fieldtext.Cell(1e6) = %q", got)
	}
	if got := fieldtext.Cell(float32(0.5)); got != "0.5" {
		t.Errorf("fieldtext.Cell(0.5) = %q", got)
	}
	en := i18n.WithContext(context.Background(), i18n.Locale{Tag: "en"})
	if got := decimal(en, schema.Field{Type: schema.Float}, fieldtext.Cell(1e6)); got != "1,000,000.00" {
		t.Errorf("decimal(1e6) = %q", got)
	}
}

func TestIntCellUsesLocaleDigits(t *testing.T) {
	ar := i18n.WithContext(context.Background(), i18n.Locale{Tag: "ar-EG"})
	if got := integer(ar, "2026"); got != "٢٠٢٦" {
		t.Errorf("ar-EG = %q", got)
	}
	if got := integer(nil, "2026"); got != "2026" {
		t.Errorf("en = %q", got)
	}
	if got := integer(ar, "not a number"); got != "not a number" {
		t.Errorf("non-int = %q", got)
	}
}

func TestDecimalShowsColumnScale(t *testing.T) {
	en := context.Background()
	plain := schema.Field{Name: "amount", Type: schema.Decimal}
	cents := schema.Field{Name: "amount", Type: schema.Decimal, RawType: "numeric(10, 2)"}
	whole := schema.Field{Name: "amount", Type: schema.Decimal, RawType: "DECIMAL(12,0)"}
	small := schema.Field{Name: "amount", Type: schema.Decimal, RawType: "NUMERIC(3,5)"}
	ratio := schema.Field{Name: "ratio", Type: schema.Float}
	for _, tc := range []struct {
		f        schema.Field
		in, want string
	}{
		{plain, "0.0049", "0.0049"}, {plain, "10.5", "10.50"}, {plain, "1.23456", "1.2346"},
		{cents, "0.0049", "0.00"}, {cents, "19.5", "19.50"},
		{whole, "7.6", "8"}, {small, "0.00123", "0.00123"}, {ratio, "0.125", "0.125"},
	} {
		if got := decimal(en, tc.f, tc.in); got != tc.want {
			t.Errorf("decimal(%s %q) = %q, want %q", tc.f.RawType, tc.in, got, tc.want)
		}
	}
}

func TestListShowsFourPlaceDecimal(t *testing.T) {
	rows := ordersRows()
	rows[0]["amount"] = "0.0049"
	x := newTestUI(t, map[string]entity.EntityConfig{"orders": ordersConfig()}, map[string][]map[string]any{"orders": rows})
	if html := listHTML(t, x.ui.List("orders"), x.ctx("/orders", "")); !strings.Contains(html, "0.0049") {
		t.Errorf("list rounded 0.0049:\n%s", html)
	}
	inv := invoiceRows()
	inv["invoices"][0]["amount"] = "0.0049"
	y := newTestUI(t, invoiceEntities(), inv, withAPI(map[string]string{"invoices": "/api/invoices"}))
	if body := renderRecord(t, y, "inv-1", nil); !strings.Contains(body, "0.0049") {
		t.Errorf("record rounded 0.0049:\n%s", body)
	}
}

func TestExtensionLabelsTranslate(t *testing.T) {
	tab, panel, action := testPhrase("Shipping notes"), testPhrase("Billing card"), testPhrase("Send again")
	cat := i18n.NewMapCatalog()
	cat.Set("es", tab.Key(), i18n.Message{Text: "Notas de envío"})
	cat.Set("es", panel.Key(), i18n.Message{Text: "Tarjeta de cobro"})
	cat.Set("es", action.Key(), i18n.Message{Text: "Reenviar"})
	x := newTestUIExt(t, invoiceEntities(), invoiceRows(), Extensions{Entities: map[string]Extension{
		"invoices": {
			Tabs:    []Tab{{Key: "notes", Label: tab, Build: func(TabContext) (component.Component, error) { return staticComp("<p>x</p>"), nil }}},
			Side:    []SidePanel{{Key: "billing", Title: panel, Build: func(RecordContext) (component.Component, error) { return staticComp("<p>y</p>"), nil }}},
			Actions: []Action{{Key: "resend", Label: action, Run: func(context.Context, ActionContext) error { return nil }}},
		},
	}}, withAPI(map[string]string{"invoices": "/api/invoices"}), withTranslator(i18n.NewTranslator(cat, "en")))
	body := string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").RenderCtx(inSpanish(x.userCtx("/rec/invoices/inv-1", "", "u1"))))
	for _, want := range []string{"Notas de envío", "Tarjeta de cobro", "Reenviar"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, english := range []string{"Shipping notes", "Billing card", "Send again"} {
		if strings.Contains(body, english) {
			t.Errorf("still contains %q", english)
		}
	}
}

func TestExtensionLabelZeroShowsKey(t *testing.T) {
	x := newTestUIExt(t, invoiceEntities(), invoiceRows(), Extensions{Entities: map[string]Extension{
		"invoices": {Tabs: []Tab{{Key: "notes", Build: func(TabContext) (component.Component, error) { return staticComp("<p>x</p>"), nil }}}},
	}}, withAPI(map[string]string{"invoices": "/api/invoices"}))
	if body := string(x.ui.Record("invoices", "inv-1").Base("/rec/invoices").RenderCtx(x.userCtx("/rec/invoices/inv-1", "", "u1"))); !strings.Contains(body, ">notes<") {
		t.Errorf("labelless tab missing key:\n%s", body)
	}
}

func TestBulkMoveLabelTranslates(t *testing.T) {
	x, _, _ := guardedInvoices(t, entity.AccessControl{}, 0, Extensions{}, nil)
	cat := i18n.NewMapCatalog()
	cat.Set("es", "entity.invoices.transitions.send", i18n.Message{Text: "Enviar"})
	ctx := i18n.WithTranslator(inSpanish(pageCtx("/invoices", nil, "u1")), i18n.NewTranslator(cat, "en"))
	if page := listHTML(t, x.ui.List("invoices").Bulk(), ctx); !strings.Contains(page, "Move: Enviar") {
		t.Errorf("bulk move not translated:\n%s", page)
	}
}

func TestEnumToneByMeaning(t *testing.T) {
	for v, want := range map[string]ui.StatusVariant{
		"paid": ui.StatusSuccess, "Active": ui.StatusSuccess,
		"open": ui.StatusInfo, "trialing": ui.StatusInfo, "shipped": ui.StatusInfo,
		"past_due": ui.StatusWarning, "pending": ui.StatusWarning,
		"failed": ui.StatusDanger, "draft": ui.StatusNeutral, "void": ui.StatusNeutral,
	} {
		if got := enumVariant(v); got != want {
			t.Errorf("enumVariant(%q) = %q, want %q", v, got, want)
		}
	}
}

func TestIntBoundClampsHugeBounds(t *testing.T) {
	huge, low, nan := 1e30, -1e30, math.NaN()
	if got := intBound(&huge); got != 1<<53 {
		t.Errorf("intBound(1e30) = %d", got)
	}
	if got := intBound(&low); got != -(1 << 53) {
		t.Errorf("intBound(-1e30) = %d", got)
	}
	if got := intBound(&nan); got != 0 {
		t.Errorf("intBound(NaN) = %d", got)
	}
}
