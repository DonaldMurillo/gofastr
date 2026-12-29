package live_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/internal/livehub"
	"github.com/DonaldMurillo/gofastr/framework/live"
	"github.com/DonaldMurillo/gofastr/internal/liveseam"
)

type user string

func (u user) GetID() string { return string(u) }

func as(uid string) context.Context { return handler.SetUser(context.Background(), user(uid)) }

type mailbox struct {
	bumps  []liveseam.Bump
	checks [][]string
}

func (*mailbox) Join(map[string]uint64)                  {}
func (*mailbox) Clear([]string)                          {}
func (*mailbox) Reset()                                  {}
func (m *mailbox) Bump(b liveseam.Bump)                  { m.bumps = append(m.bumps, b) }
func (m *mailbox) Check(addrs []string, _ liveseam.Then) { m.checks = append(m.checks, addrs) }

func (m *mailbox) take() []liveseam.Bump {
	out := m.bumps
	m.bumps = nil
	return out
}

type rows map[string]map[string]any

func (r rows) List(crud.ListOptions) ([]map[string]any, error) { return nil, nil }
func (r rows) Get(id string, _ ...string) (map[string]any, error) {
	return r[id], nil
}

func newLive(t *testing.T, data rows) (*live.Live, *livehub.Hub) {
	t.Helper()
	h := livehub.New(livehub.Env{
		Keys:   [][]byte{[]byte("live-test-key-0123456789abcdef01")},
		Reader: func(context.Context, string) (livehub.Reader, error) { return data, nil },
		InTx:   func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) },
		Logger: slog.New(slog.DiscardHandler),
	})
	return live.NewFromHub(h), h
}

func byRole(ctx context.Context, _ live.Params) (live.Audience, error) {
	u, _ := handler.GetUser(ctx)
	switch u {
	case user("ada"):
		return "member", nil
	case user("root"):
		return "admin", nil
	}
	return live.Deny, nil
}

func admit(t *testing.T, h *livehub.Hub, uid, addr string) (*mailbox, string) {
	t.Helper()
	mb := &mailbox{}
	conn, ready := h.Admit(as(uid), url.Values{livehub.JoinParam: {livehub.EncodeJoin([]string{addr})}}, mb)
	t.Cleanup(conn.Close)
	return mb, ready
}

func panicText(fn func()) (msg string) {
	defer func() { msg = fmt.Sprint(recover()) }()
	fn()
	return ""
}

func wantPanic(t *testing.T, want string, fn func()) {
	t.Helper()
	if got := panicText(fn); !strings.Contains(got, want) {
		t.Errorf("panic = %q, want it to contain %q", got, want)
	}
}

func wantHas(t *testing.T, got any, subs ...string) {
	t.Helper()
	for _, sub := range subs {
		if !strings.Contains(fmt.Sprint(got), sub) {
			t.Errorf("%v\nlacks %q", got, sub)
		}
	}
}

var seq atomic.Int64

func slices(t *testing.T) *store.Store {
	t.Helper()
	return store.New(fmt.Sprintf("livetest%d", seq.Add(1)))
}

func TestChannelDeliversToAdmittedAudiences(t *testing.T) {
	l, h := newLive(t, nil)
	ch := l.Channel("room/{id}", byRole)
	wantPanic(t, "needs a join function", func() { l.Channel("other/{id}", nil) })
	member, _ := admit(t, h, "ada", "room/7")
	admin, _ := admit(t, h, "root", "room/7")
	stranger, ready := admit(t, h, "eve", "room/7")
	wantHas(t, ready, `"denied":["room/7"]`)

	ctx, p := context.Background(), live.Params{"id": "7"}
	counts := func() [3]int { return [3]int{len(member.take()), len(admin.take()), len(stranger.take())} }
	if err := ch.Notify(ctx, p); err != nil || counts() != [3]int{1, 1, 0} {
		t.Fatalf("Notify reached other streams than the two admitted ones: %v", err)
	}
	if err := ch.NotifyTo(ctx, p, "admin"); err != nil || counts() != [3]int{0, 1, 0} {
		t.Fatalf("NotifyTo(admin) did not reach the admin alone: %v", err)
	}
	if err := ch.NotifyTo(ctx, p, "admin", "member"); err != nil || counts() != [3]int{1, 1, 0} {
		t.Fatalf("NotifyTo(admin, member) did not reach both: %v", err)
	}
	if err := ch.NotifyTo(ctx, p, "admin", live.Deny); err == nil || counts() != [3]int{} {
		t.Fatalf("NotifyTo naming Deny: err = %v, want a refusal and no bump", err)
	}
	if err := ch.Send(ctx, p, 1, 2, map[string]any{"n": 1}); err == nil || !strings.Contains(err.Error(), "no Values") {
		t.Fatalf("Send on a channel without Values: err = %v", err)
	}

	if err := ch.Recheck(ctx, p); err != nil || !reflect.DeepEqual(member.checks, [][]string{{"room/7"}}) {
		t.Fatalf("Channel.Recheck: err %v, member checks %v, want one check of room/7", err, member.checks)
	}
	if err := l.Recheck(ctx, "root"); err != nil || len(admin.checks) != 2 || len(member.checks) != 1 {
		t.Fatalf("Live.Recheck(root): err %v, admin %d checks, member %d; want 2 and 1", err, len(admin.checks), len(member.checks))
	}
	if err := l.Recheck(ctx, ""); err == nil {
		t.Fatal("Live.Recheck with no user id returned nil")
	}
}

func TestSourcesBumpTheChannelTheirColumnsName(t *testing.T) {
	l, h := newLive(t, nil)
	ch := l.Channel("project/{pid}", byRole).From("issues", "pid").FromMap("projects", map[string]string{"id": "pid"})
	wantPanic(t, `no param "owner"`, func() { ch.From("issues", "owner") })
	l.RecheckOn("memberships", "user_id")
	mb, _ := admit(t, h, "ada", "project/7")
	ctx := context.Background()

	for _, w := range []struct {
		entity string
		values map[string]any
		want   int
	}{
		{"issues", map[string]any{"pid": "7"}, 1},
		{"issues", map[string]any{"pid": "8"}, 0},
		{"projects", map[string]any{"id": 7}, 1},
		{"comments", map[string]any{"pid": "7"}, 0},
	} {
		if err := l.Changed(ctx, w.entity, "1", w.values); err != nil || len(mb.take()) != w.want {
			t.Errorf("Changed(%s, %v): err %v, want %d bumps of project/7", w.entity, w.values, err, w.want)
		}
	}
	if err := l.Changed(ctx, "memberships", "1", map[string]any{"user_id": "ada"}); err != nil || len(mb.checks) != 1 {
		t.Fatalf("a write to a RecheckOn entity: err %v, %d checks of ada's stream, want 1", err, len(mb.checks))
	}

	if err := ch.Notify(ctx, live.Params{"pid": "7"}); err != nil {
		t.Fatal(err)
	}
	if b := mb.take(); len(b) != 1 || b[0].Check {
		t.Fatalf("bump before CheckEachChange = %+v, want one that asks for no check", b)
	}
	ch.CheckEachChange()
	_ = ch.Notify(ctx, live.Params{"pid": "7"})
	if b := mb.take(); len(b) != 1 || !b[0].Check {
		t.Fatalf("bump after CheckEachChange = %+v, want one that asks for a check", b)
	}
}

func TestFeedReadsTheValueAsItsViewer(t *testing.T) {
	l, _ := newLive(t, nil)
	var readAs live.Audience
	obj := map[string]any{"n": 12, "s": "twelve"}
	ch := l.Channel("count/{id}", byRole).Values(func(_ context.Context, p live.Params, a live.Audience) (uint64, map[string]any, error) {
		readAs = a
		return 3, obj, nil
	})
	plain := l.Channel("plain/{id}", byRole)
	wantPanic(t, "Values needs a read function", func() { plain.Values(nil) })
	p := live.Params{"id": "7"}
	st := slices(t)
	n, s, f := st.Int("n", 5), st.String("s", ""), store.JSON(st, "f", 1.5)

	ctx := store.WithValues(as("ada"))
	out, err := live.Feed(ctx, ch, p, "n", n)
	if err != nil || n.Value(ctx) != 12 || readAs != "member" {
		t.Fatalf("Feed n: %v, value %d, read as %q; want 12 read as member", err, n.Value(ctx), readAs)
	}
	wantHas(t, out, "<template", `data-cui-live-ch="count/7"`, n.Name(), `&quot;v&quot;:&quot;3&quot;`)
	wantPanic(t, "fed from two channel addresses", func() { _, _ = live.Feed(ctx, ch, live.Params{"id": "8"}, "n", n) })

	if out, err := live.Feed(ctx, ch, p, "s", n); err == nil || out != "" || n.Value(ctx) != 12 {
		t.Fatalf("Feed of a string into an int slice: %q, %v, value %d; want an error and 12 kept", out, err, n.Value(ctx))
	}
	if out, err := live.Feed(ctx, plain, p, "s", s); err == nil || out != "" || !strings.Contains(err.Error(), "has no Values") {
		t.Fatalf("Feed of a key from a channel without Values: %q, %v", out, err)
	}
	if out, err := live.Feed(store.WithValues(as("eve")), ch, p, "s", s); out != "" || !livehub.IsGone(err) {
		t.Fatalf("Feed as a denied viewer: %q, %v; want a gone error", out, err)
	}
	wantPanic(t, "must be int or float64", func() { _, _ = live.Feed(ctx, plain, p, "", s) })
	if out, err := live.Feed(ctx, plain, p, "", f); err != nil || !strings.Contains(string(out), "plain/7") || f.Value(ctx) != 0 {
		t.Fatalf("Feed of the bump counter into a float slice: %q, %v, value %v", out, err, f.Value(ctx))
	}
	obj = map[string]any{}
	fresh := store.WithValues(as("ada"))
	if _, err := live.Feed(fresh, ch, p, "s", s); err != nil {
		t.Fatalf("Feed of a key the value lacks: %v", err)
	}
	if out, err := live.Feed(fresh, plain, p, "", n); err != nil || !strings.Contains(string(out), n.Name()) {
		t.Fatalf("Feed of the bump counter into an int slice: %q, %v", out, err)
	}
}

func TestSendDeliversOnlyARaisedRevision(t *testing.T) {
	l, h := newLive(t, nil)
	ch := l.Channel("count/{id}", byRole).Values(func(context.Context, live.Params, live.Audience) (uint64, map[string]any, error) {
		return 3, map[string]any{"n": 12}, nil
	})
	p, ctx := live.Params{"id": "7"}, as("ada")
	mb, _ := admit(t, h, "ada", "count/7")
	if err := ch.Send(ctx, p, 3, 3, map[string]any{"n": 13}); err == nil || len(mb.bumps) != 0 {
		t.Fatalf("Send that does not raise the revision: err %v, %d bumps", err, len(mb.bumps))
	}
	if err := ch.Send(ctx, p, 3, 4, map[string]any{"n": 13}); err != nil {
		t.Fatal(err)
	}
	if b := mb.take(); len(b) != 1 || b[0].Prev != "3" || b[0].Rev != "4" || string(b[0].Patch) != `{"n":13}` {
		t.Fatalf("Send delivered %+v, want one bump from 3 to 4 carrying the patch", b)
	}
}

func TestRegionRendersForAdmittedViewersOnly(t *testing.T) {
	l, _ := newLive(t, nil)
	ch := l.Channel("room/{id}", byRole)
	region := l.Region("roombox", func(_ context.Context, p live.Params) (render.HTML, error) {
		return render.HTML("<b>room " + p["id"] + "</b>"), nil
	}, ch)
	p := live.Params{"id": "7"}
	out := region.Render(as("ada"), p)
	wantHas(t, out, "<b>room 7</b>", `data-cui-live="`, `data-cui-live-ch="room/7"`)
	if strings.Contains(string(out), "data-cui-live-rt") {
		t.Errorf("a region with no ForRecord carries a record tag: %s", out)
	}
	if got := region.Render(as("eve"), p); got != "<div></div>" {
		t.Errorf("render for a denied viewer = %q, want an empty div", got)
	}
	wantHas(t, region.ForRecord("rooms", "id").Render(as("ada"), p), "data-cui-live-rt=")

	other, _ := newLive(t, nil)
	foreign := other.Channel("room/{id}", byRole)
	for _, c := range []*live.Channel{foreign, nil} {
		wantPanic(t, "follows a channel another App registered", func() {
			l.Region("strays", func(context.Context, live.Params) (render.HTML, error) { return "", nil }, c)
		})
	}
}

func TestFieldRendersOptionsAndRunsItsMutation(t *testing.T) {
	row := map[string]any{"id": 9, "status": "open", "lock_version": 4}
	l, h := newLive(t, rows{"9": row})
	l.VersionColumn("issues", "lock_version")
	if got := l.Version("issues", row); got != "w4" {
		t.Fatalf("Version = %q, want w4 from the declared column", got)
	}
	show := func(_ context.Context, row map[string]any) render.HTML {
		return render.HTML(fmt.Sprintf("[%v]", row["status"]))
	}
	status := l.Field("issues", "status", show)
	wantHas(t, status.Render(as("ada"), row), "[open]", `data-cui-live-field="issues.status"`, `data-cui-live-id="9"`, `data-cui-live-version="w4"`)

	var got live.Change
	fail := error(nil)
	m := status.Mutation("setstatus", func(_ context.Context, c live.Change) error {
		got = c
		return fail
	})
	attrs := status.Option(as("ada"), row, m, "done")
	wantHas(t, attrs["formaction"], "/__gofastr/live/m/setstatus?", "field=status", "v=w4")
	if attrs["value"] != "done" || attrs["data-cui-live-html"] != "[done]" || attrs["data-cui-live-m"] != "setstatus" {
		t.Errorf("Option attrs = %v, want value done predicted as [done] through setstatus", attrs)
	}
	title := l.Field("issues", "title", show)
	wantPanic(t, "needs a mutation", func() { title.Option(as("ada"), row, nil, "x") })
	wantPanic(t, "writes issues.status, not issues.title", func() { title.Option(as("ada"), row, m, "x") })

	post := func() int {
		body := strings.NewReader(`{"e":"issues","id":"9","field":"status","value":"done","v":"w4"}`)
		r := httptest.NewRequest(http.MethodPost, "/__gofastr/live/m/setstatus", body).WithContext(as("ada"))
		r.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeMutation(rec, r, "setstatus")
		return rec.Code
	}
	want := live.Change{Entity: "issues", ID: "9", Field: "status", Value: "done", Version: "w4"}
	if code := post(); code != http.StatusOK || got != want {
		t.Fatalf("mutation post = %d with %+v, want 200 with %+v", code, got, want)
	}
	fail = fmt.Errorf("stale: %w", live.ErrConflict)
	if code := post(); code != http.StatusConflict {
		t.Fatalf("mutation returning ErrConflict answered %d, want 409", code)
	}
	if !errors.Is(live.ErrNoCommitQueue, livehub.ErrNoCommitQueue) {
		t.Fatal("ErrNoCommitQueue is not the hub's sentinel")
	}
}
