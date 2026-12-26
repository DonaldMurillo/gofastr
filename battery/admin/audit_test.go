package admin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func capturingLogger(buf *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelError}))
}

func (x *env) seedAudit(id, tenantID, ent, op, record, actor string, at time.Time) {
	x.t.Helper()
	x.seedAuditDiff(id, tenantID, ent, op, record, actor, at, "")
}

func (x *env) seedAuditDiff(id, tenantID, ent, op, record, actor string, at time.Time, diff string) {
	x.t.Helper()
	var tid, d any
	if tenantID != "" {
		tid = tenantID
	}
	if diff != "" {
		d = diff
	}
	if _, err := x.db.Exec(`INSERT INTO audit_log (id, entity, op, record_id, actor_id, tenant_id, created_at, diff) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		id, ent, op, record, actor, tid, at, d); err != nil {
		x.t.Fatalf("seed audit %s: %v", id, err)
	}
}

func seedAuditDays(x *env, now time.Time) {
	x.seedAudit("d1", "", "posts", "create", "r-day1", "u1", now.AddDate(0, 0, -2))
	x.seedAudit("d2", "", "posts", "delete", "r-day2", "u2", now.AddDate(0, 0, -1))
	x.seedAudit("d3", "", "notes", "create", "r-day3", "u1", now)
}

func auditRowsShown(body string) int { return strings.Count(body, `data-label="Record"`) }

var auditRowIDRe = regexp.MustCompile(`<tr id="(a[0-9])"`)

func auditIDsShown(body string) []string {
	var out []string
	for _, m := range auditRowIDRe.FindAllStringSubmatch(body, -1) {
		out = append(out, m[1])
	}
	return out
}

func TestAuditChangesHideHookMaskedField(t *testing.T) {
	cases := entity.EntityConfig{
		Table: "cases",
		Fields: []schema.Field{
			{Name: "title", Type: schema.String, Required: true},
			{Name: "secret", Type: schema.String},
			{Name: "status", Type: schema.Enum, Values: []string{"open", "closed"}, Default: "open"},
		},
	}.WithTimestamps(false)
	mask := func(x *env, _ *Config) {
		framework.OnAfterGet(x.app, "cases", func(_ context.Context, p *hook.GetPayload) error {
			if s, _ := p.Result["secret"].(string); s != "" {
				p.Result["secret"] = "****"
			}
			return nil
		})
	}
	x := setup(t, map[string]entity.EntityConfig{"cases": cases}, Config{Entities: []string{"cases"}}, mask)
	x.insert("cases", map[string]any{"id": "c-1", "title": "Case one", "status": "closed"})
	x.seedAuditDiff("a1", "", "cases", "update", "c-1", "admin-1", time.Now().UTC(),
		`{"old":{"title":"Case one","secret":"old-secret-value","status":"open"},"new":{"title":"Case one","secret":"new-secret-value","status":"closed"}}`)
	for _, p := range []string{"/admin/audit", "/admin"} {
		body := get(x.as(theAdmin), p).Body.String()
		mustNotContain(t, body, "secret-value")
		mustContain(t, body, `>Closed</span></ins>`)
	}
}

func TestAuditChangesAskHooksOncePerRealRecord(t *testing.T) {
	cases := entity.EntityConfig{
		Table: "cases",
		Fields: []schema.Field{
			{Name: "title", Type: schema.String, Required: true},
			{Name: "secret", Type: schema.String},
			{Name: "notes", Type: schema.String},
			{Name: "status", Type: schema.Enum, Values: []string{"open", "closed"}, Default: "open"},
		},
	}.WithTimestamps(false)
	var mu sync.Mutex
	probes := 0
	mask := func(x *env, _ *Config) {
		framework.OnAfterGet(x.app, "cases", func(_ context.Context, p *hook.GetPayload) error {
			if p.ID != "c-1" {
				return fmt.Errorf("no such case %q", p.ID)
			}
			if p.Result["notes"] == "entityui-probe" {
				mu.Lock()
				probes++
				mu.Unlock()
			}
			p.Result["secret"] = "****"
			return nil
		})
	}
	x := setup(t, map[string]entity.EntityConfig{"cases": cases}, Config{Entities: []string{"cases"}}, mask)
	x.insert("cases", map[string]any{"id": "c-1", "title": "Case one", "secret": "s", "status": "closed"})
	now := time.Now().UTC()
	for i := range 3 {
		x.seedAuditDiff(fmt.Sprintf("a%d", i), "", "cases", "update", "c-1", "admin-1", now.Add(time.Duration(i)*time.Second),
			`{"old":{"id":"c-1","title":"Case one","secret":"old-secret-value","status":"open"},"new":{"id":"c-1","title":"Case one","secret":"new-secret-value","status":"closed"}}`)
	}
	for _, p := range []string{"/admin/audit", "/admin"} {
		mu.Lock()
		probes = 0
		mu.Unlock()
		body := get(x.as(theAdmin), p).Body.String()
		mustNotContain(t, body, "secret-value")
		mustContain(t, body, `>Closed</span></ins>`)
		mu.Lock()
		if probes != 1 {
			t.Errorf("%s probed %d times, want 1", p, probes)
		}
		mu.Unlock()
	}
}

func TestAuditPageListsRows(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}}, nil)
	x.insert("posts", map[string]any{"id": "p-42", "title": "Launch notes", "status": "published"})
	now := time.Now().UTC()
	x.seedAuditDiff("a1", "", "posts", "update", "p-42", "admin-1", now,
		`{"old":{"title":"Launch notes","status":"draft"},"new":{"title":"Launch notes","status":"published"}}`)
	x.seedAuditDiff("a2", "", "posts", "delete", "p-43", "", now.Add(time.Second), `{"old":{"title":"Old & gone","status":"draft"}}`)
	x.seedAudit("a3", "", "billing", "create", "<b>raw</b>", "admin-1", now.Add(2*time.Second))
	body := get(x.as(theAdmin), "/admin/audit").Body.String()
	mustContain(t, body, `href="/admin/entities/posts/p-42"`, ">Launch notes</a>", "Old &amp; gone", `>Draft</span></del>`, `>Published</span></ins>`, "System", "billing")
	mustNotContain(t, body, `href="/admin/entities/posts/p-43"`, `fui-change-list__label">Title`, "<b>raw</b>")
}

func TestAuditChangesKeepBigIntegers(t *testing.T) {
	ledger := entity.EntityConfig{
		Table:  "ledger",
		Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}, {Name: "ref", Type: schema.Int}},
	}.WithTimestamps(false)
	x := setup(t, map[string]entity.EntityConfig{"ledger": ledger}, Config{Entities: []string{"ledger"}}, nil)
	x.insert("ledger", map[string]any{"id": "l-1", "title": "Wire", "ref": 7})
	x.seedAuditDiff("a1", "", "ledger", "update", "l-1", "admin-1", time.Now().UTC(),
		`{"old":{"title":"Wire","ref":7},"new":{"title":"Wire","ref":9007199254740993}}`)
	_, body, _ := strings.Cut(get(x.as(theAdmin), "/admin/audit").Body.String(), "<body")
	_, list, _ := strings.Cut(body, `data-cui-comp="ui-change-list"`)
	mustContain(t, list, "9007199254740993")
}

func TestAuditStaysInsideTheTenant(t *testing.T) {
	x := setup(t, nil, Config{}, nil)
	t0 := time.Now().UTC().Add(-time.Hour)
	x.seedAudit("a-1", "tenant-a", "docs", "create", "rec-tenant-a", "admin-a", t0)
	for i := range 3 {
		x.seedAudit(fmt.Sprintf("b-%d", i), "tenant-b", "billing", "update",
			fmt.Sprintf("rec-tenant-b-%d", i), "admin-b", t0.Add(time.Duration(i+1)*time.Minute))
	}
	a := asTenant(x.h, roleUser{id: "admin-a", roles: []string{"admin"}}, "tenant-a")
	for _, p := range []string{"/admin/audit", "/admin"} {
		body := get(a, p).Body.String()
		mustContain(t, body, "rec-tenant-a")
		mustNotContain(t, body, "rec-tenant-b", "admin-b")
	}
	mustContain(t, get(x.as(theAdmin), "/admin/audit").Body.String(), "rec-tenant-b-2")
}

func TestAuditLoadFailureIsLogged(t *testing.T) {
	var buf bytes.Buffer
	x := setup(t, nil, Config{AuditTable: "no_such_table", Logger: capturingLogger(&buf)}, nil)
	body := get(x.as(theAdmin), "/admin/audit").Body.String()
	mustNotContain(t, body, "no such table")
	mustContain(t, body, "fui-callout")
	mustContain(t, buf.String(), "no_such_table")
}

func TestAuditWriteFailureIsLogged(t *testing.T) {
	var buf bytes.Buffer
	r := newRBACEnv(t, Config{AuditTable: "no_such_table", Logger: capturingLogger(&buf)})
	if got := resultOf(t, post(r.as(theAdmin), "/admin/rbac/_grant", url.Values{"role": {"editor"}, "permission": {"posts:write"}})); got != "granted" {
		t.Fatalf("result = %q", got)
	}
	if !canAs(r.policy, "editor", "posts:write") {
		t.Fatal("grant did not apply")
	}
	mustContain(t, buf.String(), "audit write failed", "editor")
}

func TestAuditOpKindFoldsKeyedOps(t *testing.T) {
	for _, op := range []string{"transition:send", "transition:mark_paid", "state_override"} {
		if opVariant(op) != ui.StatusInfo || opIcon(op) != "repeat" {
			t.Errorf("%q variant=%v icon=%q", op, opVariant(op), opIcon(op))
		}
	}
	if got := opKind("transitional"); got != "transitional" {
		t.Errorf("opKind folded transitional: %q", got)
	}
}

func TestAuditDigestIDLinksNothing(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}}, nil)
	digest := "sha256:" + strings.Repeat("ab", 32)
	x.insert("posts", map[string]any{"id": digest, "title": "Planted", "status": "draft"})
	x.seedAudit("a1", "", "posts", "update", digest, "admin-1", time.Now().UTC())
	mustNotContain(t, get(x.as(theAdmin), "/admin/audit").Body.String(), "Planted", `href="/admin/entities/posts/sha256`)
}

func TestAuditNamesARecordOnlyTheElevationReads(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": lockedPosts()}, Config{Entities: []string{"posts"}}, nil)
	x.insert("posts", map[string]any{"id": "p1", "title": "Locked one", "status": "draft"})
	x.seedAudit("a1", "", "posts", "update", "p1", "u1", time.Now().UTC())
	mustContain(t, get(withPolicy(x.as(theAdmin)), "/admin/audit").Body.String(), "Locked one")
}

func TestAuditWithNoDatabaseIsLogged(t *testing.T) {
	var buf bytes.Buffer
	(&Battery{cfg: Config{Logger: capturingLogger(&buf)}}).appendAudit(context.Background(), "access", "grant", "editor", "u1", nil)
	mustContain(t, buf.String(), "no audit database", "editor")
}

func TestParseLimitIsCapped(t *testing.T) {
	for raw, want := range map[string]int{"": 50, "-3": 50, "x": 50, "20": 20, "5000": 1000} {
		if _, got := decodePage(url.Values{"limit": {raw}}, 50, opsMaxLimit); got != want {
			t.Errorf("decodePage limit %q = %d, want %d", raw, got, want)
		}
	}
}

func auditFilterEnv(t *testing.T) *env {
	t.Helper()
	return setup(t, map[string]entity.EntityConfig{"posts": postsConfig(), "notes": notesConfig()}, Config{Entities: []string{"posts", "notes"}}, nil)
}

func TestAuditFilterByActor(t *testing.T) {
	x := auditFilterEnv(t)
	seedAuditDays(x, time.Now().UTC())
	body := get(x.as(theAdmin), "/admin/audit?actor=u1").Body.String()
	if auditRowsShown(body) != 2 {
		t.Fatalf("actor=u1 showed %d rows, want 2", auditRowsShown(body))
	}
	mustNotContain(t, body, "r-day2")
}

func TestAuditFilterByEntityAndOp(t *testing.T) {
	x := auditFilterEnv(t)
	seedAuditDays(x, time.Now().UTC())
	body := get(x.as(theAdmin), "/admin/audit?entity=posts&op=delete").Body.String()
	if auditRowsShown(body) != 1 || !strings.Contains(body, "r-day2") {
		t.Fatalf("entity=posts&op=delete wrong rows")
	}
}

func TestAuditFilterByOpsPageOp(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}}, nil)
	now := time.Now().UTC()
	x.seedAudit("o1", "", "queue", "replay", "job-1", "u1", now)
	x.seedAudit("o2", "", "access", "grant", "editor", "u1", now)
	x.seedAudit("o3", "", "access", "assign-roles", "user-9", "u1", now)
	x.seedAudit("o4", "", "module", "module_disable", "billing", "u1", now)
	x.seedAudit("o5", "", "posts", "create", "p-1", "u1", now)
	for op, record := range map[string]string{"replay": "job-1", "grant": "editor", "assign-roles": "user-9", "module_disable": "billing"} {
		body := get(x.as(theAdmin), "/admin/audit?op="+op).Body.String()
		if auditRowsShown(body) != 1 || !strings.Contains(body, record) {
			t.Errorf("op=%s showed %d rows, want %s", op, auditRowsShown(body), record)
		}
		mustContain(t, body, `selected="" value="`+op+`"`)
	}
}

func TestAuditFilterByDateRange(t *testing.T) {
	x := auditFilterEnv(t)
	now := time.Now().UTC()
	seedAuditDays(x, now)
	day2 := now.AddDate(0, 0, -1).Format("2006-01-02")
	body := get(x.as(theAdmin), "/admin/audit?from="+day2+"&to="+day2).Body.String()
	if auditRowsShown(body) != 1 || !strings.Contains(body, "r-day2") {
		t.Fatalf("from=to=%s wrong rows", day2)
	}
	body = get(x.as(theAdmin), "/admin/audit?from="+day2).Body.String()
	if auditRowsShown(body) != 2 || strings.Contains(body, "r-day1") {
		t.Fatalf("from=%s wrong rows", day2)
	}
}

func TestAuditFiltersCombineWithAnd(t *testing.T) {
	x := auditFilterEnv(t)
	seedAuditDays(x, time.Now().UTC())
	if got := auditRowsShown(get(x.as(theAdmin), "/admin/audit?entity=notes&actor=u2").Body.String()); got != 0 {
		t.Fatalf("entity=notes&actor=u2 showed %d rows, want 0", got)
	}
}

func TestAuditFilterIgnoresBadValues(t *testing.T) {
	x := auditFilterEnv(t)
	seedAuditDays(x, time.Now().UTC())
	q := url.Values{"entity": {"nope"}, "op": {"rm -rf"}, "from": {"not-a-date"}, "to": {"31-12-2026"}, "actor": {strings.Repeat("x", 201)}}
	body := mustStatus(t, get(x.as(theAdmin), "/admin/audit?"+q.Encode()), http.StatusOK)
	if auditRowsShown(body) != 3 {
		t.Fatalf("invalid filters narrowed list: %d rows, want 3", auditRowsShown(body))
	}
	for _, param := range []string{"entity", "op", "from", "to", "actor"} {
		if !strings.Contains(body, `"`+param+`" was ignored`) && !strings.Contains(body, "&#34;"+param+"&#34; was ignored") && !strings.Contains(body, "&quot;"+param+"&quot; was ignored") {
			t.Errorf("no warning names ignored %q", param)
		}
	}
	mustContain(t, body, "fui-callout")
	if body := mustStatus(t, get(x.as(theAdmin), "/admin/audit?actor="+url.QueryEscape("a\x00b")), http.StatusOK); auditRowsShown(body) != 3 {
		t.Fatalf("control-byte actor showed %d rows, want 3", auditRowsShown(body))
	}
}

func TestAuditFilterInjectionActorMatchesNothing(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}}, nil)
	seedAuditDays(x, time.Now().UTC())
	body := mustStatus(t, get(x.as(theAdmin), "/admin/audit?actor="+url.QueryEscape("' OR 1=1 --")), http.StatusOK)
	if n := auditRowsShown(body); n != 0 {
		t.Fatalf("SECURITY: injection-shaped actor matched %d rows", n)
	}
}

func TestAuditFilterIgnoresInvalidActorUTF8(t *testing.T) {
	x := auditFilterEnv(t)
	seedAuditDays(x, time.Now().UTC())
	body := mustStatus(t, get(x.as(theAdmin), "/admin/audit?actor=u%FF"), http.StatusOK)
	if n := auditRowsShown(body); n != 3 {
		t.Errorf("invalid UTF-8 actor showed %d rows, want 3", n)
	}
	if !strings.Contains(body, "actor&#34; was ignored") && !strings.Contains(body, "actor&quot; was ignored") {
		t.Error("missing ignored-actor warning")
	}
}

func TestAuditFilterFormDraws(t *testing.T) {
	x := auditFilterEnv(t)
	body := get(x.as(theAdmin), "/admin/audit").Body.String()
	mustContain(t, body, `action="/admin/audit"`, `method="GET"`, `name="actor"`, `name="entity"`, `name="op"`, `name="from"`, `name="to"`, `type="date"`, `href="/admin/audit"`, `value="posts">Posts`, `value="notes">Notes`)
	body = get(x.as(theAdmin), "/admin/audit?entity=posts&op=delete&actor=u1").Body.String()
	mustContain(t, body, `selected="" value="posts"`, `selected="" value="delete"`, `value="u1"`, `<span class="fui-dropmenu__count" data-cui-internal="">3</span>`)
	_, markup, _ := strings.Cut(body, "<body")
	if !strings.Contains(markup, "fui-filter-toolbar--dropdown") || strings.Count(markup, "fui-filter-toolbar__apply") != 1 {
		t.Errorf("audit filters are not one Filters dropdown")
	}
}

func TestAuditFilterStillCapsRows(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}, AuditListLimit: 2}, nil)
	now := time.Now().UTC()
	for i, id := range []string{"c1", "c2", "c3"} {
		x.seedAudit(id, "", "posts", "create", "r-cap"+id, "u1", now.Add(time.Duration(i)*time.Second))
	}
	if n := auditRowsShown(get(x.as(theAdmin), "/admin/audit?actor=u1").Body.String()); n != 2 {
		t.Fatalf("capped page showed %d rows, want 2", n)
	}
}

func TestAuditPagesOlderRows(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}, AuditListLimit: 2}, nil)
	now := time.Now().UTC()
	for i, id := range []string{"a1", "a2", "a3", "a4", "a5"} {
		x.seedAudit(id, "", "posts", "create", "r-"+id, "u1", now.Add(time.Duration(i)*time.Second))
	}
	x.seedAudit("b1", "", "posts", "create", "r-other", "u2", now.Add(time.Minute))
	for _, c := range []struct {
		query string
		want  []string
	}{
		{"actor=u1", []string{"a5", "a4"}},
		{"actor=u1&p=2", []string{"a3", "a2"}},
		{"actor=u1&p=3", []string{"a1"}},
		{"actor=u1&p=99", []string{"a1"}},
	} {
		if got := auditIDsShown(get(x.as(theAdmin), "/admin/audit?"+c.query).Body.String()); !slices.Equal(got, c.want) {
			t.Errorf("%s shows %v, want %v", c.query, got, c.want)
		}
	}
	next := regexp.MustCompile(`<a[^>]*href="([^"]*)"[^>]*>3</a>`).FindStringSubmatch(get(x.as(theAdmin), "/admin/audit?actor=u1").Body.String())
	if next == nil {
		t.Fatal("first page has no link to page 3")
	}
	mustContain(t, html.UnescapeString(next[1]), "actor=u1", "p=3")
}

func TestAuditPagesBreakTimeTiesByID(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}, AuditListLimit: 2}, nil)
	now := time.Now().UTC()
	for _, id := range []string{"a2", "a4", "a1", "a3"} {
		x.seedAudit(id, "", "posts", "create", "r-"+id, "u1", now)
	}
	var got []string
	for _, p := range []string{"1", "2"} {
		got = append(got, auditIDsShown(get(x.as(theAdmin), "/admin/audit?p="+p).Body.String())...)
	}
	if want := []string{"a4", "a3", "a2", "a1"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestAuditNamesAccessChanges(t *testing.T) {
	x, userID := activityEnv(t)
	now := time.Now().UTC()
	for i, r := range []struct{ op, record, diff string }{
		{"grant", "billing", `{"permission":"plans:write"}`},
		{"revoke", "support", `{"permission":"queue:read"}`},
		{"grant-refused", "ops", `{"permission":"users:delete"}`},
		{"revoke-refused", "ops", `{"permission":"users:read"}`},
		{"assign-roles", userID, `{"roles":["billing","support"]}`},
		{"assign-roles-refused", userID, `{"roles":["admin"],"refused_role":"admin"}`},
		{"assign-roles", "u-gone", `{"roles":[]}`},
		{"grant", "nodetail", ``},
		{"grant", "noperm", `{}`},
	} {
		x.seedAuditDiff("ac"+strconv.Itoa(i), "", "access", r.op, r.record, userID, now.Add(-time.Duration(i)*time.Minute), r.diff)
	}
	body := get(x.as(theAdmin), "/admin/audit").Body.String()
	mustContain(t, body, "Role · </span>billing", "User · </span>ada@example.com", ">billing</span>", "Refused to assign <code", "User · </span>u-gone", "No roles")
	for _, pat := range []string{
		`Granted <code[^>]*>plans:write</code>`, `Revoked <code[^>]*>queue:read</code>`,
		`Refused to grant <code[^>]*>users:delete</code>`, `Refused to revoke <code[^>]*>users:read</code>`,
		`Refused to assign <code[^>]*>admin</code>`, `access <code[^>]*>nodetail</code>`, `access <code[^>]*>noperm</code>`,
	} {
		if !regexp.MustCompile(pat).MatchString(body) {
			t.Errorf("audit page does not match %q", pat)
		}
	}
}

func TestAuditNamesBulkRuns(t *testing.T) {
	x, userID := activityEnv(t)
	now := time.Now().UTC()
	for i, d := range []string{
		`{"action":"delete","count":2,"done":2,"skipped":0,"failed":0,"status":"done"}`,
		`{"action":"restore","count":3,"done":1,"skipped":2,"failed":0,"status":"done"}`,
		`{"action":"set:status:published","count":1,"done":0,"skipped":0,"failed":1,"status":"done"}`,
		`{"action":"archive","count":2,"done":2,"skipped":0,"failed":0,"status":"done"}`,
		`not json`,
	} {
		id := "bk" + strconv.Itoa(i)
		x.seedAuditDiff(id, "", "posts", "bulk", "run-"+id, userID, now.Add(-time.Duration(i)*time.Minute), d)
	}
	body := get(x.as(theAdmin), "/admin/audit").Body.String()
	mustContain(t, body, ">2 posts<", "Deleted", ">3 posts<", "Restored", "2 skipped", ">1 post<", "Updated", "1 failed", "run-bk3", "run-bk4", "fui-data-table--responsive-cards")
	mustNotContain(t, body, "run-bk0", "run-bk1", "run-bk2")
}

func TestAuditHidesOtherOwnersRecords(t *testing.T) {
	memos := entity.EntityConfig{
		Table:  "memos",
		Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}, {Name: "user_id", Type: schema.String, Hidden: true}},
		Scope:  &entity.ScopeConfig{OwnerField: "user_id"},
	}.WithTimestamps(false)
	x := setup(t, map[string]entity.EntityConfig{"memos": memos}, Config{Entities: []string{"memos"}}, nil)
	x.insert("memos", map[string]any{"id": "m1", "title": "Mine now", "user_id": "admin-1"})
	x.insert("memos", map[string]any{"id": "m2", "title": "Their plan now", "user_id": "u2"})
	now := time.Now().UTC()
	x.seedAuditDiff("a1", "", "memos", "update", "m1", "admin-1", now, `{"old":{"title":"Mine before"},"new":{"title":"Mine now"}}`)
	x.seedAuditDiff("a2", "", "memos", "update", "m2", "u2", now.Add(time.Second), `{"old":{"title":"Their plan before"},"new":{"title":"Their plan now"}}`)
	x.seedAuditDiff("a3", "", "memos", "delete", "m3", "u2", now.Add(2*time.Second), `{"old":{"title":"Their gone memo","user_id":"u2"}}`)
	x.seedAuditDiff("a4", "", "memos", "delete", "m4", "admin-1", now.Add(3*time.Second), `{"old":{"title":"My gone memo","user_id":"admin-1"}}`)
	me := asTenant(x.h, &auth.BasicUser{ID: "admin-1", Email: "admin@example.com", Roles: []string{"admin"}}, "")
	for _, page := range []string{"/admin/audit", "/admin"} {
		body := get(me, page).Body.String()
		mustNotContain(t, body, "Their plan", "Their gone memo")
		mustContain(t, body, "Mine now", "Mine before", "My gone memo")
	}
	cross := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		me.ServeHTTP(w, r.WithContext(owner.AllowCrossOwner(r.Context())))
	})
	mustContain(t, get(cross, "/admin/audit").Body.String(), "Their gone memo")
}

const (
	hooksOpen = iota
	hooksRestrict
	hooksFail
)

func purgedAuditEnv(t *testing.T, mode int) http.Handler {
	t.Helper()
	notes := entity.EntityConfig{Table: "notes", Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}}}.WithTimestamps(false)
	hooks := func(x *env, _ *Config) {
		scope := func(_ context.Context, data any) error {
			if mode == hooksOpen {
				return nil
			}
			if mode == hooksFail {
				return errors.New("scope lookup failed")
			}
			switch p := data.(type) {
			case *hook.ListPayload:
				p.AddWhere("title <> $1", "x")
			case *hook.GetPayload:
				p.AddWhere("title <> $1", "x")
			}
			return nil
		}
		reg := x.app.HookRegistry("notes")
		reg.RegisterHook(hook.BeforeList, scope)
		reg.RegisterHook(hook.BeforeGet, scope)
	}
	x := setup(t, map[string]entity.EntityConfig{"notes": notes}, Config{Entities: []string{"notes"}}, hooks)
	x.seedAuditDiff("a-gone", "", "notes", "update", "n-gone", "admin-1", time.Now().UTC(), `{"old":{"title":"PURGED old title"},"new":{"title":"PURGED new title"}}`)
	return withPolicy(x.as(theAdmin))
}

func TestAuditPurgedRecordFollowsHooks(t *testing.T) {
	for _, mode := range []int{hooksRestrict, hooksFail, hooksOpen} {
		restrict := mode != hooksOpen
		body := serve(purgedAuditEnv(t, mode), preq(http.MethodGet, "/admin/audit", "")).Body.String()
		if restrict && !strings.Contains(body, "n-gone") {
			t.Errorf("mode %d: restricted viewer lost id", mode)
		}
		if shown := strings.Contains(body, "PURGED"); restrict && shown {
			t.Errorf("SECURITY: mode %d: restricted viewer saw purged values", mode)
		} else if !restrict && !shown {
			t.Errorf("unrestricted viewer lost purged record values")
		}
	}
}
