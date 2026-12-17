package load

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/fixture"
	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/sut"
	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/wire"
)

// smokeDeliveries are the delivery paths every smoke test runs against.
var smokeDeliveries = []string{"baseline", "native", "native-screen"}

// TestSmoke boots the SUT in process and drives three clients through the
// paths every scenario relies on: a write reaches a reader of the project,
// never a user outside it, and nothing reaches a reader once its
// membership is revoked. The timed runs live in cmd/reactive-load.
func TestSmoke(t *testing.T) {
	for _, d := range smokeDeliveries {
		t.Run(d, func(t *testing.T) { smoke(t, d) })
	}
}

func smoke(t *testing.T, delivery string) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	root := startSmokeSUT(t, ctx, delivery)
	smokeLoginRefused(t, root)
	writer, viewer, outsider := smokeUsers(t)
	w, v, o := openSmoke(t, ctx, root, writer), openSmoke(t, ctx, root, viewer), openSmoke(t, ctx, root, outsider)
	if v.state != wire.ScreenOK || rowCount(v) == 0 {
		t.Fatalf("viewer %d screen: state %q, %d rows", viewer, v.state, rowCount(v))
	}
	// The outsider also opens the writer's project screen by URL.
	peek := openSmokeOn(t, ctx, root, outsider, fixture.ViewProject(writer))
	if n := rowCount(peek); n != 0 {
		t.Fatalf("outsider %d opened project %d and sees %d rows", outsider, peek.project, n)
	}

	issue := fixture.WriterIssue(writer)
	version := w.rows[issue].Version
	if code := smokeWrite(t, ctx, o, issue, version); code == http.StatusOK {
		t.Fatalf("outsider %d wrote issue %d in a project it cannot see", outsider, issue)
	}
	if code := smokeWrite(t, ctx, w, issue, version); code != http.StatusOK {
		t.Fatalf("write issue %d: status %d", issue, code)
	}
	waitFor(t, "viewer sees the write", func() bool { return shownVersion(v, issue) == version+1 })
	time.Sleep(200 * time.Millisecond) // a misrouted push would arrive by now
	for _, c := range []*client{o, peek} {
		if received(c, issue, version+1) || c == peek && rowCount(c) != 0 {
			t.Errorf("outsider %d on %s received issue %d", outsider, c.screen, issue)
		}
	}

	team := fixture.ProjectTeam(fixture.ViewProject(writer))
	row := rowRegion(v, issue)
	smokeRevoked(t, ctx, root, w, v, team, issue, version+1)
	if row != nil {
		smokeStaleRow(t, ctx, v, row, issue)
	}
	if delivery != "baseline" {
		smokeRegranted(t, root, v, team, issue, version+2)
	}
}

// smokeLoginRefused checks that the bench sign-in refuses user 0.
func smokeLoginRefused(t *testing.T, root string) {
	t.Helper()
	res, err := http.Post(root+"/__bench/login?user=0", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("login as user 0: status %d, want 400", res.StatusCode)
	}
}

// smokeRevoked takes v's membership away, checks its screen empties, and
// writes issue again at version: v must not receive that write.
func smokeRevoked(t *testing.T, ctx context.Context, root string, w, v *client, team, issue, version int) {
	t.Helper()
	setMember(t, root, v.user, team, false)
	waitFor(t, "viewer sees the revocation", func() bool {
		v.mu.Lock()
		defer v.mu.Unlock()
		return v.state == wire.ScreenRevoked && len(v.rows) == 0
	})
	if code := smokeWrite(t, ctx, w, issue, version); code != http.StatusOK {
		t.Fatalf("second write: status %d", code)
	}
	time.Sleep(200 * time.Millisecond) // the handler queued its pushes before it answered
	if received(v, issue, version+1) {
		t.Errorf("viewer %d received issue %d after its membership was revoked", v.user, issue)
	}
}

// smokeRegranted gives v its membership back. The live region stayed
// subscribed while it showed no rows, so the grant brings the rows back,
// the write made while revoked included, with no page read.
func smokeRegranted(t *testing.T, root string, v *client, team, issue, version int) {
	t.Helper()
	setMember(t, root, v.user, team, true)
	waitFor(t, "viewer sees its rows again after the grant", func() bool {
		v.mu.Lock()
		defer v.mu.Unlock()
		return v.state == wire.ScreenOK && v.rows[issue].Version == version
	})
	v.mu.Lock()
	syncs := len(v.live.syncs)
	v.mu.Unlock()
	if syncs == 0 {
		t.Errorf("viewer %d showed the rows without a live sync", v.user)
	}
}

func rowCount(c *client) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.rows)
}

func shownVersion(c *client, issue int) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.rows[issue].Version
}

func setMember(t *testing.T, root string, user, team int, member bool) {
	t.Helper()
	body := `{"user":` + strconv.Itoa(user) + `,"team":` + strconv.Itoa(team) + `,"member":` + strconv.FormatBool(member) + `}`
	res, err := http.Post(root+"/__bench/membership", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		t.Fatalf("membership of user %d in team %d to %v: status %d", user, team, member, res.StatusCode)
	}
}

// TestSmokeDocuments checks the document paths: a save notifies the
// document's other reader, who reads the new revision; a caret reaches
// that reader and a user outside the team cannot post one; the stats
// endpoint counts the pushes. Carets ride island pushes on every path.
func TestSmokeDocuments(t *testing.T) {
	for _, d := range smokeDeliveries {
		t.Run(d, func(t *testing.T) { smokeDocuments(t, d) })
	}
}

func smokeDocuments(t *testing.T, delivery string) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	root := startSmokeSUT(t, ctx, delivery)
	editor, reader, outsider := smokeUsers(t)
	a, b := openSmokeKind(t, ctx, root, editor, "doc"), openSmokeKind(t, ctx, root, reader, "doc")
	o := openSmokeKind(t, ctx, root, outsider, "doc")
	doc := a.doc

	code, body, err := a.call(ctx, "POST", "/api/documents/"+strconv.Itoa(doc), map[string]any{"body": fixture.DocBody(doc, 2), "revision": 1})
	if err != nil || code != http.StatusOK {
		t.Fatalf("save document %d: status %d, %v: %s", doc, code, err, body)
	}
	waitFor(t, "reader gets the save notice", func() bool { return receivedOn(b, wire.DocIsland, doc, 2) })
	if rev, err := b.readDoc(ctx); err != nil || rev != 2 {
		t.Fatalf("reader reads revision %d, %v; want 2", rev, err)
	}

	code, _, err = a.call(ctx, "POST", "/api/cursor", map[string]int{"doc": doc, "pos": 5, "seq": 1})
	if err != nil || code != http.StatusNoContent {
		t.Fatalf("cursor: status %d, %v", code, err)
	}
	waitFor(t, "reader sees the caret", func() bool { return receivedOn(b, wire.CursorIsland, editor, 1) })
	code, _, err = o.call(ctx, "POST", "/api/cursor", map[string]int{"doc": doc, "pos": 1, "seq": 1})
	if err != nil || code != http.StatusNotFound {
		t.Fatalf("outsider cursor on document %d: status %d, %v; want 404", doc, code, err)
	}

	code, body, err = a.call(ctx, "GET", "/__bench/stats", nil)
	var st wire.Stats
	if err != nil || code != http.StatusOK || json.Unmarshal(body, &st) != nil {
		t.Fatalf("stats: status %d, %v", code, err)
	}
	switch {
	case delivery != "baseline" && (st.Push.Pushes < 1 || st.HTTP.LiveSyncs < 1):
		t.Errorf("stats count %d pushes and %d live syncs, want the caret and the notice's sync", st.Push.Pushes, st.HTTP.LiveSyncs)
	case delivery == "baseline" && st.Push.Pushes < 2:
		t.Errorf("stats count %d pushes, want at least the notice and the caret", st.Push.Pushes)
	}
}

func startSmokeSUT(t *testing.T, ctx context.Context, delivery string) string {
	t.Helper()
	dsn := "file:" + filepath.ToSlash(filepath.Join(t.TempDir(), "smoke.db")) + "?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	s, err := sut.New(ctx, sut.Config{DSN: dsn, MaxOpenConns: 4, Delivery: delivery})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = s.Serve(ln) }()
	t.Cleanup(func() {
		sctx, scancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer scancel()
		_ = s.App.Shutdown(sctx)
		_ = s.DB.Close()
	})
	return "http://" + ln.Addr().String()
}

// smokeUsers picks a writer, another reader of the writer's project, and
// a user in neither of the project's teams.
func smokeUsers(t *testing.T) (writer, viewer, outsider int) {
	t.Helper()
	writer = 2
	project := fixture.ViewProject(writer)
	team := fixture.ProjectTeam(project)
	for _, u := range fixture.Viewers(project) {
		if u != writer {
			viewer = u
			break
		}
	}
	for u := 1; u <= fixture.Users; u++ {
		if fixture.PrimaryTeam(u) != team && fixture.SecondaryTeam(u) != team && !slices.Contains(fixture.Viewers(project), u) {
			return writer, viewer, u
		}
	}
	t.Fatal("fixture has no user outside the writer's team")
	return 0, 0, 0
}

func openSmoke(t *testing.T, ctx context.Context, root string, user int) *client {
	t.Helper()
	return openSmokeKind(t, ctx, root, user, "list")
}

// openSmokeOn opens project's screen as user, whatever project user's own
// screen shows.
func openSmokeOn(t *testing.T, ctx context.Context, root string, user, project int) *client {
	t.Helper()
	return openClient(t, ctx, root, user, "list", project)
}

func openSmokeKind(t *testing.T, ctx context.Context, root string, user int, kind string) *client {
	t.Helper()
	return openClient(t, ctx, root, user, kind, 0)
}

func openClient(t *testing.T, ctx context.Context, root string, user int, kind string, project int) *client {
	t.Helper()
	c, err := newClient(root, http.DefaultTransport, user, kind)
	if err != nil {
		t.Fatal(err)
	}
	switch {
	case project > 0 && kind == "issue":
		c.project, c.issue = project, fixture.ContendedIssue(project)
		c.screen = "/i/" + strconv.Itoa(c.issue)
	case project > 0:
		c.project, c.screen = project, "/p/"+strconv.Itoa(project)
	}
	if err := c.login(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.loadPage(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.connect(ctx, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.disconnect)
	return c
}

func smokeWrite(t *testing.T, ctx context.Context, c *client, issue, version int) int {
	t.Helper()
	field, value := fixture.WriteAction(version)
	code, _, err := c.call(ctx, "POST", "/api/issues/"+strconv.Itoa(issue), map[string]any{"field": field, "value": value, "version": version})
	if err != nil {
		t.Fatal(err)
	}
	return code
}

// received reports whether c got the row written as issue's version v.
func received(c *client, issue, v int) bool { return receivedOn(c, wire.IssueIsland, issue, v) }

// receivedOn reports whether c got a fragment on an island with this
// prefix caused by (id, v).
func receivedOn(c *client, prefix string, id, v int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.ContainsFunc(c.receipts, func(r receipt) bool {
		return strings.HasPrefix(r.island, prefix) && r.causeID == id && r.causeV == v
	})
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// rowRegion is the row region showing issue on c's screen, nil on a path
// without row regions.
func rowRegion(c *client, issue int) *liveRegion {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, r := range c.live.regions {
		if r.child && r.issue == issue {
			cp := *r
			return &cp
		}
	}
	return nil
}

// smokeStaleRow syncs a row region the screen dropped at the revocation,
// as a client that kept it would: the server must answer it with no row.
func smokeStaleRow(t *testing.T, ctx context.Context, v *client, r *liveRegion, issue int) {
	t.Helper()
	v.mu.Lock()
	conn := v.live.conn
	num := v.live.seq + 1000
	v.live.gen++ // take the page's next sync number, so its own syncs stay ordered after this one
	g := v.live.gen
	v.mu.Unlock()
	body := syncBody{C: conn, G: g, Subs: []syncSub{{I: num, D: r.desc}}}
	status, ans, err := v.postSync(ctx, body, conn, "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("stale row sync: status %d, %v", status, err)
	}
	if rows := wire.Elements(ans.Subs[strconv.Itoa(num)].HTML, "issue"); len(rows) > 0 {
		t.Errorf("viewer %d re-read issue %d through a kept row region after the revocation: %v", v.user, issue, rows)
	}
}
