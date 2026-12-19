package crud

import (
	"context"
	"errors"
	"maps"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/hook"
)

// issueEvent is an updated event for one seeded issue, stamped as a write
// of that row would stamp it.
func issueEvent(ch *CrudHandler, id, owner, tenantID, status string) event.Event {
	record := map[string]any{"id": id, "owner": owner, "tenant_id": tenantID, "status": status, "secret": "s"}
	return event.Event{Type: event.EntityUpdated, Data: ch.eventData(context.Background(), record)}
}

// TestReaderRefusesWhatTheRouteRefuses: each gate the list and get routes
// run before their query refuses every Reader method, an empty relation
// page included, and the same caller with the gate satisfied gets through.
func TestReaderRefusesWhatTheRouteRefuses(t *testing.T) {
	cases := []struct {
		name            string
		cfg             func() entity.EntityConfig
		denied, allowed context.Context
	}{
		{
			name:    "sign-in",
			cfg:     readerIssuesConfig,
			denied:  context.Background(),
			allowed: ctxWithUser("alice"),
		},
		{
			name: "access-read",
			cfg: func() entity.EntityConfig {
				cfg := readerIssuesConfig()
				cfg.Exposure.Access = entity.AccessControl{Read: "issues:read"}
				return cfg
			},
			denied:  ctxWithUser("alice"),
			allowed: withPermission(ctxWithUser("alice"), "issues:read"),
		},
		{
			name: "owner",
			cfg: func() entity.EntityConfig {
				cfg := readerIssuesConfig()
				cfg.Scope = &entity.ScopeConfig{OwnerField: "owner"}
				return cfg
			},
			denied:  context.Background(),
			allowed: ctxWithUser("alice"),
		},
		{
			name: "tenant",
			cfg: func() entity.EntityConfig {
				cfg := readerIssuesConfig()
				cfg.Scope = &entity.ScopeConfig{MultiTenant: true}
				return cfg
			},
			denied:  ctxWithUser("alice"),
			allowed: aliceT1(),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newReaderFixture(t, tc.cfg(), readerLinksConfig())
			f.seedTracker(t)
			ch := f.handler(f.issues)
			ev := issueEvent(ch, "i1", "alice", "t1", "open")

			assertReaderRefuses(t, ch.Reader(tc.denied), ev)
			assertReaderAllows(t, ch.Reader(tc.allowed), ev)
		})
	}
}

// assertReaderRefuses checks that every Reader method refuses r's caller.
func assertReaderRefuses(t *testing.T, r *Reader, ev event.Event) {
	t.Helper()
	if _, err := r.Get("i1"); !IsNotFound(err) {
		t.Errorf("Get: err = %v, want not found", err)
	}
	refused := map[string]error{}
	_, refused["List"] = r.List(ListOptions{})
	_, refused["Count"] = r.Count(ListOptions{})
	_, refused["Exists"] = r.Exists(ListOptions{})
	_, refused["CountRelated on an empty page"] = r.CountRelated("blocks", nil, ListOptions{})
	_, refused["CountRelated"] = r.CountRelated("blocks", []string{"i1"}, ListOptions{})
	_, refused["CountRelated blocked_by"] = r.CountRelated("blocked_by", []string{"i1"}, ListOptions{})
	for method, err := range refused {
		if !errors.Is(err, ErrForbidden) {
			t.Errorf("%s: err = %v, want ErrForbidden", method, err)
		}
	}
	if _, ok := r.ProjectEvent(ev); ok {
		t.Error("ProjectEvent projected an event for a refused caller")
	}
}

// assertReaderAllows checks that every Reader method serves r's caller.
func assertReaderAllows(t *testing.T, r *Reader, ev event.Event) {
	t.Helper()
	if _, err := r.Get("i1"); err != nil {
		t.Errorf("allowed Get: %v", err)
	}
	if n, err := r.Count(ListOptions{}); err != nil || n == 0 {
		t.Errorf("allowed Count = %d, %v", n, err)
	}
	if ok, err := r.Exists(ListOptions{}); err != nil || !ok {
		t.Errorf("allowed Exists = %v, %v", ok, err)
	}
	if m, err := r.CountRelated("blocks", []string{"i1"}, ListOptions{}); err != nil || m["i1"] == 0 {
		t.Errorf("allowed CountRelated = %v, %v", m, err)
	}
	if _, ok := r.ProjectEvent(ev); !ok {
		t.Error("allowed ProjectEvent refused")
	}
}

// assertHiddenLikeMissing checks that row id reads as a missing row through
// Get, Exists and Count.
func assertHiddenLikeMissing(t *testing.T, r *Reader, id, why string, missingErr error) {
	t.Helper()
	if _, err := r.Get(id); !IsNotFound(err) || err.Error() != missingErr.Error() {
		t.Errorf("Get(%s) hidden by %s: err = %v, want the missing-row error %v", id, why, err, missingErr)
	}
	eq := ListOptions{Filters: []filter.ParsedFilter{{Field: "id", Op: filter.OpEq, Value: id}}}
	if ok, err := r.Exists(eq); err != nil || ok {
		t.Errorf("Exists(id=%s) hidden by %s = %v, %v", id, why, ok, err)
	}
	if n, err := r.Count(eq); err != nil || n != 0 {
		t.Errorf("Count(id=%s) hidden by %s = %d, %v", id, why, n, err)
	}
}

// TestReaderHidesEveryScopedRow: owner, tenant, soft delete, ReadScope and
// the Before hooks each hide one seeded issue from Get, List, Count, Exists
// and ProjectEvent, and a hidden row reads exactly as a missing one.
func TestReaderHidesEveryScopedRow(t *testing.T) {
	f := newReaderFixture(t, scopedIssuesConfig(), readerLinksConfig())
	f.seedTracker(t)
	f.hideClosed()
	ch := f.handler(f.issues)
	r := ch.Reader(aliceT1())

	hidden := map[string]string{"i3": "hook", "i4": "owner", "i5": "soft delete", "i6": "tenant", "i7": "read scope"}
	_, missingErr := r.Get("no-such-issue")
	if !IsNotFound(missingErr) {
		t.Fatalf("Get of a missing id: %v", missingErr)
	}
	for id, why := range hidden {
		assertHiddenLikeMissing(t, r, id, why, missingErr)
	}

	rows, err := r.List(ListOptions{Sorts: []filter.ParsedSort{{Field: "id"}}})
	if err != nil {
		t.Fatal(err)
	}
	if got := joinedIDs(rows); got != "i1,i2,i8" {
		t.Errorf("List = %s, want i1,i2,i8", got)
	}
	if n, err := r.Count(ListOptions{}); err != nil || n != 3 {
		t.Errorf("Count = %d, %v, want 3", n, err)
	}
	if _, err := r.Get("i2"); err != nil {
		t.Errorf("Get(i2): %v", err)
	}

	events := map[string]event.Event{
		"i3": issueEvent(ch, "i3", "alice", "t1", "closed"),
		"i4": issueEvent(ch, "i4", "bob", "t1", "open"),
		"i6": issueEvent(ch, "i6", "alice", "t2", "open"),
		"i7": issueEvent(ch, "i7", "alice", "t1", "draft"),
	}
	for id, ev := range events {
		if _, ok := r.ProjectEvent(ev); ok {
			t.Errorf("ProjectEvent(%s) hidden by %s was projected", id, hidden[id])
		}
	}
	if _, ok := r.ProjectEvent(issueEvent(ch, "i2", "alice", "t1", "open")); !ok {
		t.Error("ProjectEvent(i2) refused a visible row")
	}
}

// TestReaderEmptyEntity: Count, Exists and CountRelated over an entity with
// no rows answer zero, false and a zero per id.
func TestReaderEmptyEntity(t *testing.T) {
	f := newReaderFixture(t, scopedIssuesConfig(), readerLinksConfig())
	r := f.handler(f.issues).Reader(aliceT1())
	if n, err := r.Count(ListOptions{}); err != nil || n != 0 {
		t.Errorf("Count = %d, %v", n, err)
	}
	if ok, err := r.Exists(ListOptions{}); err != nil || ok {
		t.Errorf("Exists = %v, %v", ok, err)
	}
	m, err := r.CountRelated("blocks", []string{"i1", "i1", ""}, ListOptions{})
	if err != nil || !maps.Equal(m, map[string]int{"i1": 0, "": 0}) {
		t.Errorf("CountRelated = %v, %v, want map[:0 i1:0]", m, err)
	}
	if m, err := r.CountRelated("blocks", nil, ListOptions{}); err != nil || len(m) != 0 {
		t.Errorf("CountRelated(nil) = %v, %v", m, err)
	}
}

// tagRows is an After hook writing phase into each result row's "seen", and
// setting *sawMark when its context carries the opt-in or a Reader's mark.
func tagRows(phase string, sawMark *bool) func(context.Context, any) error {
	return func(ctx context.Context, data any) error {
		if readHooksEnabled(ctx) || inScopedReader(ctx) {
			*sawMark = true
		}
		switch p := data.(type) {
		case *hook.GetPayload:
			p.Result["seen"] = phase
		case *hook.ListPayload:
			for _, row := range p.Results {
				row["seen"] = phase
			}
		}
		return nil
	}
}

// TestReaderRunsMasksAndAfterHooks: Get, List and ProjectEvent mask and run
// the After hooks as GET does, and no hook sees the read-hook opt-in or
// the Reader's mark.
func TestReaderRunsMasksAndAfterHooks(t *testing.T) {
	cfg := readerIssuesConfig()
	cfg.Fields[2].Mask = func(context.Context, any) any { return "***" }
	f := newReaderFixture(t, cfg, readerLinksConfig())
	f.seedTracker(t)
	sawMark := false
	tag := func(phase string) func(context.Context, any) error { return tagRows(phase, &sawMark) }
	f.hooks["issues"].RegisterHook(hook.AfterGet, tag("get"))
	f.hooks["issues"].RegisterHook(hook.AfterList, tag("list"))
	ch := f.handler(f.issues)
	r := ch.Reader(ctxWithUser("alice"))

	row, err := r.Get("i1")
	if err != nil {
		t.Fatal(err)
	}
	if row["secret"] != "***" || row["seen"] != "get" {
		t.Errorf("Get = %v, want secret masked and AfterGet run", row)
	}
	rows, err := r.List(ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row["secret"] != "***" || row["seen"] != "list" {
			t.Errorf("List row %v, want secret masked and AfterList run", row)
		}
	}
	seen, ok := r.ProjectEvent(issueEvent(ch, "i1", "alice", "", "open"))
	if !ok {
		t.Fatal("ProjectEvent refused")
	}
	record := seen.Data.(map[string]any)["record"].(map[string]any)
	if record["secret"] != "***" || record["seen"] != "get" {
		t.Errorf("projected record %v, want secret masked and AfterGet run", record)
	}
	if sawMark {
		t.Error("a hook saw the read-hook opt-in or the Reader's mark on its context")
	}
}

// TestReaderProjectEventRefusesOtherEvents: an event of another entity, of
// another version, or that is not a lifecycle event is refused.
func TestReaderProjectEventRefusesOtherEvents(t *testing.T) {
	f := newReaderFixture(t, readerIssuesConfig(), readerLinksConfig())
	ch := f.handler(f.issues)
	r := ch.Reader(ctxWithUser("alice"))
	good := issueEvent(ch, "i1", "alice", "", "open")
	if _, ok := r.ProjectEvent(good); !ok {
		t.Fatal("ProjectEvent refused its own entity's event")
	}
	withData := func(key string, v any) event.Event {
		data := map[string]any{}
		for k, val := range good.Data.(map[string]any) {
			data[k] = val
		}
		data[key] = v
		return event.Event{Type: good.Type, Data: data}
	}
	for name, ev := range map[string]event.Event{
		"other entity":  withData(event.DataKeyEntity, "issue_links"),
		"other version": withData(event.DataKeyVersion, "v2"),
		"no entity":     withData(event.DataKeyEntity, ""),
		"not lifecycle": {Type: "issues.archived", Data: good.Data},
		"no data":       {Type: event.EntityUpdated},
	} {
		if _, ok := r.ProjectEvent(ev); ok {
			t.Errorf("%s: projected", name)
		}
	}
}

// TestReaderIncludesAndNestedFiltersCheckTheTarget: under a Reader an
// include or nested filter reaches a CRUD-off target, scoped to the rows
// the caller may read, and is refused when the caller may not read the
// target at all.
func TestReaderIncludesAndNestedFiltersCheckTheTarget(t *testing.T) {
	links := readerLinksConfig()
	links.Exposure.Access = entity.AccessControl{Read: "links:read"}
	f := newReaderFixture(t, scopedIssuesConfig(), links)
	f.seedTracker(t)
	f.hideClosed()
	ch := f.handler(f.issues)
	nested := ListOptions{NestedFilters: []NestedFilter{{Relation: "outgoing", Field: "blocked_id", Value: "i1"}}}

	denied := ch.Reader(aliceT1())
	if _, err := denied.Get("i1", "outgoing"); err == nil {
		t.Error("an include of an unreadable target was served")
	}
	if _, err := denied.List(nested); err == nil {
		t.Error("a nested filter over an unreadable target was served")
	}
	incl := ListOptions{Includes: []string{"outgoing"}}
	if _, err := denied.List(incl); err == nil {
		t.Error("List with an include of an unreadable target was served")
	}
	if _, err := denied.Count(incl); err == nil {
		t.Error("Count with an include of an unreadable target was served")
	}
	if _, err := denied.Exists(incl); err == nil {
		t.Error("Exists with an include of an unreadable target was served")
	}
	if _, err := denied.CountRelated("outgoing", []string{"i1"}, ListOptions{}); !errors.Is(err, ErrForbidden) {
		t.Errorf("CountRelated over an unreadable target: %v, want ErrForbidden", err)
	}
	if _, err := denied.CountRelated("blocks", []string{"i1"}, ListOptions{}); !errors.Is(err, ErrForbidden) {
		t.Errorf("CountRelated through an unreadable pivot: %v, want ErrForbidden", err)
	}

	r := ch.Reader(withPermission(aliceT1(), "links:read"))
	row, err := r.Get("i1", "blocks")
	if err != nil {
		t.Fatal(err)
	}
	blocks, _ := row["blocks"].([]map[string]any)
	if len(blocks) != 1 || blocks[0]["id"] != "i2" {
		t.Errorf("i1 blocks %v, want only i2", row["blocks"])
	}
	rows, err := r.List(nested)
	if err != nil {
		t.Fatal(err)
	}
	if got := joinedIDs(rows); got != "i2" {
		t.Errorf("issues with an outgoing link to i1 = %s, want i2", got)
	}
}
