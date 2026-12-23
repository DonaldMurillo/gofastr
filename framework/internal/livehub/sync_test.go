package livehub

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/filter"
)

// serveSync posts body to h's sync endpoint as uid.
func serveSync(h *Hub, ctx context.Context, body []byte) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, SyncPath, bytes.NewReader(body)).WithContext(ctx)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeSync(w, r)
	return w
}

// syncAs runs req through the endpoint as the viewer on ctx.
func syncAs(t *testing.T, h *Hub, ctx context.Context, req syncRequest) (syncResponse, int) {
	t.Helper()
	body, _ := json.Marshal(req)
	w := serveSync(h, ctx, body)
	var resp syncResponse
	if w.Code == http.StatusOK {
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
	}
	return resp, w.Code
}

// attr is the value of attribute name in markup.
func attr(markup, name string) (string, bool) {
	_, rest, ok := strings.Cut(markup, " "+name+`="`)
	if !ok {
		return "", false
	}
	v, _, ok := strings.Cut(rest, `"`)
	return html.UnescapeString(v), ok
}

func TestSyncBodyBounds(t *testing.T) {
	h := newTestHub(newMemStore())
	big := []byte(`{"values":["` + strings.Repeat("x", MaxSyncBody) + `"]}`)
	if w := serveSync(h, asUser("u1"), big); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("body over %d bytes: status %d, want 413", MaxSyncBody, w.Code)
	}
	valField(h, "items")
	recs := map[string]string{}
	for i := range filter.MaxINListEntries {
		recs[itoa(i)] = "v1"
	}
	if _, code := syncAs(t, h, asUser("u1"), syncRequest{Recs: map[string]map[string]string{"items": recs}}); code != http.StatusOK {
		t.Fatalf("%d records of one entity, the cap: status %d, want 200", filter.MaxINListEntries, code)
	}
	recs[itoa(filter.MaxINListEntries)] = "v1"
	if _, code := syncAs(t, h, asUser("u1"), syncRequest{Recs: map[string]map[string]string{"items": recs}}); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("%d records of one entity: status %d, want 413", filter.MaxINListEntries+1, code)
	}
	values := make([]string, MaxJoin+1)
	for i := range values {
		values[i] = fmt.Sprint("p/", i)
	}
	if _, code := syncAs(t, h, asUser("u1"), syncRequest{Values: values}); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("%d values: status %d, want 413", len(values), code)
	}
	if _, code := syncAs(t, h, asUser("u1"), syncRequest{Regions: make([]syncRegion, MaxRegionsPerSync+1)}); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("%d regions: status %d, want 413", MaxRegionsPerSync+1, code)
	}
	if _, code := syncAs(t, h, asUser("u1"), syncRequest{Values: []string{strings.Repeat("a", MaxAddr+1)}}); code != http.StatusBadRequest {
		t.Fatalf("a value address past MaxAddr: status %d, want 400", code)
	}
}

// A held record of an entity no field renders, an empty id, or a
// malformed id is answered lost without a read, and past the record cap,
// which counts every entity together, the sync is refused before any.
func TestSyncRefusesRecordsItCannotHold(t *testing.T) {
	h := newTestHub(newMemStore())
	e, other := uniq("ent"), uniq("ent")
	valField(h, e)
	valField(h, other)
	var reads atomic.Int32
	read := h.env.Reader
	h.env.Reader = func(ctx context.Context, entity string) (Reader, error) {
		reads.Add(1)
		return read(ctx, entity)
	}
	half := func(prefix string) map[string]string {
		out := map[string]string{}
		for i := range MaxRecsPerSync/2 + 1 {
			out[prefix+itoa(i)] = ""
		}
		return out
	}
	for name, tc := range map[string]struct {
		recs map[string]map[string]string
		want int
	}{
		"unregistered entity":          {map[string]map[string]string{"nope": {"1": ""}}, http.StatusOK},
		"empty id":                     {map[string]map[string]string{e: {"": ""}}, http.StatusOK},
		"control in id":                {map[string]map[string]string{e: {"1\n2": ""}}, http.StatusOK},
		"long id":                      {map[string]map[string]string{e: {string(make([]byte, maxIDLen+1)): ""}}, http.StatusOK},
		"over the cap across entities": {map[string]map[string]string{e: half("a"), other: half("b")}, http.StatusRequestEntityTooLarge},
	} {
		resp, code := syncAs(t, h, asUser("u1"), syncRequest{Recs: tc.recs})
		if code != tc.want {
			t.Errorf("%s: status %d, want %d", name, code, tc.want)
		}
		for entity, ids := range tc.recs {
			if code == http.StatusOK && !slices.Equal(resp.Lost[entity], sortedKeys(ids)) {
				t.Errorf("%s: lost %q, want every held id", name, resp.Lost[entity])
			}
		}
	}
	if reads.Load() != 0 {
		t.Fatalf("records nobody can hold were read %d times", reads.Load())
	}
}

// A sync renders a region only when the viewer joins every channel it
// follows; a refused join answers gone with no HTML, and an unchanged
// region sends nothing back.
func TestSyncRendersOnlyWhatTheJoinAdmits(t *testing.T) {
	s := newMemStore()
	h := newTestHub(s)
	c := testChannel(h, "grp/{grp}", func(ctx context.Context, p map[string]string) (string, error) {
		if viewer(ctx) == "u2" {
			return Deny, nil
		}
		return "member", nil
	})
	spec := listRegion(h, c, "items", "grp")
	s.put("items", map[string]any{"id": "1", "val": "a", "grp": "x"})
	for _, uid := range []string{"u1", "u2"} {
		ctx := asUser(uid)
		d := h.sign(ctx, descriptor{Name: spec.Name, Params: map[string]string{"grp": "x"}})
		resp, code := syncAs(t, h, ctx, syncRequest{Regions: []syncRegion{{I: 3, D: d, Tag: "stale"}}})
		if code != http.StatusOK {
			t.Fatalf("%s: status %d", uid, code)
		}
		switch uid {
		case "u1":
			checkAdmittedSync(t, h, ctx, d, resp)
		case "u2":
			if len(resp.Regions) != 0 || !slices.Equal(resp.Gone, []int{3}) {
				t.Fatalf("a denied viewer got %+v, want region 3 gone", resp)
			}
		}
	}
}

// checkAdmittedSync checks u1 got region 3 rendered, and that a second
// sync with its new tag sends nothing back.
func checkAdmittedSync(t *testing.T, h *Hub, ctx context.Context, d string, resp syncResponse) {
	if r, ok := resp.Regions["3"]; !ok || r.HTML != "1:a;" || len(resp.Gone) != 0 {
		t.Fatalf("u1 got %+v", resp)
	}
	again, _ := syncAs(t, h, ctx, syncRequest{Regions: []syncRegion{{I: 3, D: d, Tag: resp.Regions["3"].Tag}}})
	if len(again.Regions) != 0 {
		t.Fatal("an unchanged region came back")
	}
}

// A sync runs each address's join once, however many regions follow it.
func TestSyncRunsEachJoinOncePerAddress(t *testing.T) {
	h := newTestHub(newMemStore())
	var calls atomic.Int32
	c := testChannel(h, "grp/{grp}", func(context.Context, map[string]string) (string, error) {
		calls.Add(1)
		return "member", nil
	})
	ctx := asUser("u1")
	var regions []syncRegion
	for i := range 5 {
		spec := listRegion(h, c, "items", "grp")
		regions = append(regions, syncRegion{I: i, D: h.sign(ctx, descriptor{Name: spec.Name, Params: map[string]string{"grp": "x"}})})
	}
	if _, code := syncAs(t, h, ctx, syncRequest{Regions: regions}); code != http.StatusOK {
		t.Fatal(code)
	}
	if calls.Load() != 1 {
		t.Fatalf("5 regions on one address ran %d joins, want 1", calls.Load())
	}
}

// A descriptor verifies only for the viewer and tenant it was rendered
// for and the params it was signed with; a rotated key still verifies.
func TestDescriptorBindsViewerTenantAndParams(t *testing.T) {
	h := newTestHub(newMemStore())
	d := h.sign(asUser("u1"), descriptor{Name: "r", Params: map[string]string{"grp": "a"}})
	if _, ok := h.verify(asUser("u1"), d); !ok {
		t.Fatal("descriptor does not verify for its own viewer")
	}
	if _, ok := h.verify(asUser("u2"), d); ok {
		t.Fatal("descriptor verifies for another viewer")
	}
	if _, ok := h.verify(inTenant(asUser("u1"), "t2"), d); ok {
		t.Fatal("descriptor verifies in another tenant")
	}
	other := h.sign(asUser("u1"), descriptor{Name: "r", Params: map[string]string{"grp": "b"}})
	payload, _, _ := strings.Cut(other, ".")
	_, sum, _ := strings.Cut(d, ".")
	if _, ok := h.verify(asUser("u1"), payload+"."+sum); ok {
		t.Fatal("changed params verify under the old signature")
	}
	rotated := newTestHub(newMemStore())
	rotated.env.Keys = [][]byte{[]byte("new-key-0123456789abcdef01234567"), h.env.Keys[0]}
	if _, ok := rotated.verify(asUser("u1"), d); !ok {
		t.Fatal("previous key no longer verifies")
	}
}

// A sync reads each listed channel value as the viewer's audience; an
// address the viewer may not join, an unknown one and one with no Values
// are denied.
func TestSyncReadsValuesAsTheAudience(t *testing.T) {
	h, c := projectHub(t, func(ctx context.Context, _ map[string]string) (string, error) {
		if viewer(ctx) == "stranger" {
			return Deny, nil
		}
		return "member:" + viewer(ctx), nil
	})
	h.SetValues(c, func(_ context.Context, p map[string]string, aud string) (uint64, map[string]any, error) {
		if p["id"] == "gone" {
			return 0, nil, errGone
		}
		return 3, map[string]any{"aud": aud}, nil
	})
	testChannel(h, "plain/{id}", nil)
	resp, code := syncAs(t, h, asUser("u1"), syncRequest{Values: []string{"project/1", "project/1", "project/gone", "plain/1", "nope/1"}})
	if code != http.StatusOK {
		t.Fatal(code)
	}
	if v := resp.Values["project/1"]; v.V != "3" || string(v.O) != `{"aud":"member:u1"}` || len(resp.Values) != 1 {
		t.Fatalf("values %+v", resp.Values)
	}
	if want := []string{"project/gone", "plain/1", "nope/1"}; !slices.Equal(resp.Denied, want) {
		t.Fatalf("denied %v, want %v", resp.Denied, want)
	}
	resp, _ = syncAs(t, h, asUser("stranger"), syncRequest{Values: []string{"project/1"}})
	if len(resp.Values) != 0 || !slices.Equal(resp.Denied, []string{"project/1"}) {
		t.Fatalf("a denied viewer got %+v", resp)
	}
}

// A held record comes back with its fields when its version moved, and
// as lost when the viewer can no longer read it.
func TestSyncReadsHeldRecordsAsTheViewer(t *testing.T) {
	s := newMemStore()
	h := newTestHub(s)
	valField(h, "items")
	s.put("items", map[string]any{"id": "1", "val": "a", "owner": "u1"})
	s.put("items", map[string]any{"id": "2", "val": "b", "owner": "u2"})
	s.canRead = func(uid, _ string, row map[string]any) bool { return row["owner"] == uid }
	resp, code := syncAs(t, h, asUser("u1"), syncRequest{
		Recs:   map[string]map[string]string{"items": {"1": "old", "2": "old"}},
		Fields: map[string][]string{"items": {"val", "val", "nope"}},
	})
	if code != http.StatusOK {
		t.Fatal(code)
	}
	if r := resp.Recs["items"]["1"]; r.V == "" || r.F["val"] != "a" || len(r.F) != 1 {
		t.Fatalf("record 1: %+v", r)
	}
	if !slices.Equal(resp.Lost["items"], []string{"2"}) || len(resp.Recs["items"]) != 1 {
		t.Fatalf("lost %v, recs %v: want 2 lost and its fields withheld", resp.Lost, resp.Recs)
	}
}

// A render that answers gone empties the region; any other failure is a
// 500 and nothing else of the sync goes out.
func TestSyncRenderFailures(t *testing.T) {
	h := newTestHub(newMemStore())
	c := testChannel(h, "grp/{grp}", nil)
	fail := func(err error) *RegionSpec {
		spec := &RegionSpec{Name: uniq("boom"), Channels: []*ChannelSpec{c},
			Render: func(context.Context, map[string]string) (render.HTML, error) { return "", err }}
		h.RegisterRegion(spec)
		return spec
	}
	ctx := asUser("u1")
	p := map[string]string{"grp": "x"}
	gone := fail(fmt.Errorf("wrap: %w", crud.ErrForbidden))
	resp, code := syncAs(t, h, ctx, syncRequest{Regions: []syncRegion{{I: 1, D: h.sign(ctx, descriptor{Name: gone.Name, Params: p})}, {I: 2, D: "forged.sig"}}})
	if code != http.StatusOK || !slices.Equal(resp.Gone, []int{1, 2}) {
		t.Fatalf("a forbidden render and a forged descriptor: %d %+v", code, resp)
	}
	boom := fail(errors.New("disk on fire"))
	if _, code := syncAs(t, h, ctx, syncRequest{Regions: []syncRegion{{I: 1, D: h.sign(ctx, descriptor{Name: boom.Name, Params: p})}}}); code != http.StatusInternalServerError {
		t.Fatalf("a failing render answered %d, want 500", code)
	}
}

// A caller that hangs up mid-sync gets statusCanceled, which nothing
// logs.
func TestCanceledSyncAnswers499(t *testing.T) {
	h := newTestHub(newMemStore())
	ctx, cancel := context.WithCancel(asUser("u1"))
	c := testChannel(h, "grp/{grp}", func(context.Context, map[string]string) (string, error) {
		cancel()
		return "member", nil
	})
	spec := listRegion(h, c, "items", "grp")
	d := h.sign(ctx, descriptor{Name: spec.Name, Params: map[string]string{"grp": "x"}})
	if _, status := h.sync(ctx, syncRequest{Regions: []syncRegion{{I: 1, D: d}}}); status != statusCanceled {
		t.Fatalf("canceled sync answered %d, want %d", status, statusCanceled)
	}
}

// RenderRegion carries the region's descriptor, content tag, the
// addresses it follows and, with ForRecord, its record's tag.
func TestRenderRegionCarriesItsAddresses(t *testing.T) {
	h := newTestHub(newMemStore())
	a := testChannel(h, "project/{project_id}", nil)
	b := testChannel(h, "team/{team}", nil)
	spec := &RegionSpec{Name: uniq("r"), Channels: []*ChannelSpec{a, b, a},
		Render: func(context.Context, map[string]string) (render.HTML, error) { return "x", nil }}
	h.RegisterRegion(spec)
	ctx := inTenant(asUser("u1"), "t1")
	out := string(h.RenderRegion(ctx, spec, map[string]string{"project_id": "7", "team": "a b"}))
	if ch, _ := attr(out, "data-cui-live-ch"); ch != "project/7 team/a%20b" {
		t.Fatalf("data-cui-live-ch = %q", ch)
	}
	if _, ok := attr(out, "data-cui-live-rt"); ok {
		t.Fatal("a region with no ForRecord carries a record tag")
	}
	h.SetForRecord(spec, "projects", "project_id")
	out = string(h.RenderRegion(ctx, spec, map[string]string{"project_id": "7", "team": "a"}))
	if rt, _ := attr(out, "data-cui-live-rt"); rt != h.tag("t1", "projects", "7") {
		t.Fatalf("data-cui-live-rt = %q, want projects/7's tag in t1", rt)
	}
}

// A feed is an inert template carrying its JSON and its address.
func TestRenderFeed(t *testing.T) {
	out := string(RenderFeed(FeedSeed{Addr: "doc/1", Rev: 4, Obj: json.RawMessage(`{"s":"<\"x\">"}`)}, "s", "bench.title"))
	if !strings.HasPrefix(out, "<template ") || strings.Contains(out, `<"x">`) {
		t.Fatalf("feed markup %s", out)
	}
	raw, _ := attr(out, "data-cui-live-feed")
	var got feedAttr
	if err := json.Unmarshal([]byte(raw), &got); err != nil || got.A != "doc/1" || got.K != "s" || got.S != "bench.title" || got.V != "4" || string(got.O) != `{"s":"\u003c\"x\"\u003e"}` && string(got.O) != `{"s":"<\"x\">"}` {
		t.Fatalf("feed attribute %s: %+v %v", raw, got, err)
	}
	if ch, _ := attr(out, "data-cui-live-ch"); ch != "doc/1" {
		t.Fatalf("data-cui-live-ch = %q", ch)
	}
}

// A descriptor past the bound verify takes would answer gone on the first
// sync and empty a region SSR showed. RenderRegion checks the same bound:
// the region renders as static markup and the app hears why.
func TestRegionPastTheDescriptorBoundRendersStatic(t *testing.T) {
	h := newTestHub(newMemStore())
	var logged bytes.Buffer
	h.env.Logger = slog.New(slog.NewTextHandler(&logged, nil))
	c := testChannel(h, "grp/{grp}", nil)
	spec := listRegion(h, c, "items", "grp")
	extra := map[string]string{"grp": "a", "pad": strings.Repeat("a", 1000)}
	fits := string(h.RenderRegion(asUser("u1"), spec, extra))
	d, ok := attr(fits, "data-cui-live")
	if !ok {
		t.Fatal("a region under the bound rendered without a descriptor")
	}
	if _, ok := h.verify(asUser("u1"), d); !ok {
		t.Fatal("a descriptor RenderRegion signed does not verify")
	}
	extra["pad"] = strings.Repeat("a", 1600)
	long := string(h.RenderRegion(asUser("u1"), spec, extra))
	if strings.Contains(long, "data-cui-live") {
		t.Fatalf("a region past the bound carries a descriptor sync refuses: %.80s", long)
	}
	if !strings.Contains(logged.String(), "too long to sync") || !strings.Contains(logged.String(), spec.Name) {
		t.Fatalf("the app was not told which region went static:\n%s", logged.String())
	}
}

func TestFailedRenderSignsNoDescriptor(t *testing.T) {
	h := newTestHub(newMemStore())
	spec := &RegionSpec{Name: uniq("boom"),
		Render: func(context.Context, map[string]string) (render.HTML, error) {
			return "secret", errors.New("not found")
		}}
	h.RegisterRegion(spec)
	out := string(h.RenderRegion(asUser("u1"), spec, nil))
	if strings.Contains(out, "data-cui-live") || strings.Contains(out, "secret") {
		t.Fatalf("a failed render came out as %q, want an empty element with no descriptor", out)
	}
}

// A content tag is the first 8 bytes of the HTML's SHA-256 at any
// length, and computing it does not copy the HTML.
func TestContentTagHashesWithoutCopying(t *testing.T) {
	for _, n := range []int{0, 1, 511, 512, 513, 64 << 10} {
		s := strings.Repeat("x", n)
		sum := sha256.Sum256([]byte(s))
		if got, want := contentTag(render.HTML(s)), hex.EncodeToString(sum[:8]); got != want {
			t.Fatalf("len %d: tag %s, want %s", n, got, want)
		}
	}
	short, long := render.HTML("<li>a</li>"), render.HTML(strings.Repeat("<li>row</li>", 6000))
	a := testing.AllocsPerRun(50, func() { contentTag(short) })
	b := testing.AllocsPerRun(50, func() { contentTag(long) })
	if b > a {
		t.Fatalf("a 72 KB region allocates %v times, a short one %v: the hash copies the HTML", b, a)
	}
}

// A value stamped into every render of a page is no change either; one of
// any other input is, and so is what stands around it.
func TestAValueNewOnEveryPageIsNoChange(t *testing.T) {
	form := func(carry, value, label string) render.HTML {
		return render.HTML(`<form><input data-hui-carry` + carry + ` name="visit" type="hidden" value="` + value + `"><input name="q" value="a">` + label + `</form>`)
	}
	if contentTag(form(`="new"`, "one", "Save")) != contentTag(form(`="new"`, "two", "Save")) {
		t.Error("a value that is new on every page counts as a change")
	}
	if contentTag(form(`="new"`, "one", "Save")) == contentTag(form(`="new"`, "one", "Withdraw")) {
		t.Error("new words after the input are missed")
	}
	if contentTag(form("", "one", "Save")) == contentTag(form("", "two", "Save")) {
		t.Error("the version an edit begins from is missed")
	}
}

func TestAFormsTokenIsNoChange(t *testing.T) {
	form := func(token, label string) render.HTML {
		field := middleware.CSRFHiddenInput(middleware.MaskCSRFToken(token))
		return render.HTML("<form>" + field + "<button>" + label + "</button></form><form>" + field + "</form>")
	}
	a, b := form("secret", "Approve"), form("secret", "Approve")
	if a == b {
		t.Fatal("two renders carry one mask, so this proves nothing")
	}
	if contentTag(a) != contentTag(b) {
		t.Error("a region with a form changes on every sync")
	}
	if contentTag(a) == contentTag(form("secret", "Withdraw")) {
		t.Error("a change after the token is missed")
	}
}

func TestVersionPrefersTheDeclaredColumn(t *testing.T) {
	h := newTestHub(newMemStore())
	at := time.Date(2026, 1, 2, 3, 4, 5, 6000, time.UTC)
	row := map[string]any{"id": "1", "rev": int64(7), "updated_at": at}
	want := "v" + strconv.FormatInt(at.UnixMicro(), 10)
	if got := h.Version("docs", row); got != want {
		t.Fatalf("undeclared: %q, want %q", got, want)
	}
	h.RegisterVersionColumn("docs", "rev")
	for _, tc := range []struct {
		rev  any
		want string
	}{
		{int64(7), "w7"}, {7, "w7"}, {float64(7), "w7"}, {[]byte("7"), "w7"}, {"7", "w7"},
		{nil, want}, {int64(-1), want}, {7.5, want}, {"seven", want},
	} {
		row["rev"] = tc.rev
		if got := h.Version("docs", row); got != tc.want {
			t.Errorf("rev %#v: %q, want %q", tc.rev, got, tc.want)
		}
	}
	if got := h.Version("other", map[string]any{"rev": int64(7)}); got[0] != 'h' {
		t.Fatalf("another entity took docs' column: %q", got)
	}
	h.RegisterVersionColumn("docs", "rev")
	mustPanic(t, "a second, different version column", func() { h.RegisterVersionColumn("docs", "other") })
}

// A sync renders each region at most once: one that lists a name and
// params twice, under one signing key or two, answers 400 before any
// join or render, so 256 entries of one large region cost nothing; the
// distinct regions of a sync render once each.
func TestSyncRendersEachRegionOnce(t *testing.T) {
	h := newTestHub(newMemStore())
	var joins, renders atomic.Int32
	c := testChannel(h, "grp/{grp}", func(context.Context, map[string]string) (string, error) {
		joins.Add(1)
		return "member", nil
	})
	spec := &RegionSpec{Name: uniq("once"), Channels: []*ChannelSpec{c},
		Render: func(context.Context, map[string]string) (render.HTML, error) {
			renders.Add(1)
			return "box", nil
		}}
	h.RegisterRegion(spec)
	ctx := asUser("u1")
	at := func(grp string) string {
		return h.sign(ctx, descriptor{Name: spec.Name, Params: map[string]string{"grp": grp}})
	}
	regions := make([]syncRegion, MaxRegionsPerSync)
	for i := range regions {
		regions[i] = syncRegion{I: i, D: at("x")}
	}
	if _, code := syncAs(t, h, ctx, syncRequest{Regions: regions}); code != http.StatusBadRequest || joins.Load() != 0 || renders.Load() != 0 {
		t.Fatalf("%d entries of one region: status %d, %d joins, %d renders, want 400 and none", len(regions), code, joins.Load(), renders.Load())
	}
	old := at("x")
	h.env.Keys = [][]byte{[]byte("next-key-0123456789abcdef0123456"), h.env.Keys[0]}
	if _, code := syncAs(t, h, ctx, syncRequest{Regions: []syncRegion{{I: 0, D: old}, {I: 1, D: at("x")}}}); code != http.StatusBadRequest || renders.Load() != 0 {
		t.Fatalf("one region under the old and the new key: status %d, %d renders, want 400 and none", code, renders.Load())
	}
	resp, code := syncAs(t, h, ctx, syncRequest{Regions: []syncRegion{{I: 0, D: at("x")}, {I: 1, D: at("y"), Tag: contentTag("box")}}})
	if code != http.StatusOK || renders.Load() != 2 || len(resp.Regions) != 1 || resp.Regions["0"].HTML != "box" {
		t.Fatalf("two regions: status %d, %d renders, answer %+v, want 200, 2 and the changed one", code, renders.Load(), resp.Regions)
	}
}

// The names and params a sync keeps to refuse a second entry stop at
// MaxRegionsPerSync, even for a run that skipped the body bounds.
func TestSyncRenderMemoIsBounded(t *testing.T) {
	h := newTestHub(newMemStore())
	c := testChannel(h, "grp/{grp}", nil)
	spec := listRegion(h, c, "items", "grp")
	ctx := asUser("u1")
	regions := make([]syncRegion, MaxRegionsPerSync+8)
	for i := range regions {
		regions[i] = syncRegion{I: i, D: h.sign(ctx, descriptor{Name: spec.Name, Params: map[string]string{"grp": itoa(i)}})}
	}
	run := h.newSyncRun(WithJoinMemo(ctx), syncRequest{Regions: regions})
	if status := run.renderRegions(); status != http.StatusOK || len(run.renders) != MaxRegionsPerSync {
		t.Fatalf("status %d, %d renders kept, want 200 and the cap %d", status, len(run.renders), MaxRegionsPerSync)
	}
}

// A sync's answer stops at MaxSyncAnswer bytes as JSON encodes them,
// region HTML, record fields and values together: past it the sync
// answers 413, which the page splits, and one region past the cap alone
// answers 413 too. An unchanged region adds nothing.
func TestSyncAnswerIsBounded(t *testing.T) {
	s := newMemStore()
	h := newTestHub(s)
	half := strings.Repeat("x", MaxSyncAnswer/2)
	spec := &RegionSpec{Name: uniq("big"), Channels: []*ChannelSpec{testChannel(h, "grp/{grp}", nil)},
		Render: func(_ context.Context, p map[string]string) (render.HTML, error) {
			if p["grp"] == "lt" {
				// A third of the cap, six times over once < is escaped.
				return render.HTML(strings.Repeat("<", MaxSyncAnswer/3)), nil
			}
			return render.HTML(half), nil
		}}
	h.RegisterRegion(spec)
	ctx := asUser("u1")
	at := func(i int, grp, tag string) syncRegion {
		return syncRegion{I: i, D: h.sign(ctx, descriptor{Name: spec.Name, Params: map[string]string{"grp": grp}}), Tag: tag}
	}
	valField(h, "docs")
	for _, id := range []string{"1", "2"} {
		s.put("docs", map[string]any{"id": id, "val": half})
	}
	recs := syncRequest{Recs: map[string]map[string]string{"docs": {"1": "old", "2": "old"}}, Fields: map[string][]string{"docs": {"val"}}}
	for name, tc := range map[string]struct {
		req  syncRequest
		want int
	}{
		"one region at half the cap":    {syncRequest{Regions: []syncRegion{at(0, "a", "")}}, http.StatusOK},
		"two regions at half the cap":   {syncRequest{Regions: []syncRegion{at(0, "a", ""), at(1, "b", "")}}, http.StatusRequestEntityTooLarge},
		"one of them unchanged":         {syncRequest{Regions: []syncRegion{at(0, "a", ""), at(1, "b", contentTag(render.HTML(half)))}}, http.StatusOK},
		"one region past the cap alone": {syncRequest{Regions: []syncRegion{at(0, "lt", "")}}, http.StatusRequestEntityTooLarge},
		"two records at half the cap":   {recs, http.StatusRequestEntityTooLarge},
		"a region and a record":         {syncRequest{Regions: []syncRegion{at(0, "a", "")}, Recs: map[string]map[string]string{"docs": {"1": "old"}}, Fields: recs.Fields}, http.StatusRequestEntityTooLarge},
		"one record at half the cap":    {syncRequest{Recs: map[string]map[string]string{"docs": {"1": "old"}}, Fields: recs.Fields}, http.StatusOK},
	} {
		w := serveSync(h, ctx, must(json.Marshal(tc.req)))
		if w.Code != tc.want {
			t.Errorf("%s: status %d, want %d", name, w.Code, tc.want)
		}
		if w.Body.Len() > MaxSyncAnswer+64<<10 {
			t.Errorf("%s: %d bytes answered, past the %d cap", name, w.Body.Len(), MaxSyncAnswer)
		}
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// A sync stops at syncDeadline: a join, a region render or a value read
// still running then ends it with 503, which the page retries, and no
// later join, render or read starts.
func TestSyncStopsAtItsDeadline(t *testing.T) {
	slow := func(calls *atomic.Int32, ctx context.Context) {
		calls.Add(1)
		<-ctx.Done()
	}
	// late is a join that counts a call starting after the deadline.
	late := func(calls *atomic.Int32) func(context.Context, map[string]string) (string, error) {
		return func(ctx context.Context, _ map[string]string) (string, error) {
			if ctx.Err() != nil {
				calls.Add(1)
			}
			return "member", nil
		}
	}
	for name, setup := range map[string]func(h *Hub, calls *atomic.Int32) syncRequest{
		"join": func(h *Hub, calls *atomic.Int32) syncRequest {
			c := testChannel(h, "grp/{grp}", func(ctx context.Context, _ map[string]string) (string, error) {
				slow(calls, ctx)
				return "member", nil
			})
			return manyRegions(h, listRegion(h, c, "items", "grp"))
		},
		"region": func(h *Hub, calls *atomic.Int32) syncRequest {
			spec := &RegionSpec{Name: uniq("slow"), Channels: []*ChannelSpec{testChannel(h, "grp/{grp}", late(calls))},
				Render: func(ctx context.Context, _ map[string]string) (render.HTML, error) {
					slow(calls, ctx)
					return "late", nil
				}}
			h.RegisterRegion(spec)
			return manyRegions(h, spec)
		},
		"value": func(h *Hub, calls *atomic.Int32) syncRequest {
			c := testChannel(h, "grp/{grp}", late(calls))
			h.SetValues(c, func(ctx context.Context, _ map[string]string, _ string) (uint64, map[string]any, error) {
				slow(calls, ctx)
				return 1, nil, nil
			})
			return syncRequest{Values: []string{"grp/1", "grp/2", "grp/3"}}
		},
		"record read": func(h *Hub, calls *atomic.Int32) syncRequest {
			read := h.env.Reader
			h.env.Reader = func(ctx context.Context, entity string) (Reader, error) {
				slow(calls, ctx)
				return read(ctx, entity)
			}
			valField(h, "a")
			valField(h, "b")
			return syncRequest{Recs: map[string]map[string]string{"a": {"1": ""}, "b": {"1": ""}}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newTestHub(newMemStore())
			var calls atomic.Int32
			req := setup(h, &calls)
			start := time.Now()
			_, code := syncAs(t, h, asUser("u1"), req)
			if took := time.Since(start); took > syncDeadline+time.Second || code != http.StatusServiceUnavailable {
				t.Fatalf("a slow %s held the sync %v and it answered %d, want at most %v and 503", name, took, code, syncDeadline)
			}
			if n := calls.Load(); n != 1 {
				t.Fatalf("%d slow calls ran, want 1: none starts after the deadline", n)
			}
		})
	}
}

// manyRegions is a sync of 3 entries of spec, each at its own grp.
func manyRegions(h *Hub, spec *RegionSpec) syncRequest {
	var req syncRequest
	for i := range 3 {
		req.Regions = append(req.Regions, syncRegion{I: i, D: h.sign(asUser("u1"), descriptor{Name: spec.Name, Params: map[string]string{"grp": itoa(i)}})})
	}
	return req
}

// A held record of an entity no field renders, or with an id that is not
// a value of the entity's key, comes back lost, as an id the viewer may
// not read does, so the answer names no private entity or key type; the
// well formed ids of the same entity are read as usual.
func TestSyncAnswersRecordsItCannotHoldAsLost(t *testing.T) {
	s := newMemStore()
	h := newTestHub(s)
	e := uniq("ent")
	valField(h, e)
	h.env.CheckID = func(_, id string) error {
		if _, err := strconv.Atoi(id); err != nil {
			return errors.New("not an integer")
		}
		return nil
	}
	s.put(e, map[string]any{"id": "1", "val": "a"})
	var asked []string
	read := h.env.Reader
	h.env.Reader = func(ctx context.Context, entity string) (Reader, error) {
		rd, err := read(ctx, entity)
		return askedReader{rd, entity, &asked}, err
	}
	resp, code := syncAs(t, h, asUser("u1"), syncRequest{
		Recs:   map[string]map[string]string{e: {"1": "old", "2": "old", "x1": "", "1\n2": ""}, "nope": {"1": "", "x": ""}},
		Fields: map[string][]string{e: {"val"}},
	})
	if code != http.StatusOK {
		t.Fatalf("status %d, want 200", code)
	}
	if want := []string{"1\n2", "2", "x1"}; !slices.Equal(resp.Lost[e], want) {
		t.Fatalf("lost of %s: %q, want %q", e, resp.Lost[e], want)
	}
	if want := []string{"1", "x"}; !slices.Equal(resp.Lost["nope"], want) {
		t.Fatalf("lost of an unregistered entity: %q, want %q", resp.Lost["nope"], want)
	}
	if r := resp.Recs[e]["1"]; r.F["val"] != "a" {
		t.Fatalf("the readable record came back as %+v", r)
	}
	if want := []string{e + ":1", e + ":2"}; !slices.Equal(asked, want) {
		t.Fatalf("the read was asked for %q, want only the well formed ids %q", asked, want)
	}
}

// askedReader records, as entity:id, each id a list read asks for.
type askedReader struct {
	Reader
	entity string
	asked  *[]string
}

func (r askedReader) List(opts crud.ListOptions) ([]map[string]any, error) {
	if opts.Where != nil {
		for _, id := range opts.Where.Values {
			*r.asked = append(*r.asked, r.entity+":"+fmt.Sprint(id))
		}
	}
	return r.Reader.List(opts)
}

// A join that fails with an error other than gone makes the sync answer
// 500, which the page retries keeping what it shows, instead of calling
// the region gone or the value denied; a gone answer still is.
func TestSyncFailsWhenAJoinGivesNoAnswer(t *testing.T) {
	h, c := projectHub(t, func(_ context.Context, p map[string]string) (string, error) {
		switch p["id"] {
		case "down":
			return "", errors.New("database is down")
		case "gone":
			return "", sql.ErrNoRows
		}
		return "member", nil
	})
	h.SetValues(c, func(context.Context, map[string]string, string) (uint64, map[string]any, error) {
		return 1, map[string]any{}, nil
	})
	spec := listRegion(h, c, "items", "id")
	ctx := asUser("u1")
	region := func(id string) syncRequest {
		d := h.sign(ctx, descriptor{Name: spec.Name, Params: map[string]string{"id": id}})
		return syncRequest{Regions: []syncRegion{{I: 1, D: d, Tag: "old"}}}
	}
	for name, req := range map[string]syncRequest{"region": region("down"), "value": {Values: []string{"project/down"}}} {
		if resp, code := syncAs(t, h, ctx, req); code != http.StatusInternalServerError {
			t.Errorf("a %s whose join failed answered %d %+v, want 500", name, code, resp)
		}
	}
	resp, code := syncAs(t, h, ctx, region("gone"))
	if code != http.StatusOK || !slices.Equal(resp.Gone, []int{1}) {
		t.Errorf("a region whose join answered gone got %d %+v, want it gone", code, resp)
	}
	resp, code = syncAs(t, h, ctx, syncRequest{Values: []string{"project/gone"}})
	if code != http.StatusOK || !slices.Equal(resp.Denied, []string{"project/gone"}) {
		t.Errorf("a value whose join answered gone got %d %+v, want it denied", code, resp)
	}
}
