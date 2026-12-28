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
	"os"
	"os/exec"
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
	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
)

func serveSync(h *Hub, ctx context.Context, body []byte) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, SyncPath, bytes.NewReader(body)).WithContext(ctx)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeSync(w, r)
	return w
}

func syncAs(t *testing.T, h *Hub, ctx context.Context, r syncRequest) (syncResponse, int) {
	t.Helper()
	w := serveSync(h, ctx, must(json.Marshal(r))(t))
	var resp syncResponse
	if w.Code == http.StatusOK {
		noErr(t, json.Unmarshal(w.Body.Bytes(), &resp))
	}
	return resp, w.Code
}

func attr(markup, name string) (string, bool) {
	_, rest, ok := strings.Cut(markup, " "+name+`="`)
	if !ok {
		return "", false
	}
	v, _, ok := strings.Cut(rest, `"`)
	return html.UnescapeString(v), ok
}

func countedRegion(h *Hub, runs *atomic.Int32, secret string, chans ...*ChannelSpec) *RegionSpec {
	spec := &RegionSpec{Name: uniq("gated"), Channels: chans, Render: func(context.Context, map[string]string) (render.HTML, error) {
		runs.Add(1)
		return render.HTML(secret), nil
	}}
	h.RegisterRegion(spec)
	return spec
}

func denyAll(context.Context, map[string]string) (string, error) { return "", nil }

func assertGated(t *testing.T, what, out string, runs *atomic.Int32) {
	t.Helper()
	req(t, runs.Load() == 0 && !strings.Contains(out, "secret") && !strings.Contains(out, "data-cui-live"), "%s: runs=%d out=%q", what, runs.Load(), out)
}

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

func manyRegions(h *Hub, spec *RegionSpec) syncRequest {
	var r syncRequest
	for i := range 3 {
		r.Regions = append(r.Regions, syncRegion{I: i, D: h.sign(asUser("u1"), descriptor{Name: spec.Name, Params: map[string]string{"grp": itoa(i)}})})
	}
	return r
}

// --- Sync tests ---

func TestSyncBodyBounds(t *testing.T) {
	h := newTestHub(newMemStore())
	req(t, serveSync(h, asUser("u1"), []byte(`{"values":["`+strings.Repeat("x", MaxSyncBody)+`"]}`)).Code == http.StatusRequestEntityTooLarge, "oversize body")
	valField(h, "items")
	recs := map[string]string{}
	for i := range filter.MaxINListEntries {
		recs[itoa(i)] = "v1"
	}
	_, code := syncAs(t, h, asUser("u1"), syncRequest{Recs: map[string]map[string]string{"items": recs}})
	req(t, code == http.StatusOK, "cap=%d", code)
	recs[itoa(filter.MaxINListEntries)] = "v1"
	_, code = syncAs(t, h, asUser("u1"), syncRequest{Recs: map[string]map[string]string{"items": recs}})
	req(t, code == http.StatusRequestEntityTooLarge, "over cap=%d", code)
	values := make([]string, MaxJoin+1)
	for i := range values {
		values[i] = fmt.Sprint("p/", i)
	}
	_, c1 := syncAs(t, h, asUser("u1"), syncRequest{Values: values})
	_, c2 := syncAs(t, h, asUser("u1"), syncRequest{Regions: make([]syncRegion, MaxRegionsPerSync+1)})
	_, c3 := syncAs(t, h, asUser("u1"), syncRequest{Values: []string{strings.Repeat("a", MaxAddr+1)}})
	req(t, c1 == http.StatusRequestEntityTooLarge && c2 == http.StatusRequestEntityTooLarge && c3 == http.StatusBadRequest, "%d %d %d", c1, c2, c3)
}

func TestSyncRefusesRecordsItCannotHold(t *testing.T) {
	h, e, other := newTestHub(newMemStore()), uniq("ent"), uniq("ent")
	valField(h, e)
	valField(h, other)
	var reads atomic.Int32
	read := h.env.Reader
	h.env.Reader = func(ctx context.Context, entity string) (Reader, error) { reads.Add(1); return read(ctx, entity) }
	half := func(p string) map[string]string {
		out := map[string]string{}
		for i := range MaxRecsPerSync/2 + 1 {
			out[p+itoa(i)] = ""
		}
		return out
	}
	for name, tc := range map[string]struct {
		recs map[string]map[string]string
		want int
	}{
		"unregistered": {map[string]map[string]string{"nope": {"1": ""}}, http.StatusOK},
		"empty id":     {map[string]map[string]string{e: {"": ""}}, http.StatusOK},
		"ctrl id":      {map[string]map[string]string{e: {"1\n2": ""}}, http.StatusOK},
		"long id":      {map[string]map[string]string{e: {string(make([]byte, maxIDLen+1)): ""}}, http.StatusOK},
		"over cap":     {map[string]map[string]string{e: half("a"), other: half("b")}, http.StatusRequestEntityTooLarge},
	} {
		resp, code := syncAs(t, h, asUser("u1"), syncRequest{Recs: tc.recs})
		chk(t, code == tc.want, "%s: %d", name, code)
		for entity, ids := range tc.recs {
			chk(t, code != http.StatusOK || slices.Equal(resp.Lost[entity], sortedKeys(ids)), "%s: lost=%v", name, resp.Lost[entity])
		}
	}
	req(t, reads.Load() == 0, "reads=%d", reads.Load())
}

func TestSyncRendersOnlyWhatTheJoinAdmits(t *testing.T) {
	s := newMemStore()
	h := newTestHub(s)
	c := testChannel(h, "grp/{grp}", func(ctx context.Context, _ map[string]string) (string, error) {
		if viewer(ctx) == "u2" {
			return Deny, nil
		}
		return "member", nil
	})
	spec := listRegion(h, c, "items", "grp")
	s.put("items", map[string]any{"id": "1", "val": "a", "grp": "x"})
	u1 := asUser("u1")
	d1 := h.sign(u1, descriptor{Name: spec.Name, Params: map[string]string{"grp": "x"}})
	resp, code := syncAs(t, h, u1, syncRequest{Regions: []syncRegion{{I: 3, D: d1, Tag: "stale"}}})
	req(t, code == http.StatusOK && resp.Regions["3"].HTML == "1:a;" && len(resp.Gone) == 0, "u1=%+v", resp)
	again, _ := syncAs(t, h, u1, syncRequest{Regions: []syncRegion{{I: 3, D: d1, Tag: resp.Regions["3"].Tag}}})
	req(t, len(again.Regions) == 0, "unchanged returned")

	u2 := asUser("u2")
	d2 := h.sign(u2, descriptor{Name: spec.Name, Params: map[string]string{"grp": "x"}})
	resp, code = syncAs(t, h, u2, syncRequest{Regions: []syncRegion{{I: 3, D: d2, Tag: "stale"}}})
	req(t, code == http.StatusOK && len(resp.Regions) == 0 && slices.Equal(resp.Gone, []int{3}), "u2=%+v", resp)
}

func TestSyncRunsEachJoinOncePerAddress(t *testing.T) {
	h := newTestHub(newMemStore())
	var calls atomic.Int32
	c := testChannel(h, "grp/{grp}", func(context.Context, map[string]string) (string, error) { calls.Add(1); return "member", nil })
	ctx := asUser("u1")
	var regions []syncRegion
	for i := range 5 {
		spec := listRegion(h, c, "items", "grp")
		regions = append(regions, syncRegion{I: i, D: h.sign(ctx, descriptor{Name: spec.Name, Params: map[string]string{"grp": "x"}})})
	}
	_, code := syncAs(t, h, ctx, syncRequest{Regions: regions})
	req(t, code == http.StatusOK && calls.Load() == 1, "code=%d calls=%d", code, calls.Load())
}

func TestDescriptorBindsViewerTenantAndParams(t *testing.T) {
	h := newTestHub(newMemStore())
	d := h.sign(asUser("u1"), descriptor{Name: "r", Params: map[string]string{"grp": "a"}})
	_, ok1 := h.verify(asUser("u1"), d)
	_, ok2 := h.verify(asUser("u2"), d)
	_, ok3 := h.verify(inTenant(asUser("u1"), "t2"), d)
	other := h.sign(asUser("u1"), descriptor{Name: "r", Params: map[string]string{"grp": "b"}})
	payload, _, _ := strings.Cut(other, ".")
	_, sum, _ := strings.Cut(d, ".")
	_, ok4 := h.verify(asUser("u1"), payload+"."+sum)
	rotated := newTestHub(newMemStore())
	rotated.env.Keys = [][]byte{[]byte("new-key-0123456789abcdef01234567"), h.env.Keys[0]}
	_, ok5 := rotated.verify(asUser("u1"), d)
	req(t, ok1 && !ok2 && !ok3 && !ok4 && ok5, "verify=%v %v %v %v %v", ok1, ok2, ok3, ok4, ok5)
}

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
	v := resp.Values["project/1"]
	req(t, code == http.StatusOK && len(resp.Values) == 1 && v.V == "3" && string(v.O) == `{"aud":"member:u1"}` && slices.Equal(resp.Denied, []string{"project/gone", "plain/1", "nope/1"}), "resp=%+v", resp)
	resp, _ = syncAs(t, h, asUser("stranger"), syncRequest{Values: []string{"project/1"}})
	req(t, len(resp.Values) == 0 && slices.Equal(resp.Denied, []string{"project/1"}), "stranger=%+v", resp)
}

func TestSyncReadsHeldRecordsAsTheViewer(t *testing.T) {
	s := newMemStore()
	h := newTestHub(s)
	valField(h, "items")
	s.put("items", map[string]any{"id": "1", "val": "a", "owner": "u1"})
	s.put("items", map[string]any{"id": "2", "val": "b", "owner": "u2"})
	s.canRead = func(uid, _ string, row map[string]any) bool { return row["owner"] == uid }
	resp, code := syncAs(t, h, asUser("u1"), syncRequest{Recs: map[string]map[string]string{"items": {"1": "old", "2": "old"}}, Fields: map[string][]string{"items": {"val", "val", "nope"}}})
	r := resp.Recs["items"]["1"]
	req(t, code == http.StatusOK && r.V != "" && r.F["val"] == "a" && len(r.F) == 1 && len(resp.Recs["items"]) == 1 && slices.Equal(resp.Lost["items"], []string{"2"}), "resp=%+v", resp)
}

func TestSyncRenderFailures(t *testing.T) {
	h := newTestHub(newMemStore())
	c := testChannel(h, "grp/{grp}", nil)
	fail := func(err error) *RegionSpec {
		spec := &RegionSpec{Name: uniq("boom"), Channels: []*ChannelSpec{c}, Render: func(context.Context, map[string]string) (render.HTML, error) { return "", err }}
		h.RegisterRegion(spec)
		return spec
	}
	ctx, p := asUser("u1"), map[string]string{"grp": "x"}
	gone, boom := fail(fmt.Errorf("wrap: %w", crud.ErrForbidden)), fail(errors.New("disk on fire"))
	resp, code := syncAs(t, h, ctx, syncRequest{Regions: []syncRegion{{I: 1, D: h.sign(ctx, descriptor{Name: gone.Name, Params: p})}, {I: 2, D: "forged.sig"}}})
	req(t, code == http.StatusOK && slices.Equal(resp.Gone, []int{1, 2}), "gone=%d %+v", code, resp)
	_, code = syncAs(t, h, ctx, syncRequest{Regions: []syncRegion{{I: 1, D: h.sign(ctx, descriptor{Name: boom.Name, Params: p})}}})
	req(t, code == http.StatusInternalServerError, "boom=%d", code)
}

func TestCanceledSyncAnswers499(t *testing.T) {
	h := newTestHub(newMemStore())
	ctx, cancel := context.WithCancel(asUser("u1"))
	c := testChannel(h, "grp/{grp}", func(context.Context, map[string]string) (string, error) { cancel(); return "member", nil })
	spec := listRegion(h, c, "items", "grp")
	d := h.sign(ctx, descriptor{Name: spec.Name, Params: map[string]string{"grp": "x"}})
	_, status := h.sync(ctx, syncRequest{Regions: []syncRegion{{I: 1, D: d}}})
	req(t, status == statusCanceled, "status=%d", status)
}

func TestRenderRegionCarriesItsAddresses(t *testing.T) {
	h := newTestHub(newMemStore())
	a, b := testChannel(h, "project/{project_id}", nil), testChannel(h, "team/{team}", nil)
	spec := &RegionSpec{Name: uniq("r"), Channels: []*ChannelSpec{a, b, a}, Render: func(context.Context, map[string]string) (render.HTML, error) { return "x", nil }}
	h.RegisterRegion(spec)
	ctx := inTenant(asUser("u1"), "t1")
	out := string(h.RenderRegion(ctx, spec, map[string]string{"project_id": "7", "team": "a b"}))
	ch, _ := attr(out, "data-cui-live-ch")
	_, hasRT := attr(out, "data-cui-live-rt")
	req(t, ch == "project/7 team/a%20b" && !hasRT, "ch=%q hasRT=%v", ch, hasRT)
	h.SetForRecord(spec, "projects", "project_id")
	rt, _ := attr(string(h.RenderRegion(ctx, spec, map[string]string{"project_id": "7", "team": "a"})), "data-cui-live-rt")
	req(t, rt == h.tag("t1", "projects", "7"), "rt=%q", rt)
}

func TestRenderFeed(t *testing.T) {
	out := string(RenderFeed(FeedSeed{Addr: "doc/1", Rev: 4, Obj: json.RawMessage(`{"s":"<\"x\">"}`)}, "s", "bench.title"))
	req(t, strings.HasPrefix(out, "<template ") && !strings.Contains(out, `<"x">`), "out=%s", out)
	raw, _ := attr(out, "data-cui-live-feed")
	var got feedAttr
	err := json.Unmarshal([]byte(raw), &got)
	ch, _ := attr(out, "data-cui-live-ch")
	req(t, err == nil && got.A == "doc/1" && got.K == "s" && got.S == "bench.title" && got.V == "4" && ch == "doc/1" && (string(got.O) == `{"s":"\u003c\"x\"\u003e"}` || string(got.O) == `{"s":"<\"x\">"}`), "got=%+v", got)
}

func TestRegionPastTheDescriptorBoundRendersStatic(t *testing.T) {
	h := newTestHub(newMemStore())
	var logged bytes.Buffer
	h.env.Logger = slog.New(slog.NewTextHandler(&logged, nil))
	spec := listRegion(h, testChannel(h, "grp/{grp}", nil), "items", "grp")
	extra := map[string]string{"grp": "a", "pad": strings.Repeat("a", 1000)}
	d, ok := attr(string(h.RenderRegion(asUser("u1"), spec, extra)), "data-cui-live")
	_, verified := h.verify(asUser("u1"), d)
	req(t, ok && verified, "under-bound failed")
	extra["pad"] = strings.Repeat("a", 1600)
	long := string(h.RenderRegion(asUser("u1"), spec, extra))
	req(t, !strings.Contains(long, "data-cui-live") && strings.Contains(logged.String(), "too long to sync") && strings.Contains(logged.String(), spec.Name), "long=%q log=%s", long, logged.String())
}

func TestFailedRenderSignsNoDescriptor(t *testing.T) {
	h := newTestHub(newMemStore())
	spec := &RegionSpec{Name: uniq("boom"), Render: func(context.Context, map[string]string) (render.HTML, error) {
		return "secret", errors.New("not found")
	}}
	h.RegisterRegion(spec)
	out := string(h.RenderRegion(asUser("u1"), spec, nil))
	req(t, !strings.Contains(out, "data-cui-live") && !strings.Contains(out, "secret"), "out=%q", out)
}

func TestContentTagHashesWithoutCopying(t *testing.T) {
	for _, n := range []int{0, 1, 511, 512, 513, 64 << 10} {
		s := strings.Repeat("x", n)
		sum := sha256.Sum256([]byte(s))
		req(t, contentTag(render.HTML(s)) == hex.EncodeToString(sum[:8]), "len %d mismatch", n)
	}
	big := render.HTML(strings.Repeat("<li>row</li>", 6000))
	a := testing.AllocsPerRun(50, func() { contentTag("<li>a</li>") })
	b := testing.AllocsPerRun(50, func() { contentTag(big) })
	req(t, b <= a, "allocs %v > %v", b, a)
}

func TestAValueNewOnEveryPageIsNoChange(t *testing.T) {
	form := func(carry, value, label string) render.HTML {
		return render.HTML(`<form><input data-hui-carry` + carry + ` name="visit" type="hidden" value="` + value + `"><input name="q" value="a">` + label + `</form>`)
	}
	chk(t, contentTag(form(`="new"`, "one", "Save")) == contentTag(form(`="new"`, "two", "Save")), "carry=new changed")
	chk(t, contentTag(form(`="new"`, "one", "Save")) != contentTag(form(`="new"`, "one", "Withdraw")), "label missed")
	chk(t, contentTag(form("", "one", "Save")) != contentTag(form("", "two", "Save")), "plain carry missed")
}

func TestAFormsTokenIsNoChange(t *testing.T) {
	form := func(tok, label string) render.HTML {
		field := middleware.CSRFHiddenInput(middleware.MaskCSRFToken(tok))
		return render.HTML("<form>" + field + "<button>" + label + "</button></form><form>" + field + "</form>")
	}
	a, b := form("secret", "Approve"), form("secret", "Approve")
	req(t, a != b, "same mask")
	chk(t, contentTag(a) == contentTag(b), "token counted as change")
	chk(t, contentTag(a) != contentTag(form("secret", "Withdraw")), "change after token missed")
}

func TestVersionPrefersTheDeclaredColumn(t *testing.T) {
	h, at := newTestHub(newMemStore()), time.Date(2026, 1, 2, 3, 4, 5, 6000, time.UTC)
	row, want := map[string]any{"id": "1", "rev": int64(7), "updated_at": at}, "v"+strconv.FormatInt(at.UnixMicro(), 10)
	req(t, h.Version("docs", row) == want, "undeclared mismatch")
	h.RegisterVersionColumn("docs", "rev")
	for _, tc := range []struct {
		rev  any
		want string
	}{
		{int64(7), "w7"}, {7, "w7"}, {float64(7), "w7"}, {[]byte("7"), "w7"}, {"7", "w7"},
		{nil, want}, {int64(-1), want}, {7.5, want}, {"seven", want},
	} {
		row["rev"] = tc.rev
		chk(t, h.Version("docs", row) == tc.want, "rev %#v", tc.rev)
	}
	req(t, h.Version("other", map[string]any{"rev": int64(7)})[0] == 'h', "leaked column")
	h.RegisterVersionColumn("docs", "rev")
	mustPanic(t, "different version column", func() { h.RegisterVersionColumn("docs", "other") })
}

func TestSyncRendersEachRegionOnce(t *testing.T) {
	h := newTestHub(newMemStore())
	var joins, renders atomic.Int32
	c := testChannel(h, "grp/{grp}", func(context.Context, map[string]string) (string, error) { joins.Add(1); return "member", nil })
	spec := &RegionSpec{Name: uniq("once"), Channels: []*ChannelSpec{c}, Render: func(context.Context, map[string]string) (render.HTML, error) { renders.Add(1); return "box", nil }}
	h.RegisterRegion(spec)
	ctx := asUser("u1")
	at := func(grp string) string {
		return h.sign(ctx, descriptor{Name: spec.Name, Params: map[string]string{"grp": grp}})
	}
	regions := make([]syncRegion, MaxRegionsPerSync)
	for i := range regions {
		regions[i] = syncRegion{I: i, D: at("x")}
	}
	_, code := syncAs(t, h, ctx, syncRequest{Regions: regions})
	req(t, code == http.StatusBadRequest && joins.Load() == 0 && renders.Load() == 0, "dup allowed")
	old := at("x")
	h.env.Keys = [][]byte{[]byte("next-key-0123456789abcdef0123456"), h.env.Keys[0]}
	_, code = syncAs(t, h, ctx, syncRequest{Regions: []syncRegion{{I: 0, D: old}, {I: 1, D: at("x")}}})
	req(t, code == http.StatusBadRequest && renders.Load() == 0, "rotated dup allowed")
	resp, code := syncAs(t, h, ctx, syncRequest{Regions: []syncRegion{{I: 0, D: at("x")}, {I: 1, D: at("y"), Tag: contentTag("box")}}})
	req(t, code == http.StatusOK && renders.Load() == 2 && len(resp.Regions) == 1 && resp.Regions["0"].HTML == "box", "two regions failed")
}

func TestSyncRenderMemoIsBounded(t *testing.T) {
	h := newTestHub(newMemStore())
	spec := listRegion(h, testChannel(h, "grp/{grp}", nil), "items", "grp")
	ctx, regions := asUser("u1"), make([]syncRegion, MaxRegionsPerSync+8)
	for i := range regions {
		regions[i] = syncRegion{I: i, D: h.sign(ctx, descriptor{Name: spec.Name, Params: map[string]string{"grp": itoa(i)}})}
	}
	run := h.newSyncRun(WithJoinMemo(ctx), syncRequest{Regions: regions})
	req(t, run.renderRegions() == http.StatusOK && len(run.renders) == MaxRegionsPerSync, "memo=%d", len(run.renders))
}

func TestSyncAnswerIsBounded(t *testing.T) {
	s, half := newMemStore(), strings.Repeat("x", MaxSyncAnswer/2)
	h := newTestHub(s)
	spec := &RegionSpec{Name: uniq("big"), Channels: []*ChannelSpec{testChannel(h, "grp/{grp}", nil)}, Render: func(_ context.Context, p map[string]string) (render.HTML, error) {
		if p["grp"] == "lt" {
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
	s.put("docs", map[string]any{"id": "1", "val": half})
	s.put("docs", map[string]any{"id": "2", "val": half})
	fields := map[string][]string{"docs": {"val"}}
	for name, tc := range map[string]struct {
		r    syncRequest
		want int
	}{
		"one region":  {syncRequest{Regions: []syncRegion{at(0, "a", "")}}, http.StatusOK},
		"two regions": {syncRequest{Regions: []syncRegion{at(0, "a", ""), at(1, "b", "")}}, http.StatusRequestEntityTooLarge},
		"one same":    {syncRequest{Regions: []syncRegion{at(0, "a", ""), at(1, "b", contentTag(render.HTML(half)))}}, http.StatusOK},
		"escaped":     {syncRequest{Regions: []syncRegion{at(0, "lt", "")}}, http.StatusRequestEntityTooLarge},
		"two recs":    {syncRequest{Recs: map[string]map[string]string{"docs": {"1": "old", "2": "old"}}, Fields: fields}, http.StatusRequestEntityTooLarge},
		"reg+rec":     {syncRequest{Regions: []syncRegion{at(0, "a", "")}, Recs: map[string]map[string]string{"docs": {"1": "old"}}, Fields: fields}, http.StatusRequestEntityTooLarge},
		"one rec":     {syncRequest{Recs: map[string]map[string]string{"docs": {"1": "old"}}, Fields: fields}, http.StatusOK},
	} {
		w := serveSync(h, ctx, must(json.Marshal(tc.r))(t))
		chk(t, w.Code == tc.want && w.Body.Len() <= MaxSyncAnswer+64<<10, "%s: %d len=%d", name, w.Code, w.Body.Len())
	}
}

func TestSyncStopsAtItsDeadline(t *testing.T) {
	slow := func(calls *atomic.Int32, ctx context.Context) { calls.Add(1); <-ctx.Done() }
	late := func(calls *atomic.Int32) func(context.Context, map[string]string) (string, error) {
		return func(ctx context.Context, _ map[string]string) (string, error) {
			if ctx.Err() != nil {
				calls.Add(1)
			}
			return "member", nil
		}
	}
	for name, setup := range map[string]func(*Hub, *atomic.Int32) syncRequest{
		"join": func(h *Hub, calls *atomic.Int32) syncRequest {
			c := testChannel(h, "grp/{grp}", func(ctx context.Context, _ map[string]string) (string, error) { slow(calls, ctx); return "member", nil })
			return manyRegions(h, listRegion(h, c, "items", "grp"))
		},
		"region": func(h *Hub, calls *atomic.Int32) syncRequest {
			spec := &RegionSpec{Name: uniq("slow"), Channels: []*ChannelSpec{testChannel(h, "grp/{grp}", late(calls))}, Render: func(ctx context.Context, _ map[string]string) (render.HTML, error) {
				slow(calls, ctx)
				return "late", nil
			}}
			h.RegisterRegion(spec)
			return manyRegions(h, spec)
		},
		"value": func(h *Hub, calls *atomic.Int32) syncRequest {
			h.SetValues(testChannel(h, "grp/{grp}", late(calls)), func(ctx context.Context, _ map[string]string, _ string) (uint64, map[string]any, error) {
				slow(calls, ctx)
				return 1, nil, nil
			})
			return syncRequest{Values: []string{"grp/1", "grp/2", "grp/3"}}
		},
		"record read": func(h *Hub, calls *atomic.Int32) syncRequest {
			read := h.env.Reader
			h.env.Reader = func(ctx context.Context, entity string) (Reader, error) { slow(calls, ctx); return read(ctx, entity) }
			valField(h, "a")
			valField(h, "b")
			return syncRequest{Recs: map[string]map[string]string{"a": {"1": ""}, "b": {"1": ""}}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newTestHub(newMemStore())
			var calls atomic.Int32
			r := setup(h, &calls)
			start := time.Now()
			_, code := syncAs(t, h, asUser("u1"), r)
			req(t, time.Since(start) <= syncDeadline+time.Second && code == http.StatusServiceUnavailable && calls.Load() == 1, "took=%v code=%d calls=%d", time.Since(start), code, calls.Load())
		})
	}
}

func TestSyncAnswersRecordsItCannotHoldAsLost(t *testing.T) {
	s, e := newMemStore(), uniq("ent")
	h := newTestHub(s)
	valField(h, e)
	h.env.CheckID = func(_, id string) error { _, err := strconv.Atoi(id); return err }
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
	req(t, code == http.StatusOK && slices.Equal(resp.Lost[e], []string{"1\n2", "2", "x1"}) && slices.Equal(resp.Lost["nope"], []string{"1", "x"}) && resp.Recs[e]["1"].F["val"] == "a" && slices.Equal(asked, []string{e + ":1", e + ":2"}), "resp=%+v asked=%v", resp, asked)
}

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
	spec, ctx := listRegion(h, c, "items", "id"), asUser("u1")
	region := func(id string) syncRequest {
		return syncRequest{Regions: []syncRegion{{I: 1, D: h.sign(ctx, descriptor{Name: spec.Name, Params: map[string]string{"id": id}}), Tag: "old"}}}
	}
	for name, r := range map[string]syncRequest{"region": region("down"), "value": {Values: []string{"project/down"}}} {
		_, code := syncAs(t, h, ctx, r)
		chk(t, code == http.StatusInternalServerError, "%s=%d", name, code)
	}
	resp, code := syncAs(t, h, ctx, region("gone"))
	chk(t, code == http.StatusOK && slices.Equal(resp.Gone, []int{1}), "region gone=%+v", resp)
	resp, code = syncAs(t, h, ctx, syncRequest{Values: []string{"project/gone"}})
	chk(t, code == http.StatusOK && slices.Equal(resp.Denied, []string{"project/gone"}), "val gone=%+v", resp)
}

// --- Render & JoinMemo tests ---

func TestDeniedRegionNeverRenders(t *testing.T) {
	h := newTestHub(newMemStore())
	var runs atomic.Int32
	spec := countedRegion(h, &runs, "secret", testChannel(h, "open/{grp}", nil), testChannel(h, "shut/{grp}", denyAll))
	assertGated(t, "top", string(h.RenderRegion(asUser("u1"), spec, map[string]string{"grp": "a"})), &runs)
	noKeys := New(Env{Logger: h.env.Logger})
	spec2 := countedRegion(noKeys, &runs, "secret", testChannel(noKeys, "shut/{grp}", denyAll))
	assertGated(t, "noKeys", string(noKeys.RenderRegion(asUser("u1"), spec2, map[string]string{"grp": "a"})), &runs)
}

func TestDeniedNestedRegionNeverRenders(t *testing.T) {
	h := newTestHub(newMemStore())
	var runs atomic.Int32
	var inner string
	child := countedRegion(h, &runs, "secret", testChannel(h, "shut/{grp}", denyAll))
	parent := &RegionSpec{Name: uniq("parent"), Channels: []*ChannelSpec{testChannel(h, "open/{grp}", nil)}, Render: func(ctx context.Context, p map[string]string) (render.HTML, error) {
		inner = string(h.RenderRegion(ctx, child, p))
		return render.HTML("parent:" + inner), nil
	}}
	h.RegisterRegion(parent)
	out := string(h.RenderRegion(asUser("u1"), parent, map[string]string{"grp": "a"}))
	req(t, strings.Contains(out, "parent:") && strings.Contains(out, "data-cui-live="), "parent=%q", out)
	assertGated(t, "nested", inner, &runs)
}

func TestDeniedRegionPastTheDescriptorBoundNeverRenders(t *testing.T) {
	h := newTestHub(newMemStore())
	var runs atomic.Int32
	spec := countedRegion(h, &runs, "secret", testChannel(h, "shut/{grp}", denyAll))
	assertGated(t, "past bound", string(h.RenderRegion(asUser("u1"), spec, map[string]string{"grp": "a", "pad": strings.Repeat("a", 1600)})), &runs)
}

func TestRegionJoinRunsOncePerAddressPerRequest(t *testing.T) {
	h := newTestHub(newMemStore())
	var joins, runs atomic.Int32
	ch := testChannel(h, "grp/{grp}", func(context.Context, map[string]string) (string, error) { joins.Add(1); return "member", nil })
	child := countedRegion(h, &runs, "child", ch)
	parent := &RegionSpec{Name: uniq("parent"), Channels: []*ChannelSpec{ch}, Render: func(ctx context.Context, p map[string]string) (render.HTML, error) {
		return h.RenderRegion(ctx, child, p) + h.RenderRegion(ctx, child, p), nil
	}}
	h.RegisterRegion(parent)
	p := map[string]string{"grp": "a"}
	h.RenderRegion(asUser("u1"), parent, p)
	req(t, joins.Load() == 1 && runs.Load() == 2, "joins=%d runs=%d", joins.Load(), runs.Load())

	joins.Store(0)
	ctx := WithJoinMemo(asUser("u1"))
	h.RenderRegion(ctx, parent, p)
	h.RenderRegion(ctx, child, p)
	req(t, joins.Load() == 1, "sibling joins=%d", joins.Load())
	h.RenderRegion(inTenant(ctx, "t2"), child, p)
	req(t, joins.Load() == 2, "other tenant joins=%d", joins.Load())

	joins.Store(0)
	_, code := syncAs(t, h, asUser("u1"), syncRequest{Regions: []syncRegion{{I: 0, D: h.sign(asUser("u1"), descriptor{Name: parent.Name, Params: p})}}})
	req(t, code == http.StatusOK && joins.Load() == 1, "sync joins=%d", joins.Load())
}

func TestJoinMemoIsBounded(t *testing.T) {
	h := newTestHub(newMemStore())
	var joins atomic.Int32
	ch := testChannel(h, "grp/{grp}", func(context.Context, map[string]string) (string, error) { joins.Add(1); return "member", nil })
	ctx := WithJoinMemo(asUser("u1"))
	for i := range maxJoinMemo + 10 {
		s := fmt.Sprint(i)
		h.joinOnce(ctx, ch, map[string]string{"grp": s}, "grp/"+s)
	}
	req(t, len(ctx.Value(joinMemoKey{}).(*joinMemo).aud) == maxJoinMemo, "memo not bounded")
	joins.Store(0)
	h.joinOnce(ctx, ch, map[string]string{"grp": "0"}, "grp/0")
	last := fmt.Sprint(maxJoinMemo + 5)
	h.joinOnce(ctx, ch, map[string]string{"grp": last}, "grp/"+last)
	req(t, joins.Load() == 1, "joins=%d", joins.Load())
}

func TestSyncFailsWhenANestedJoinGivesNoAnswer(t *testing.T) {
	h := newTestHub(newMemStore())
	var down, parentGone atomic.Bool
	var runs atomic.Int32
	inner := testChannel(h, "inner/{grp}", func(context.Context, map[string]string) (string, error) {
		if down.Load() {
			return "", errors.New("database is down")
		}
		return Deny, nil
	})
	child := countedRegion(h, &runs, "child", inner)
	parent := &RegionSpec{Name: uniq("parent"), Channels: []*ChannelSpec{testChannel(h, "open/{grp}", nil)}, Render: func(ctx context.Context, p map[string]string) (render.HTML, error) {
		out := "parent:" + h.RenderRegion(ctx, child, p)
		if parentGone.Load() {
			return "", sql.ErrNoRows
		}
		return out, nil
	}}
	h.RegisterRegion(parent)
	r := syncRequest{Regions: []syncRegion{{I: 0, D: h.sign(asUser("u1"), descriptor{Name: parent.Name, Params: map[string]string{"grp": "a"}}), Tag: "old"}}}
	resp, code := syncAs(t, h, asUser("u1"), r)
	req(t, code == http.StatusOK && len(resp.Regions) == 1, "denied child failed")
	down.Store(true)
	_, code = syncAs(t, h, asUser("u1"), r)
	req(t, code == http.StatusInternalServerError && runs.Load() == 0, "unanswered child=%d", code)
	parentGone.Store(true)
	resp, code = syncAs(t, h, asUser("u1"), r)
	req(t, code == http.StatusOK && slices.Equal(resp.Gone, []int{0}), "parent gone=%d %+v", code, resp)
}

func TestJoinMemoKeepsNoUnansweredJoin(t *testing.T) {
	h := newTestHub(newMemStore())
	var joins atomic.Int32
	ch := testChannel(h, "grp/{grp}", func(_ context.Context, p map[string]string) (string, error) {
		n := joins.Add(1)
		if p["grp"] == "down" && n == 1 {
			return "", errors.New("database is down")
		}
		if p["grp"] == "shut" {
			return Deny, nil
		}
		return "member", nil
	})
	ctx := WithJoinMemo(asUser("u1"))
	_, ok1 := h.joinOnceAnswer(ctx, ch, map[string]string{"grp": "down"}, "grp/down")
	aud2, ok2 := h.joinOnceAnswer(ctx, ch, map[string]string{"grp": "down"}, "grp/down")
	h.joinOnceAnswer(ctx, ch, map[string]string{"grp": "shut"}, "grp/shut")
	aud3, ok3 := h.joinOnceAnswer(ctx, ch, map[string]string{"grp": "shut"}, "grp/shut")
	req(t, !ok1 && ok2 && aud2 == "member" && ok3 && aud3 == Deny && joins.Load() == 3, "memo wrong")
}

// --- Value shape & Feed tests ---

func TestValueShape(t *testing.T) {
	nested := func(n int) map[string]any {
		top := map[string]any{}
		cur := top
		for range n {
			next := map[string]any{}
			cur["a"] = next
			cur = next
		}
		return top
	}
	_ = must(encodeValue(nested(MaxValueDepth), MaxValue))(t)
	type typed struct {
		Proto int `json:"__proto__"`
	}
	for name, c := range map[string]struct {
		obj    map[string]any
		limit  int
		reason string
	}{
		"past limit": {map[string]any{"s": strings.Repeat("x", 64)}, 64, "bytes, past 64"},
		"too deep":   {nested(MaxValueDepth + 1), MaxValue, "nested deeper than 16"},
		"__proto__":  {map[string]any{"__proto__": 1}, MaxValue, `key "__proto__"`},
		"ctor":       {map[string]any{"a": map[string]any{"constructor": 1}}, MaxValue, `key "constructor"`},
		"proto arr":  {map[string]any{"a": []any{map[string]any{"prototype": 1}}}, MaxValue, `key "prototype"`},
		"typed":      {map[string]any{"a": typed{1}}, MaxValue, `key "__proto__"`},
	} {
		_, err := encodeValue(c.obj, c.limit)
		chk(t, errors.Is(err, errValueShape) && strings.Contains(err.Error(), c.reason), "%s: %v", name, err)
	}
	req(t, string(must(encodeValue(nil, 64))(t)) == "{}", "nil value")
}

func TestReadFeedRunsTheJoin(t *testing.T) {
	h, c := projectHub(t, func(ctx context.Context, _ map[string]string) (string, error) {
		if viewer(ctx) == "stranger" {
			return Deny, nil
		}
		return "member:" + viewer(ctx), nil
	})
	p := map[string]string{"id": "1"}
	seed := must(h.ReadFeed(asUser("u1"), c, p))(t)
	req(t, seed.Addr == "project/1" && seed.Obj == nil, "no-values=%+v", seed)
	h.SetValues(c, func(_ context.Context, _ map[string]string, aud string) (uint64, map[string]any, error) {
		switch aud {
		case "member:boom":
			panic("read bug")
		case "member:big":
			return 1, map[string]any{"s": strings.Repeat("x", MaxValue)}, nil
		}
		return 7, map[string]any{"aud": aud}, nil
	})
	seed = must(h.ReadFeed(asUser("u1"), c, p))(t)
	req(t, seed.Rev == 7 && string(seed.Obj) == `{"aud":"member:u1"}`, "seed=%+v", seed)
	_, err := h.ReadFeed(asUser("stranger"), c, p)
	req(t, IsGone(err), "stranger=%v", err)
	for _, uid := range []string{"boom", "big"} {
		_, err := h.ReadFeed(asUser(uid), c, p)
		chk(t, err != nil && !IsGone(err), "%s=%v", uid, err)
	}
}

func TestValueShapeErrorIsStable(t *testing.T) {
	obj := map[string]any{"prototype": 1, "constructor": 2, "__proto__": 3, "a": 4, "z": 5}
	_, first := encodeValue(obj, MaxValue)
	for range 50 {
		_, err := encodeValue(obj, MaxValue)
		req(t, err != nil && first != nil && err.Error() == first.Error(), "%v != %v", err, first)
	}
}

func TestReadFeedWithNilParams(t *testing.T) {
	h := newTestHub(newMemStore())
	c := testChannel(h, "lobby", func(_ context.Context, p map[string]string) (string, error) { p["seen"] = "1"; return "member", nil })
	req(t, must(h.ReadFeed(asUser("u1"), c, nil))(t).Addr == "lobby", "nil params failed")
}

func TestValueShapeParity(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		if os.Getenv("CI") != "" || os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatal("CI missing node")
		}
		t.Skip("requires node")
	}
	js := jsShapeCheck(t, string(must(os.ReadFile("../../../core-ui/live/livevalue.js"))(t)))
	wrap := func(n int, leaf string) string { return strings.Repeat(`{"a":`, n) + leaf + strings.Repeat("}", n) }
	list := func(n int, leaf string) string { return strings.Repeat("[", n) + leaf + strings.Repeat("]", n) }
	cases := []struct {
		json string
		ok   bool
	}{
		{`{}`, true}, {`{"a":1,"b":"x","c":null,"d":true}`, true},
		{wrap(MaxValueDepth, `1`), true}, {wrap(MaxValueDepth+1, `1`), false},
		{wrap(MaxValueDepth, `{}`), true}, {wrap(MaxValueDepth+1, `{}`), false},
		{wrap(MaxValueDepth-1, `[]`), true}, {wrap(MaxValueDepth, `[1]`), false},
		{`{"a":` + list(MaxValueDepth-1, `1`) + `}`, true}, {`{"a":` + list(MaxValueDepth, `1`) + `}`, false},
		{list(MaxValueDepth, `1`), true}, {list(MaxValueDepth+1, `1`), false},
		{`{"__proto__":1}`, false}, {`{"constructor":{}}`, false}, {`{"prototype":null}`, false},
		{`{"a":{"b":{"__proto__":{"x":1}}}}`, false}, {`{"a":[1,{"constructor":1}]}`, false},
		{`[{"prototype":1}]`, false}, {wrap(MaxValueDepth, `{"__proto__":1}`), false},
		{`{"a":"__proto__","b":["constructor","prototype"]}`, true},
		{`{"Constructor":1,"__proto":1,"proto":1,"prototype ":1}`, true},
		{`"text"`, true}, {`null`, true}, {`7`, true},
	}
	in := make([]string, len(cases))
	for i, c := range cases {
		in[i] = c.json
	}
	got := js(in)
	for i, c := range cases {
		var v any
		noErr(t, jsonexact.Unmarshal([]byte(c.json), &v))
		chk(t, (checkShape(v, 0) == nil) == c.ok && got[i] == c.ok, "%s: go=%v js=%v want=%v", c.json, checkShape(v, 0) == nil, got[i], c.ok)
	}
}

func jsShapeCheck(t *testing.T, src string) func([]string) []bool {
	t.Helper()
	var lines []string
	in := false
	for line := range strings.SplitSeq(src, "\n") {
		s := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(s, "const bad ="), strings.HasPrefix(s, "const safe ="):
			lines = append(lines, s)
		case strings.HasPrefix(s, "const shape ="):
			in = true
		}
		if in {
			lines = append(lines, s)
			in = s != "};"
		}
	}
	req(t, len(lines) >= 5 && strings.HasPrefix(lines[0], "const bad =") && strings.HasPrefix(lines[len(lines)-1], "const safe ="), "missing JS helpers")
	node, _ := exec.LookPath("node")
	return func(texts []string) []bool {
		arg, _ := json.Marshal(texts)
		script := strings.Join(lines, "\n") + "\nprocess.stdout.write(JSON.stringify(JSON.parse(process.argv[1]).map((s) => !!safe(JSON.parse(s)))));\n"
		out := must(exec.Command(node, "-e", script, string(arg)).Output())(t)
		var res []bool
		req(t, json.Unmarshal(out, &res) == nil && len(res) == len(texts), "node=%q", out)
		return res
	}
}
