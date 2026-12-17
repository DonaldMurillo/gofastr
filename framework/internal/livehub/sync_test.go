package livehub

import (
	"bytes"
	"context"
	"crypto/sha256"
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
// malformed id is refused before anything is read; the record cap counts
// every entity together.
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
		"unregistered entity":          {map[string]map[string]string{"nope": {"1": ""}}, http.StatusBadRequest},
		"empty id":                     {map[string]map[string]string{e: {"": ""}}, http.StatusBadRequest},
		"control in id":                {map[string]map[string]string{e: {"1\n2": ""}}, http.StatusBadRequest},
		"long id":                      {map[string]map[string]string{e: {string(make([]byte, maxIDLen+1)): ""}}, http.StatusBadRequest},
		"over the cap across entities": {map[string]map[string]string{e: half("a"), other: half("b")}, http.StatusRequestEntityTooLarge},
	} {
		if _, code := syncAs(t, h, asUser("u1"), syncRequest{Recs: tc.recs}); code != tc.want {
			t.Errorf("%s: status %d, want %d", name, code, tc.want)
		}
	}
	if reads.Load() != 0 {
		t.Fatalf("refused syncs read %d times", reads.Load())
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
