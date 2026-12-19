package livehub

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/liveseam"
)

// projectHub is a hub with channel project/{id} fed by issues.project_id
// and by projects.id.
func projectHub(t *testing.T, join func(ctx context.Context, p map[string]string) (string, error)) (*Hub, *ChannelSpec) {
	t.Helper()
	h := newTestHub(newMemStore())
	c := testChannel(h, "project/{id}", join)
	h.AddSource(c, "issues", map[string]string{"project_id": "id"})
	h.AddSource(c, "projects", map[string]string{"id": "id"})
	return h, c
}

// A change bumps each address its By values fill, naming the record by
// its tag at the generation of the stream's membership.
func TestChangeBumpsItsAddressesWithRecordTags(t *testing.T) {
	h, _ := projectHub(t, nil)
	_, mb, _ := admit(t, h, asUser("u1"), "project/1", "project/2", "project/3")
	h.Changed(context.Background(), "issues", "9", map[string]any{"project_id": "1"})
	got := mb.takeBumps()
	if len(got) != 1 || got[0].Addr != "project/1" || got[0].Commit == "" || got[0].Gen != mb.gens["project/1"] {
		t.Fatalf("bumps %+v, want project/1 at its generation", got)
	}
	if want := h.tag("", "issues", "9"); !slices.Equal(got[0].Tags, []string{want}) || want == "" {
		t.Fatalf("tags %v, want [%s]", got[0].Tags, want)
	}

	// Old and new values both bump.
	h.Changed(context.Background(), "issues", "9", map[string]any{"project_id": []any{"1", 2}})
	if got := mb.bumped(); !slices.Equal(got, []string{"project/1", "project/2"}) {
		t.Fatalf("a move bumped %v, want both projects", got)
	}
	// The key column falls back to the change's id.
	h.Changed(context.Background(), "projects", "3", nil)
	if got := mb.takeBumps(); len(got) != 1 || got[0].Addr != "project/3" || got[0].Tags == nil {
		t.Fatalf("a project write bumped %+v, want project/3, keyed", got)
	}
}

// A By value the change does not know bumps every joined address of the
// pattern, unkeyed: the page re-reads everything that follows them.
func TestUnknownByValueBumpsEveryJoinedAddressUnkeyed(t *testing.T) {
	h, _ := projectHub(t, nil)
	_, mb, _ := admit(t, h, asUser("u1"), "project/1", "project/2")
	h.Changed(context.Background(), "issues", "9", nil)
	got := mb.takeBumps()
	if len(got) != 2 {
		t.Fatalf("bumps %+v, want both joined projects", got)
	}
	for _, b := range got {
		if b.Tags != nil {
			t.Fatalf("an unknown By value bumped %s keyed: %v", b.Addr, b.Tags)
		}
	}
}

// A pattern param no From column maps is a wildcard: the change bumps
// every joined address agreeing on the params it knows, keyed.
func TestUnmappedParamMatchesJoinedAddresses(t *testing.T) {
	h := newTestHub(newMemStore())
	c := testChannel(h, "org/{org}/project/{id}", nil)
	h.AddSource(c, "issues", map[string]string{"project_id": "id"})
	_, mb, _ := admit(t, h, asUser("u1"), "org/a/project/1", "org/b/project/1", "org/a/project/2")
	h.Changed(context.Background(), "issues", "9", map[string]any{"project_id": "1"})
	got := mb.takeBumps()
	var addrs []string
	for _, b := range got {
		addrs = append(addrs, b.Addr)
		if b.Tags == nil {
			t.Fatalf("a wildcard match bumped %s unkeyed", b.Addr)
		}
	}
	slices.Sort(addrs)
	if !slices.Equal(addrs, []string{"org/a/project/1", "org/b/project/1"}) {
		t.Fatalf("bumped %v", addrs)
	}
}

// A change spelling out more than maxFanAddrs addresses matches the
// joined ones instead of building each.
func TestManyValuesMatchTheJoinedAddresses(t *testing.T) {
	h, _ := projectHub(t, nil)
	_, mb, _ := admit(t, h, asUser("u1"), "project/3", "project/40")
	var vals []any
	for i := range maxFanAddrs + 4 {
		vals = append(vals, i)
	}
	h.Changed(context.Background(), "issues", "9", map[string]any{"project_id": vals})
	if got := mb.bumped(); !slices.Equal(got, []string{"project/3"}) {
		t.Fatalf("bumped %v, want project/3", got)
	}
}

// Past maxTagsPerKey records one address's bump in one commit is
// unkeyed.
func TestTagCapMakesTheBumpUnkeyed(t *testing.T) {
	h, _ := projectHub(t, nil)
	_, mb, _ := admit(t, h, asUser("u1"), "project/1", "project/2")
	g := &group{}
	for i := range maxTagsPerKey + 1 {
		g.C = append(g.C, wireChange{E: "issues", I: fmt.Sprint(i), V: map[string][]string{"project_id": {"1"}}})
	}
	g.C = append(g.C, wireChange{E: "issues", I: "x", V: map[string][]string{"project_id": {"2"}}})
	h.deliver("c1", []*group{g})
	for _, b := range mb.takeBumps() {
		switch {
		case b.Addr == "project/1" && b.Tags != nil:
			t.Fatalf("project/1 got %d tags past the cap", len(b.Tags))
		case b.Addr == "project/2" && len(b.Tags) != 1:
			t.Fatalf("project/2 got tags %v, want one", b.Tags)
		}
	}
}

// An entity a commit wrote past the specific-change bound bumps every
// joined address it feeds, unkeyed.
func TestWideEntityBumpsEveryAddressItFeeds(t *testing.T) {
	h, _ := projectHub(t, nil)
	other := testChannel(h, "team/{id}", nil)
	_, mb, _ := admit(t, h, asUser("u1"), "project/1", "project/2", "team/1")
	_ = other
	h.deliver("c1", []*group{{W: []string{"issues"}}})
	got := mb.takeBumps()
	var addrs []string
	for _, b := range got {
		addrs = append(addrs, b.Addr)
		if b.Tags != nil {
			t.Fatal("a wide bump was keyed")
		}
	}
	slices.Sort(addrs)
	if !slices.Equal(addrs, []string{"project/1", "project/2"}) {
		t.Fatalf("a wide issues write bumped %v", addrs)
	}
}

// Two tenants with equal ids never meet: a write in one bumps only its
// own tenant's streams, and its record tags differ.
func TestTwoTenantsWithEqualIDsNeverMeet(t *testing.T) {
	h, _ := projectHub(t, nil)
	_, a, _ := admit(t, h, inTenant(asUser("u1"), "t1"), "project/1")
	_, b, _ := admit(t, h, inTenant(asUser("u1"), "t2"), "project/1")
	h.Changed(inTenant(context.Background(), "t1"), "issues", "9", map[string]any{"project_id": "1"})
	h.Changed(inTenant(context.Background(), "t1"), "issues", "9", nil)
	if len(b.takeBumps()) != 0 {
		t.Fatal("a write in t1 reached a stream in t2")
	}
	if len(a.takeBumps()) != 2 {
		t.Fatal("a write in t1 missed its own stream")
	}
	if h.tag("t1", "issues", "9") == h.tag("t2", "issues", "9") {
		t.Fatal("one record id tags alike in two tenants")
	}
}

// NotifyTo reaches only the members whose audience it names, and refuses
// Deny, no audience, or more than maxAudiences.
func TestNotifyToReachesOnlyItsAudiences(t *testing.T) {
	h, c := projectHub(t, func(ctx context.Context, _ map[string]string) (string, error) {
		if viewer(ctx) == "owner" {
			return "owner", nil
		}
		return "member", nil
	})
	_, owner, _ := admit(t, h, asUser("owner"), "project/1")
	_, member, _ := admit(t, h, asUser("u2"), "project/1")
	p := map[string]string{"id": "1"}
	if err := h.NotifyTo(context.Background(), c, p, []string{"owner", "owner"}); err != nil {
		t.Fatal(err)
	}
	if len(owner.takeBumps()) != 1 || len(member.takeBumps()) != 0 {
		t.Fatal("NotifyTo(owner) did not reach exactly the owner")
	}
	if err := h.Notify(context.Background(), c, p); err != nil {
		t.Fatal(err)
	}
	if len(owner.takeBumps()) != 1 || len(member.takeBumps()) != 1 {
		t.Fatal("Notify did not reach every member")
	}
	many := make([]string, maxAudiences+1)
	for i := range many {
		many[i] = fmt.Sprint("a", i)
	}
	for name, to := range map[string][]string{"none": nil, "deny": {"owner", Deny}, "too many": many} {
		if h.NotifyTo(context.Background(), c, p, to) == nil {
			t.Errorf("NotifyTo with %s audiences was accepted", name)
		}
	}
	if h.Notify(context.Background(), c, map[string]string{}) == nil {
		t.Error("Notify with a missing param was accepted")
	}
}

// Send moves the value from prev to rev: every member gets the patch,
// with an empty tag list since it names no record.
func TestSendDeliversThePatch(t *testing.T) {
	h, c := projectHub(t, nil)
	h.SetValues(c, func(context.Context, map[string]string, string) (uint64, map[string]any, error) {
		return 1, map[string]any{"n": 1}, nil
	})
	_, mb, _ := admit(t, h, asUser("u1"), "project/1")
	if err := h.Send(context.Background(), c, map[string]string{"id": "1"}, 1, 2, map[string]any{"n": 2}); err != nil {
		t.Fatal(err)
	}
	got := mb.takeBumps()
	if len(got) != 1 || got[0].Prev != "1" || got[0].Rev != "2" || string(got[0].Patch) != `{"n":2}` || got[0].Tags == nil || len(got[0].Tags) != 0 {
		t.Fatalf("bumps %+v, want the patch from 1 to 2 with no tags", got)
	}
	p := map[string]string{"id": "1"}
	for name, err := range map[string]error{
		"rev not newer": h.Send(context.Background(), c, p, 2, 2, nil),
		"forbidden key": h.Send(context.Background(), c, p, 2, 3, map[string]any{"a": map[string]any{"__proto__": 1}}),
		"past MaxPatch": h.Send(context.Background(), c, p, 2, 3, map[string]any{"a": strings.Repeat("x", MaxPatch)}),
		"missing param": h.Send(context.Background(), c, map[string]string{}, 2, 3, nil),
	} {
		if err == nil {
			t.Errorf("Send with %s was accepted", name)
		}
	}
	plain := testChannel(h, "plain/{id}", nil)
	if h.Send(context.Background(), plain, p, 1, 2, nil) == nil {
		t.Error("Send on a channel with no Values was accepted")
	}
}

// CheckEachChange holds each bump until the member's join reruns.
func TestCheckEachChangeHoldsTheBump(t *testing.T) {
	h, c := projectHub(t, nil)
	h.SetEachChange(c)
	_, mb, _ := admit(t, h, asUser("u1"), "project/1")
	h.Changed(context.Background(), "issues", "9", map[string]any{"project_id": "1"})
	if got := mb.takeBumps(); len(got) != 1 || !got[0].Check {
		t.Fatalf("bumps %+v, want one held for a check", got)
	}
}

// A RecheckOn column rechecks the users its old and new values name,
// before the commit's bumps; an unknown value rechecks the tenant.
func TestRecheckOnRechecksTheUsersItNames(t *testing.T) {
	h, _ := projectHub(t, nil)
	h.RegisterRecheckOn("issues", "assignee")
	_, u1, _ := admit(t, h, asUser("u1"), "project/1")
	_, u2, _ := admit(t, h, asUser("u2"), "project/2")
	_, other, _ := admit(t, h, inTenant(asUser("u1"), "t2"), "project/1")
	h.Changed(context.Background(), "issues", "9", map[string]any{"project_id": "1", "assignee": []any{"u1", nil}})
	if got := u1.log; !slices.Equal(got, []string{"check", "bump project/1"}) {
		t.Fatalf("u1 saw %v, want the check before the bump", got)
	}
	if got := u1.takeChecks(); got[0].then != liveseam.ThenRecheck || got[0].addrs != nil {
		t.Fatalf("u1's check %+v, want every membership then a recheck frame", got)
	}
	if len(u2.takeChecks()) != 0 || len(other.takeChecks()) != 0 {
		t.Fatal("a recheck of u1 reached another user or tenant")
	}
	h.Changed(context.Background(), "issues", "9", map[string]any{"project_id": "1"})
	if len(u1.takeChecks()) != 1 || len(u2.takeChecks()) != 1 || len(other.takeChecks()) != 0 {
		t.Fatal("an unknown RecheckOn value did not recheck exactly the tenant's streams")
	}
}

// RecheckAddress reruns the join of every member of one address and
// asks for no frame of its own; RecheckUser reruns all of a user's.
func TestExplicitRechecks(t *testing.T) {
	h, c := projectHub(t, nil)
	_, a, _ := admit(t, h, asUser("u1"), "project/1", "project/2")
	_, b, _ := admit(t, h, asUser("u2"), "project/2")
	if err := h.RecheckAddress(context.Background(), c, map[string]string{"id": "2"}); err != nil {
		t.Fatal(err)
	}
	for _, mb := range []*fakeMailbox{a, b} {
		if got := mb.takeChecks(); len(got) != 1 || !slices.Equal(got[0].addrs, []string{"project/2"}) || got[0].then != liveseam.ThenNothing {
			t.Fatalf("checks %+v, want project/2 only", got)
		}
	}
	if err := h.RecheckUser(context.Background(), "u2"); err != nil {
		t.Fatal(err)
	}
	if len(a.takeChecks()) != 0 || len(b.takeChecks()) != 1 {
		t.Fatal("RecheckUser(u2) did not reach exactly u2")
	}
	if h.RecheckUser(context.Background(), "") == nil {
		t.Fatal("RecheckUser with no user was accepted")
	}
}

// An empty param value is a value like any other: group/{name} joins
// group/ for name "", and a record moving from "" to "blue" bumps group/
// and group/blue, on the stream and in the writer's receipt, whether the
// change spells the addresses out or matches the joined ones.
func TestEmptyParamValueBumpsItsAddress(t *testing.T) {
	h := newTestHub(newMemStore())
	c := testChannel(h, "group/{name}", nil)
	h.AddSource(c, "items", map[string]string{"grp": "name"})
	org := testChannel(h, "org/{org}/group/{name}", nil)
	h.AddSource(org, "items", map[string]string{"grp": "name"})
	want := []string{"group/", "group/blue", "org/a/group/", "org/a/group/blue"}
	_, mb, ready := admit(t, h, asUser("u1"), want...)
	if r := parseReady(t, ready); len(r.Denied) != 0 {
		t.Fatalf("ready %+v, want every address joined", r)
	}
	ctx, rc := receiptFor(t, asUser("u1"), want...)
	h.Changed(ctx, "items", "9", map[string]any{"grp": []any{"", "blue"}})
	if got := mb.bumped(); !slices.Equal(got, want) {
		t.Fatalf("the stream got bumps on %v, want %v", got, want)
	}
	var keys []string
	for _, e := range parseReceipt(t, h.ReceiptHeader(ctx, rc)).B {
		keys = append(keys, e.K)
	}
	slices.Sort(keys)
	if !slices.Equal(keys, want) {
		t.Fatalf("the receipt names %v, want %v", keys, want)
	}
}

// A pattern whose only param is "" makes the empty address: no stream
// joins it, and Notify, NotifyTo, Send and RecheckAddress refuse it.
func TestEmptyAddressIsRefused(t *testing.T) {
	h := newTestHub(newMemStore())
	c := testChannel(h, "{name}", nil)
	h.SetValues(c, func(context.Context, map[string]string, string) (uint64, map[string]any, error) {
		return 1, nil, nil
	})
	if _, _, ok := h.channelFor(""); ok {
		t.Fatal("the empty address matched a channel")
	}
	ctx := context.Background()
	p := map[string]string{"name": ""}
	for name, err := range map[string]error{
		"Notify":         h.Notify(ctx, c, p),
		"NotifyTo":       h.NotifyTo(ctx, c, p, []string{"member"}),
		"Send":           h.Send(ctx, c, p, 1, 2, nil),
		"RecheckAddress": h.RecheckAddress(ctx, c, p),
	} {
		if err == nil || !strings.Contains(err.Error(), "empty address") {
			t.Errorf("%s on the empty address: %v, want it refused", name, err)
		}
	}
	if err := h.Notify(ctx, c, map[string]string{"name": "x"}); err != nil {
		t.Fatalf("Notify on x: %v", err)
	}
}

// While keys rotate, a bump names the record's tag under every key the
// hub still accepts, so a row rendered under the old key re-reads on the
// next write to its record, on the stream and in the writer's receipt;
// when those tags pass maxTagsPerKey the bump is unkeyed.
func TestBumpNamesTheTagUnderEveryAcceptedKey(t *testing.T) {
	h, c := projectHub(t, nil)
	spec := &RegionSpec{Name: uniq("row"), Channels: []*ChannelSpec{c},
		Render: func(context.Context, map[string]string) (render.HTML, error) { return "x", nil }}
	h.RegisterRegion(spec)
	h.SetForRecord(spec, "projects", "id")
	ctx := asUser("u1")
	old, ok := attr(string(h.RenderRegion(ctx, spec, map[string]string{"id": "1"})), "data-cui-live-rt")
	if !ok || old == "" {
		t.Fatal("the row carries no record tag")
	}
	h.env.Keys = [][]byte{[]byte("test-key-rotated-0123456789abcdef"), h.env.Keys[0]}
	current := h.tag("", "projects", "1")
	if current == old {
		t.Fatal("the rotated key tags the record alike")
	}
	_, mb, _ := admit(t, h, ctx, "project/1")
	rctx, rc := receiptFor(t, ctx, "project/1")
	h.Changed(rctx, "projects", "1", nil)
	got := mb.takeBumps()
	if len(got) != 1 || !slices.Contains(got[0].Tags, old) || !slices.Contains(got[0].Tags, current) {
		t.Fatalf("bumps %+v, want project/1 naming the tag under both keys", got)
	}
	if e := parseReceipt(t, h.ReceiptHeader(rctx, rc)).B; len(e) != 1 || !slices.Contains(e[0].R, old) {
		t.Fatalf("receipt %+v, want project/1 naming the old key's tag", e)
	}

	for n, keyed := range map[int]bool{maxTagsPerKey / 2: true, maxTagsPerKey/2 + 1: false} {
		g := &group{}
		for i := range n {
			g.C = append(g.C, wireChange{E: "projects", I: fmt.Sprint("r", i), V: map[string][]string{"id": {"1"}}})
		}
		h.deliver("c1", []*group{g})
		got := mb.takeBumps()
		if len(got) != 1 || (got[0].Tags != nil) != keyed || keyed && len(got[0].Tags) != 2*n {
			t.Fatalf("%d records under two keys bumped %+v, want keyed %v", n, got, keyed)
		}
	}
}
