package livehub

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/internal/liveseam"
)

func receiptFor(t *testing.T, ctx context.Context, addrs ...string) (context.Context, *Receipt) {
	t.Helper()
	rc, ok := NewReceipt(ctx, EncodeJoin(addrs))
	req(t, ok, "no receipt for %v", addrs)
	return WithReceipt(ctx, rc), rc
}

type receiptOut struct {
	R int `json:"r"`
	B []struct {
		K  string          `json:"k"`
		X  string          `json:"x"`
		R  []string        `json:"r"`
		Pv string          `json:"pv"`
		V  string          `json:"v"`
		P  json.RawMessage `json:"p"`
	} `json:"b"`
}

func parseReceipt(t *testing.T, raw string) receiptOut {
	t.Helper()
	var out receiptOut
	if raw != "" {
		noErr(t, json.Unmarshal([]byte(raw), &out))
	}
	return out
}

// --- Delivery tests ---

func TestChangeBumpsItsAddressesWithRecordTags(t *testing.T) {
	h, _ := projectHub(t, nil)
	_, mb, _ := admit(t, h, asUser("u1"), "project/1", "project/2", "project/3")
	h.Changed(bg, "issues", "9", map[string]any{"project_id": "1"})
	got := mb.takeBumps()
	want := h.tag("", "issues", "9")
	req(t, len(got) == 1 && got[0].Addr == "project/1" && got[0].Commit != "" && got[0].Gen == mb.gens["project/1"] && want != "" && slices.Equal(got[0].Tags, []string{want}), "got=%+v", got)
	h.Changed(bg, "issues", "9", map[string]any{"project_id": []any{"1", 2}})
	req(t, slices.Equal(mb.bumped(), []string{"project/1", "project/2"}), "move failed")
	h.Changed(bg, "projects", "3", nil)
	got = mb.takeBumps()
	req(t, len(got) == 1 && got[0].Addr == "project/3" && got[0].Tags != nil, "key fallback failed: %+v", got)
}

func TestUnknownByValueBumpsEveryJoinedAddressUnkeyed(t *testing.T) {
	h, _ := projectHub(t, nil)
	_, mb, _ := admit(t, h, asUser("u1"), "project/1", "project/2")
	h.Changed(bg, "issues", "9", nil)
	got := mb.takeBumps()
	req(t, len(got) == 2 && got[0].Tags == nil && got[1].Tags == nil, "got=%+v", got)
}

func TestUnmappedParamMatchesJoinedAddresses(t *testing.T) {
	h := newTestHub(newMemStore())
	h.AddSource(testChannel(h, "org/{org}/project/{id}", nil), "issues", map[string]string{"project_id": "id"})
	_, mb, _ := admit(t, h, asUser("u1"), "org/a/project/1", "org/b/project/1", "org/a/project/2")
	h.Changed(bg, "issues", "9", map[string]any{"project_id": "1"})
	var addrs []string
	for _, b := range mb.takeBumps() {
		req(t, b.Tags != nil, "unkeyed bump %s", b.Addr)
		addrs = append(addrs, b.Addr)
	}
	slices.Sort(addrs)
	req(t, slices.Equal(addrs, []string{"org/a/project/1", "org/b/project/1"}), "addrs=%v", addrs)
}

func TestManyValuesMatchTheJoinedAddresses(t *testing.T) {
	h, _ := projectHub(t, nil)
	_, mb, _ := admit(t, h, asUser("u1"), "project/3", "project/40")
	vals := make([]any, maxFanAddrs+4)
	for i := range vals {
		vals[i] = i
	}
	h.Changed(bg, "issues", "9", map[string]any{"project_id": vals})
	req(t, slices.Equal(mb.bumped(), []string{"project/3"}), "bumped wrong")
}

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
		req(t, (b.Addr != "project/1" || b.Tags == nil) && (b.Addr != "project/2" || len(b.Tags) == 1), "bump=%+v", b)
	}
}

func TestWideEntityBumpsEveryAddressItFeeds(t *testing.T) {
	h, _ := projectHub(t, nil)
	testChannel(h, "team/{id}", nil)
	_, mb, _ := admit(t, h, asUser("u1"), "project/1", "project/2", "team/1")
	h.deliver("c1", []*group{{W: []string{"issues"}}})
	var addrs []string
	for _, b := range mb.takeBumps() {
		req(t, b.Tags == nil, "wide bump keyed")
		addrs = append(addrs, b.Addr)
	}
	slices.Sort(addrs)
	req(t, slices.Equal(addrs, []string{"project/1", "project/2"}), "addrs=%v", addrs)
}

func TestTwoTenantsWithEqualIDsNeverMeet(t *testing.T) {
	h, _ := projectHub(t, nil)
	_, a, _ := admit(t, h, inTenant(asUser("u1"), "t1"), "project/1")
	_, b, _ := admit(t, h, inTenant(asUser("u1"), "t2"), "project/1")
	h.Changed(inTenant(bg, "t1"), "issues", "9", map[string]any{"project_id": "1"})
	h.Changed(inTenant(bg, "t1"), "issues", "9", nil)
	req(t, len(b.takeBumps()) == 0 && len(a.takeBumps()) == 2 && h.tag("t1", "issues", "9") != h.tag("t2", "issues", "9"), "tenant isolation broken")
}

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
	noErr(t, h.NotifyTo(bg, c, p, []string{"owner", "owner"}))
	req(t, len(owner.takeBumps()) == 1 && len(member.takeBumps()) == 0, "NotifyTo wrong")
	noErr(t, h.Notify(bg, c, p))
	req(t, len(owner.takeBumps()) == 1 && len(member.takeBumps()) == 1, "Notify wrong")
	many := make([]string, maxAudiences+1)
	for i := range many {
		many[i] = fmt.Sprint("a", i)
	}
	for name, to := range map[string][]string{"none": nil, "deny": {"owner", Deny}, "too many": many} {
		chk(t, h.NotifyTo(bg, c, p, to) != nil, "%s accepted", name)
	}
	chk(t, h.Notify(bg, c, map[string]string{}) != nil, "missing param accepted")
}

func TestSendDeliversThePatch(t *testing.T) {
	h, c := projectHub(t, nil)
	h.SetValues(c, func(context.Context, map[string]string, string) (uint64, map[string]any, error) {
		return 1, map[string]any{"n": 1}, nil
	})
	_, mb, _ := admit(t, h, asUser("u1"), "project/1")
	p := map[string]string{"id": "1"}
	noErr(t, h.Send(bg, c, p, 1, 2, map[string]any{"n": 2}))
	got := mb.takeBumps()
	req(t, len(got) == 1 && got[0].Prev == "1" && got[0].Rev == "2" && string(got[0].Patch) == `{"n":2}` && got[0].Tags != nil && len(got[0].Tags) == 0, "got=%+v", got)
	for name, err := range map[string]error{
		"rev": h.Send(bg, c, p, 2, 2, nil), "proto": h.Send(bg, c, p, 2, 3, map[string]any{"a": map[string]any{"__proto__": 1}}),
		"big": h.Send(bg, c, p, 2, 3, map[string]any{"a": strings.Repeat("x", MaxPatch)}), "param": h.Send(bg, c, map[string]string{}, 2, 3, nil),
		"plain": h.Send(bg, testChannel(h, "plain/{id}", nil), p, 1, 2, nil),
	} {
		chk(t, err != nil, "%s accepted", name)
	}
}

func TestCheckEachChangeHoldsTheBump(t *testing.T) {
	h, c := projectHub(t, nil)
	h.SetEachChange(c)
	_, mb, _ := admit(t, h, asUser("u1"), "project/1")
	h.Changed(bg, "issues", "9", map[string]any{"project_id": "1"})
	got := mb.takeBumps()
	req(t, len(got) == 1 && got[0].Check, "got=%+v", got)
}

func TestRecheckOnRechecksTheUsersItNames(t *testing.T) {
	h, _ := projectHub(t, nil)
	h.RegisterRecheckOn("issues", "assignee")
	_, u1, _ := admit(t, h, asUser("u1"), "project/1")
	_, u2, _ := admit(t, h, asUser("u2"), "project/2")
	_, other, _ := admit(t, h, inTenant(asUser("u1"), "t2"), "project/1")
	h.Changed(bg, "issues", "9", map[string]any{"project_id": "1", "assignee": []any{"u1", nil}})
	checks := u1.takeChecks()
	req(t, slices.Equal(u1.log, []string{"check", "bump project/1"}) && checks[0].then == liveseam.ThenRecheck && checks[0].addrs == nil && len(u2.takeChecks()) == 0 && len(other.takeChecks()) == 0, "named recheck wrong")
	h.Changed(bg, "issues", "9", map[string]any{"project_id": "1"})
	req(t, len(u1.takeChecks()) == 1 && len(u2.takeChecks()) == 1 && len(other.takeChecks()) == 0, "unknown value recheck wrong")
}

func TestExplicitRechecks(t *testing.T) {
	h, c := projectHub(t, nil)
	_, a, _ := admit(t, h, asUser("u1"), "project/1", "project/2")
	_, b, _ := admit(t, h, asUser("u2"), "project/2")
	noErr(t, h.RecheckAddress(bg, c, map[string]string{"id": "2"}))
	for _, mb := range []*fakeMailbox{a, b} {
		got := mb.takeChecks()
		req(t, len(got) == 1 && slices.Equal(got[0].addrs, []string{"project/2"}) && got[0].then == liveseam.ThenNothing, "got=%+v", got)
	}
	noErr(t, h.RecheckUser(bg, "u2"))
	req(t, len(a.takeChecks()) == 0 && len(b.takeChecks()) == 1 && h.RecheckUser(bg, "") != nil, "RecheckUser wrong")
}

func TestEmptyParamValueBumpsItsAddress(t *testing.T) {
	h := newTestHub(newMemStore())
	h.AddSource(testChannel(h, "group/{name}", nil), "items", map[string]string{"grp": "name"})
	h.AddSource(testChannel(h, "org/{org}/group/{name}", nil), "items", map[string]string{"grp": "name"})
	want := []string{"group/", "group/blue", "org/a/group/", "org/a/group/blue"}
	_, mb, ready := admit(t, h, asUser("u1"), want...)
	req(t, len(parseReady(t, ready).Denied) == 0, "denied")
	ctx, rc := receiptFor(t, asUser("u1"), want...)
	h.Changed(ctx, "items", "9", map[string]any{"grp": []any{"", "blue"}})
	req(t, slices.Equal(mb.bumped(), want), "stream bumps wrong")
	var keys []string
	for _, e := range parseReceipt(t, h.ReceiptHeader(ctx, rc)).B {
		keys = append(keys, e.K)
	}
	slices.Sort(keys)
	req(t, slices.Equal(keys, want), "receipt keys=%v", keys)
}

func TestEmptyAddressIsRefused(t *testing.T) {
	h := newTestHub(newMemStore())
	c := testChannel(h, "{name}", nil)
	h.SetValues(c, func(context.Context, map[string]string, string) (uint64, map[string]any, error) { return 1, nil, nil })
	_, _, ok := h.channelFor("")
	req(t, !ok, "empty matched")
	p := map[string]string{"name": ""}
	for name, err := range map[string]error{
		"Notify": h.Notify(bg, c, p), "NotifyTo": h.NotifyTo(bg, c, p, []string{"member"}),
		"Send": h.Send(bg, c, p, 1, 2, nil), "RecheckAddress": h.RecheckAddress(bg, c, p),
	} {
		chk(t, err != nil && strings.Contains(err.Error(), "empty address"), "%s: %v", name, err)
	}
	noErr(t, h.Notify(bg, c, map[string]string{"name": "x"}))
}

func TestBumpNamesTheTagUnderEveryAcceptedKey(t *testing.T) {
	h, c := projectHub(t, nil)
	spec := &RegionSpec{Name: uniq("row"), Channels: []*ChannelSpec{c}, Render: func(context.Context, map[string]string) (render.HTML, error) { return "x", nil }}
	h.RegisterRegion(spec)
	h.SetForRecord(spec, "projects", "id")
	ctx := asUser("u1")
	old, ok := attr(string(h.RenderRegion(ctx, spec, map[string]string{"id": "1"})), "data-cui-live-rt")
	req(t, ok && old != "", "no tag")
	h.env.Keys = [][]byte{[]byte("test-key-rotated-0123456789abcdef"), h.env.Keys[0]}
	cur := h.tag("", "projects", "1")
	req(t, cur != old, "tag unchanged")
	_, mb, _ := admit(t, h, ctx, "project/1")
	rctx, rc := receiptFor(t, ctx, "project/1")
	h.Changed(rctx, "projects", "1", nil)
	got := mb.takeBumps()
	e := parseReceipt(t, h.ReceiptHeader(rctx, rc)).B
	req(t, len(got) == 1 && slices.Contains(got[0].Tags, old) && slices.Contains(got[0].Tags, cur) && len(e) == 1 && slices.Contains(e[0].R, old), "rotated tags missing")
	for n, keyed := range map[int]bool{maxTagsPerKey / 2: true, maxTagsPerKey/2 + 1: false} {
		g := &group{}
		for i := range n {
			g.C = append(g.C, wireChange{E: "projects", I: fmt.Sprint("r", i), V: map[string][]string{"id": {"1"}}})
		}
		h.deliver("c1", []*group{g})
		got := mb.takeBumps()
		req(t, len(got) == 1 && (got[0].Tags != nil) == keyed && (!keyed || len(got[0].Tags) == 2*n), "n=%d got=%+v", n, got)
	}
}

// --- Receipt tests ---

func TestReceiptWantBounds(t *testing.T) {
	for name, want := range map[string]string{
		"missing": "", "past 4 KiB": strings.Repeat("a", MaxReceipt+1), "not base64": "!!",
		"empty": EncodeJoin([]string{}), "not strings": base64.RawURLEncoding.EncodeToString([]byte(`[1]`)),
	} {
		_, ok := NewReceipt(bg, want)
		chk(t, !ok, "%s started receipt", name)
	}
}

func TestReceiptNamesTheWritersBumps(t *testing.T) {
	h, c := projectHub(t, nil)
	_, mb, _ := admit(t, h, asUser("u1"), "project/1")
	ctx, rc := receiptFor(t, asUser("u1"), "project/1", "project/2")
	h.Changed(ctx, "issues", "9", map[string]any{"project_id": "1"})
	noErr(t, h.Notify(ctx, c, map[string]string{"id": "2"}))
	noErr(t, h.Notify(ctx, c, map[string]string{"id": "3"}))
	out, st := parseReceipt(t, h.ReceiptHeader(ctx, rc)), mb.takeBumps()
	req(t, len(out.B) == 2 && len(st) == 1 && out.B[0].K == "project/1" && out.B[0].X == st[0].Commit && slices.Equal(out.B[0].R, []string{h.tag("", "issues", "9")}) && out.B[1].K == "project/2" && out.B[1].R == nil, "out=%+v st=%+v", out, st)
}

func TestReceiptRunsTheJoinForAudiencesAndValues(t *testing.T) {
	h, c := projectHub(t, func(ctx context.Context, _ map[string]string) (string, error) {
		switch viewer(ctx) {
		case "owner":
			return "owner", nil
		case "stranger":
			return Deny, nil
		}
		return "member", nil
	})
	h.SetValues(c, func(context.Context, map[string]string, string) (uint64, map[string]any, error) { return 1, nil, nil })
	p := map[string]string{"id": "1"}
	for uid, want := range map[string]int{"owner": 2, "u2": 1, "stranger": 0} {
		ctx, rc := receiptFor(t, asUser(uid), "project/1")
		noErr(t, h.NotifyTo(ctx, c, p, []string{"owner"}))
		noErr(t, h.Send(ctx, c, p, 1, 2, map[string]any{"n": 1}))
		chk(t, len(parseReceipt(t, h.ReceiptHeader(ctx, rc)).B) == want, "%s got wrong count", uid)
	}
}

func TestReceiptBounds(t *testing.T) {
	h, c := projectHub(t, nil)
	h.SetValues(c, func(context.Context, map[string]string, string) (uint64, map[string]any, error) { return 1, nil, nil })
	ctx, rc := receiptFor(t, asUser("u1"), "project/1")
	req(t, h.ReceiptHeader(ctx, rc) == "", "empty not empty")
	h.Changed(inTenant(ctx, "t2"), "issues", "9", map[string]any{"project_id": "1"})
	req(t, h.ReceiptHeader(ctx, rc) == "", "other tenant leaked")

	ctx, rc = receiptFor(t, asUser("u1"), "project/1")
	for range maxReceiptCommits + 1 {
		h.Changed(ctx, "issues", "9", map[string]any{"project_id": "1"})
	}
	req(t, h.ReceiptHeader(ctx, rc) == `{"r":1}`, "commit cap did not reset")

	ctx, rc = receiptFor(t, asUser("u1"), "project/1")
	noErr(t, h.Send(ctx, c, map[string]string{"id": "1"}, 1, 2, map[string]any{"s": strings.Repeat("x", MaxPatch-100)}))
	h.Changed(ctx, "issues", "9", map[string]any{"project_id": "1"})
	req(t, h.ReceiptHeader(ctx, rc) == `{"r":1}`, "size cap did not reset")

	ctx, rc = receiptFor(t, asUser("u1"), "project/1")
	rc.add("c1", []*group{{R: true}})
	req(t, h.ReceiptHeader(ctx, rc) == `{"r":1}`, "reset group did not reset")
}

func TestReceiptHeaderIsASCII(t *testing.T) {
	h, c := projectHub(t, nil)
	h.SetValues(c, func(context.Context, map[string]string, string) (uint64, map[string]any, error) { return 1, nil, nil })
	p, patch := map[string]string{"id": "1"}, map[string]any{"title": "Café résumé", "mood": "ship it 🚀"}
	ctx, rc := receiptFor(t, asUser("u1"), "project/1")
	noErr(t, h.Send(ctx, c, p, 1, 2, patch))
	raw := h.ReceiptHeader(ctx, rc)
	for i := range len(raw) {
		req(t, raw[i] >= 0x20 && raw[i] <= 0x7e, "non-ASCII byte %#x", raw[i])
	}
	req(t, strings.Contains(raw, `\ud83d\ude80`), "missing surrogate pair")
	out := parseReceipt(t, raw)
	var got map[string]any
	req(t, len(out.B) == 1 && json.Unmarshal(out.B[0].P, &got) == nil && got["title"] == patch["title"] && got["mood"] == patch["mood"], "got=%v", got)

	ctx, rc = receiptFor(t, asUser("u1"), "project/1")
	noErr(t, h.Send(ctx, c, p, 2, 3, map[string]any{"s": strings.Repeat("é", 1500)}))
	req(t, h.ReceiptHeader(ctx, rc) == `{"r":1}`, "escaped overflow did not reset")
}

func TestReceiptEntryPassesTheWritersJoin(t *testing.T) {
	var revoked atomic.Bool
	h, c := projectHub(t, func(ctx context.Context, _ map[string]string) (string, error) {
		if viewer(ctx) == "stranger" || revoked.Load() {
			return Deny, nil
		}
		return "member", nil
	})
	write := func(ctx context.Context) {
		h.Changed(ctx, "issues", "9", map[string]any{"project_id": "1"})
		noErr(t, h.Notify(ctx, c, map[string]string{"id": "2"}))
	}
	ctx, rc := receiptFor(t, asUser("member"), "project/1", "project/2")
	write(ctx)
	req(t, len(parseReceipt(t, h.ReceiptHeader(ctx, rc)).B) == 2, "member missed entries")
	ctx, rc = receiptFor(t, asUser("stranger"), "project/1", "project/2")
	write(ctx)
	req(t, h.ReceiptHeader(ctx, rc) == "", "stranger got receipt")
	ctx, rc = receiptFor(t, asUser("member"), "project/1", "project/2")
	write(ctx)
	revoked.Store(true)
	req(t, h.ReceiptHeader(ctx, rc) == "", "revoked got receipt")
}

func TestReceiptJoinsOnlyTheAddressesItsCommitsHit(t *testing.T) {
	var calls atomic.Int32
	h, c := projectHub(t, func(context.Context, map[string]string) (string, error) { calls.Add(1); return "member", nil })
	want := projectAddrs(0, MaxJoin)
	ctx, rc := receiptFor(t, asUser("u1"), want...)
	for range 3 {
		h.Changed(ctx, "issues", "9", map[string]any{"project_id": "1"})
	}
	noErr(t, h.Notify(ctx, c, map[string]string{"id": "1"}))
	req(t, len(parseReceipt(t, h.ReceiptHeader(ctx, rc)).B) == 4 && calls.Load() == 1, "calls=%d", calls.Load())

	h.AddSource(c, "everything", map[string]string{})
	calls.Store(0)
	rc = &Receipt{want: append(want, "project/x1", "project/x2")}
	ctx = WithReceipt(asUser("u1"), rc)
	h.Changed(ctx, "everything", "1", map[string]any{})
	h.ReceiptHeader(ctx, rc)
	req(t, calls.Load() == MaxJoin, "calls=%d, want %d", calls.Load(), MaxJoin)
}

func TestReceiptJoinsStopAtTheDeadline(t *testing.T) {
	var calls atomic.Int32
	h, _ := projectHub(t, func(ctx context.Context, _ map[string]string) (string, error) {
		calls.Add(1)
		<-ctx.Done()
		return "member", nil
	})
	ctx, rc := receiptFor(t, asUser("u1"), "project/1", "project/2", "project/3")
	for _, id := range []string{"1", "2", "3"} {
		h.Changed(ctx, "issues", id, map[string]any{"project_id": id})
	}
	start := time.Now()
	got := h.ReceiptHeader(ctx, rc)
	req(t, time.Since(start) <= admitDeadline+time.Second && got == "" && calls.Load() == 1, "took=%v got=%q calls=%d", time.Since(start), got, calls.Load())
}

// --- Convergence & Concurrency tests ---

type model struct {
	mu      sync.Mutex
	members map[string]map[string]bool
}

func (m *model) join(ctx context.Context, p map[string]string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.members[viewer(ctx)][p["id"]] {
		return "member", nil
	}
	return Deny, nil
}

func (m *model) set(u, p string, on bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.members[u] == nil {
		m.members[u] = map[string]bool{}
	}
	m.members[u][p] = on
}

func (m *model) is(u, p string) bool { m.mu.Lock(); defer m.mu.Unlock(); return m.members[u][p] }

type modelTab struct {
	s  *stream
	mb *fakeMailbox
}

type modelWorld struct {
	t               *testing.T
	rng             *rand.Rand
	m               *model
	h               *Hub
	users, projects []string
	tabs            []modelTab
	issueAt         map[string]string
}

func newModelWorld(t *testing.T, seed uint64) *modelWorld {
	w := &modelWorld{
		t: t, rng: rand.New(rand.NewPCG(seed, 1)), m: &model{members: map[string]map[string]bool{}},
		users: []string{"u1", "u2", "u3"}, projects: []string{"1", "2", "3", "4"}, issueAt: map[string]string{},
		h: newTestHub(newMemStore()),
	}
	for _, u := range w.users {
		for _, p := range w.projects {
			w.m.set(u, p, w.rng.IntN(3) > 0)
		}
	}
	w.h.AddSource(testChannel(w.h, "project/{id}", w.m.join), "issues", map[string]string{"project_id": "id"})
	w.h.RegisterRecheckOn("memberships", "user_id")
	addrs := projectAddrs(1, len(w.projects))
	for _, u := range w.users {
		for range 2 {
			s, mb, _ := admit(t, w.h, asUser(u), addrs...)
			w.tabs = append(w.tabs, modelTab{s, mb})
		}
	}
	return w
}

func (w *modelWorld) moveIssue(step int) {
	id, to := fmt.Sprint(w.rng.IntN(10)), w.projects[w.rng.IntN(len(w.projects))]
	from := w.issueAt[id]
	w.issueAt[id] = to
	want := map[*stream]bool{}
	w.h.mu.Lock()
	for _, tb := range w.tabs {
		if tb.s.joined["project/"+to] != nil || (from != "" && tb.s.joined["project/"+from] != nil) {
			want[tb.s] = true
		}
	}
	w.h.mu.Unlock()
	w.h.Changed(bg, "issues", id, map[string]any{"project_id": []any{from, to}})
	for _, tb := range w.tabs {
		got := tb.mb.bumped()
		req(w.t, want[tb.s] == (len(got) > 0), "step %d: %s got %v want %v", step, tb.s.user, got, want[tb.s])
		for _, a := range got {
			req(w.t, w.m.is(tb.s.user, a[len("project/"):]), "step %d: unauthorized %s", step, a)
		}
	}
}

func (w *modelWorld) flipMembership() {
	u, p := w.users[w.rng.IntN(len(w.users))], w.projects[w.rng.IntN(len(w.projects))]
	w.m.set(u, p, !w.m.is(u, p))
	w.h.Changed(bg, "memberships", uniq("m"), map[string]any{"user_id": u})
	for _, tb := range w.tabs {
		for _, c := range tb.mb.takeChecks() {
			tb.s.Recheck(asUser(tb.s.user), c.addrs, false)
		}
		tb.mb.takeBumps()
	}
}

func (w *modelWorld) checkHeld(step int) {
	w.h.mu.Lock()
	defer w.h.mu.Unlock()
	for _, tb := range w.tabs {
		for a := range tb.s.joined {
			req(w.t, w.m.is(tb.s.user, a[len("project/"):]), "step %d: %s still holds %s", step, tb.s.user, a)
		}
	}
}

func TestModelMembershipsTrackPermissions(t *testing.T) {
	for seed := range uint64(5) {
		t.Run(fmt.Sprint("seed", seed), func(t *testing.T) {
			w := newModelWorld(t, seed)
			for step := range 300 {
				if w.rng.IntN(3) < 2 {
					w.moveIssue(step)
				} else {
					w.flipMembership()
				}
				w.checkHeld(step)
			}
		})
	}
}

func TestConcurrentStreamsLeaveNothingBehind(t *testing.T) {
	h, c := projectHub(t, nil)
	h.RegisterRecheckOn("memberships", "user_id")
	before := runtime.NumGoroutine()
	var wg sync.WaitGroup
	for w := range 8 {
		wg.Go(func() {
			user := fmt.Sprint("u", w)
			for i := range 50 {
				conn, _ := h.Admit(inTenant(asUser(user), fmt.Sprint("t", i%2)), joinQuery("project/1", fmt.Sprint("project/", i)), newMailbox())
				h.Changed(bg, "issues", fmt.Sprint(i), map[string]any{"project_id": "1"})
				_ = h.Notify(inTenant(bg, "t1"), c, map[string]string{"id": "1"})
				h.Changed(bg, "memberships", "x", map[string]any{"user_id": user})
				conn.Recheck(asUser(user), nil, i%2 == 0)
				conn.Close()
			}
		})
	}
	wg.Wait()
	req(t, h.emptyIndexes(), "indexes left")
	waitFor(t, "goroutines to settle", func() bool { return runtime.NumGoroutine() <= before+2 })
}

// --- Mutate tests ---

func TestMutationStatusFollowsTheCrudRoutes(t *testing.T) {
	for err, want := range map[error]int{
		fmt.Errorf("wrap: %w", crud.ErrForbidden): http.StatusForbidden,
		crud.NewValidationError(nil):              http.StatusBadRequest,
		errGone:                                   http.StatusNotFound,
		errors.New("disk on fire"):                http.StatusInternalServerError,
	} {
		chk(t, mutationStatus(err) == want, "%v -> %d, want %d", err, mutationStatus(err), want)
	}
}

func TestFormPostReturnsOnlyToItsOwnOrigin(t *testing.T) {
	for ref, want := range map[string]string{
		"http://example.com/board?tab=2": "/board?tab=2", "http://evil.test/board": "/",
		"http://example.com//evil.test": "/", `http://example.com/\evil.test`: "/%5Cevil.test",
		"javascript:alert(1)": "/", "": "/",
	} {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		r.Header.Set("Referer", ref)
		chk(t, sameOriginReferer(r) == want, "Referer %q -> %q", ref, sameOriginReferer(r))
	}
}

func TestEndpointsRefuseOtherMediaTypes(t *testing.T) {
	h, m := newTestHub(newMemStore()), uniq("mut")
	h.RegisterMutation(&MutationSpec{Name: m, Field: valField(h, uniq("ent")), Fn: func(context.Context, Change) error { return nil }})
	for path, serve := range map[string]func(http.ResponseWriter, *http.Request){
		SyncPath:        h.ServeSync,
		MutationPath(m): func(w http.ResponseWriter, r *http.Request) { h.ServeMutation(w, r, m) },
	} {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
		r.Header.Set("Content-Type", "text/plain")
		w := httptest.NewRecorder()
		serve(w, r)
		chk(t, w.Code == http.StatusUnsupportedMediaType && strings.Contains(w.Body.String(), `"error"`), "%s: %d %s", path, w.Code, w.Body)
	}
}
