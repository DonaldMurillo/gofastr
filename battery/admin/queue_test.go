package admin

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/queue"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/internal/browserpath"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

type fakeQueue struct {
	jobs         []queue.Job
	stats        queue.JobStats
	listErr      error
	statsErr     error
	replayErr    error
	held         map[string]bool
	statuses     []string
	replayed     []string
	ignoreOffset bool
}

func (q *fakeQueue) ListJobs(_ context.Context, status string, limit, offset int) ([]queue.Job, error) {
	q.statuses = append(q.statuses, status)
	if q.listErr != nil {
		return nil, q.listErr
	}
	if q.ignoreOffset {
		offset = 0
	}
	from := min(offset, len(q.jobs))
	return q.jobs[from:min(from+limit, len(q.jobs))], nil
}

func (q *fakeQueue) Stats(context.Context) (queue.JobStats, error) { return q.stats, q.statsErr }

func (q *fakeQueue) Replay(_ context.Context, id string) error {
	if q.replayErr != nil {
		return q.replayErr
	}
	if q.held[id] {
		return fmt.Errorf("%w: replay %s", queue.ErrDuplicateJob, id)
	}
	q.replayed = append(q.replayed, id)
	return nil
}

type browseOnly struct{ q *fakeQueue }

func (b browseOnly) ListJobs(ctx context.Context, s string, n, off int) ([]queue.Job, error) {
	return b.q.ListJobs(ctx, s, n, off)
}
func (b browseOnly) Stats(ctx context.Context) (queue.JobStats, error) { return b.q.Stats(ctx) }

func failedJobs(ids ...string) []queue.Job {
	out := make([]queue.Job, len(ids))
	for i, id := range ids {
		out[i] = queue.Job{ID: id, Type: "send.email", MaxAttempts: 3, Attempts: 3, CreatedAt: time.Now(), Status: "failed"}
	}
	return out
}

func queueEnv(t *testing.T, q queue.Browsable) *env { return setup(t, nil, Config{Queue: q}, nil) }

func TestQueuePageListsJobsWithCounts(t *testing.T) {
	q := newDBQueue(t, newDB(t))
	for range 3 {
		mustNoErr(t, q.Enqueue(context.Background(), queue.Job{Type: "send.email", ScheduledAt: time.Now()}))
	}
	mustContain(t, get(queueEnv(t, q).as(theAdmin), "/admin/queue").Body.String(), "send.email", `Pending<span class="fui-seglinks__count">3</span>`)
}

func TestQueueStatusIsOneOfTheKnownSet(t *testing.T) {
	q := &fakeQueue{}
	h := queueEnv(t, q).as(theAdmin)
	get(h, "/admin/queue?status=failed")
	get(h, "/admin/queue?status="+url.QueryEscape("x' OR 1=1"))
	if !slices.Equal(q.statuses, []string{"failed", ""}) {
		t.Fatalf("ListJobs saw %q", q.statuses)
	}
}

func TestQueueLoadFailureHidesDriverText(t *testing.T) {
	h := queueEnv(t, &fakeQueue{listErr: errors.New("dial tcp db.internal:5432: secret-dsn")}).as(theAdmin)
	for _, p := range []string{"/admin/queue", "/admin"} {
		body := get(h, p).Body.String()
		mustNotContain(t, body, "secret-dsn", "db.internal")
		mustContain(t, body, "Could not load jobs")
	}
}

func TestDashboardFailedJobsLoadFailureIsTitledCard(t *testing.T) {
	dash := get(setup(t, nil, Config{Queue: &fakeQueue{listErr: errors.New("dial tcp db.internal:5432")}}, nil).as(theAdmin), "/admin").Body.String()
	mustContain(t, dash, "Could not load jobs", ">Failed jobs</h2>")
}

func TestQueueStatsErrorDropsCounts(t *testing.T) {
	q := &fakeQueue{stats: queue.JobStats{"pending": 7, "failed": 4}, statsErr: errors.New("rows error mid-scan")}
	h := queueEnv(t, q).as(theAdmin)
	mustNotContain(t, get(h, "/admin/queue").Body.String(), `class="fui-seglinks__count"`)
	q.jobs = failedJobs("j1")
	mustNotContain(t, get(h, "/admin").Body.String(), ">4<")
}

func TestQueueReplayOffersOnFailedRows(t *testing.T) {
	jobs := append(failedJobs("j1", "j2"), queue.Job{ID: "p1", Type: "send.email", Status: "pending", CreatedAt: time.Now()})
	q := &fakeQueue{jobs: jobs, stats: queue.JobStats{"failed": 2, "pending": 1}}
	h := queueEnv(t, q).as(theAdmin)
	for _, page := range []string{"/admin/queue?status=failed", "/admin/queue"} {
		body := get(h, page).Body.String()
		mustContain(t, body, `action="/admin/queue/_replay/j1"`, `action="/admin/queue/_replay_all"`, "Replay 2 failed")
		mustNotContain(t, body, "/_replay/p1")
	}
	q.stats, q.jobs = queue.JobStats{"pending": 1}, jobs[2:]
	mustNotContain(t, get(h, "/admin/queue").Body.String(), "/_replay")
	y := queueEnv(t, browseOnly{&fakeQueue{jobs: failedJobs("j1"), stats: queue.JobStats{"failed": 1}}})
	mustNotContain(t, get(y.as(theAdmin), "/admin/queue?status=failed").Body.String(), "/_replay")
}

func TestQueueReplayOffersBoundedBatch(t *testing.T) {
	h := queueEnv(t, &fakeQueue{stats: queue.JobStats{"failed": maxReplayAll + 3}}).as(theAdmin)
	for _, path := range []string{"/admin/queue", "/admin/queue?status=failed"} {
		mustContain(t, get(h, path).Body.String(), ">Replay 10,000 failed</button>", "Replay 10,000 failed jobs? More failed jobs will remain.")
	}
}

func TestQueueColumnsAndFilters(t *testing.T) {
	q := &fakeQueue{
		jobs:  []queue.Job{{ID: "j1", Type: "webhook.deliver", Status: "failed", Attempts: 5, MaxAttempts: 5, UpdatedAt: time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC), LastError: "webhook: 502 from https://hooks.example.com"}},
		stats: queue.JobStats{"pending": 1, "claimed": 2, "failed": 1, "done": 9},
	}
	h := queueEnv(t, q).as(theAdmin)
	mustContain(t, get(h, "/admin/queue").Body.String(),
		`Pending<span class="fui-seglinks__count">1</span>`, `Running<span class="fui-seglinks__count">2</span>`,
		`Failed<span class="fui-seglinks__count">1</span>`, `Done<span class="fui-seglinks__count">9</span>`,
		`All<span class="fui-seglinks__count">13</span>`, `href="/admin/queue?status=claimed"`,
		">Status<", ">Updated<", ">Last error<", "webhook: 502 from https://hooks.example.com", `datetime="2026-10-09T12:00:00Z"`, ">Failed<")
	get(h, "/admin/queue?status=done")
	get(h, "/admin/queue?status=claimed")
	if got := q.statuses[len(q.statuses)-2:]; !slices.Equal(got, []string{"done", "claimed"}) {
		t.Errorf("ListJobs saw %q", got)
	}
}

func TestQueueReplayAuditsTheActor(t *testing.T) {
	q := &fakeQueue{jobs: failedJobs("job-911")}
	x := queueEnv(t, q)
	if resultOf(t, post(x.as(theAdmin), "/admin/queue/_replay/job-911", nil)) != "replayed" || !slices.Equal(q.replayed, []string{"job-911"}) {
		t.Fatalf("replay failed: %v", q.replayed)
	}
	var actor, record string
	mustNoErr(t, x.db.QueryRow(`SELECT actor_id, record_id FROM audit_log WHERE entity = 'queue' AND op = 'replay'`).Scan(&actor, &record))
	if actor != theAdmin.id || record != "job-911" {
		t.Fatalf("audit row = %s/%s", actor, record)
	}
}

func TestQueueReplayRPCAnswersAToast(t *testing.T) {
	q := &fakeQueue{jobs: failedJobs("j1")}
	h := queueEnv(t, q).as(theAdmin)
	rr := rpc(h, "/admin/queue/_replay/j1", map[string]any{})
	if rr.Code != http.StatusNoContent || !strings.Contains(rr.Header().Get("X-Gofastr-Toast"), `"success"`) {
		t.Fatalf("RPC replay = %d %q", rr.Code, rr.Header().Get("X-Gofastr-Toast"))
	}
	q.replayErr = errors.New("db down: secret")
	body := mustStatus(t, rpc(h, "/admin/queue/_replay/j1", map[string]any{}), http.StatusInternalServerError)
	mustNotContain(t, body, "secret")
	mustContain(t, body, `"error"`)
}

func TestQueueReplayAllAuditsEachJob(t *testing.T) {
	q := &fakeQueue{jobs: failedJobs("j1", "j2", "j3")}
	x := queueEnv(t, q)
	if resultOf(t, post(x.as(theAdmin), "/admin/queue/_replay_all", nil)) != "replayed-all" || !slices.Equal(q.replayed, []string{"j1", "j2", "j3"}) || q.statuses[len(q.statuses)-1] != "failed" || len(x.auditOps("queue")) != 3 {
		t.Fatalf("replay_all mismatch: replayed=%v statuses=%v ops=%v", q.replayed, q.statuses, x.auditOps("queue"))
	}
}

func TestReplayAllSkipsHeldKey(t *testing.T) {
	q := &fakeQueue{jobs: failedJobs("j1", "j2", "j3"), held: map[string]bool{"j2": true}}
	x := queueEnv(t, q)
	if resultOf(t, post(x.as(theAdmin), "/admin/queue/_replay_all", nil)) != "replayed-some" || !slices.Equal(q.replayed, []string{"j1", "j3"}) || len(x.auditOps("queue")) != 2 {
		t.Fatalf("replay_all held mismatch: replayed=%v ops=%v", q.replayed, x.auditOps("queue"))
	}
}

func TestReplayHeldKeyIsConflict(t *testing.T) {
	q := &fakeQueue{jobs: failedJobs("j1"), held: map[string]bool{"j1": true}}
	x := queueEnv(t, q)
	if resultOf(t, post(x.as(theAdmin), "/admin/queue/_replay/j1", nil)) != "replay-duplicate" {
		t.Fatal("expected replay-duplicate")
	}
	mustStatus(t, rpc(x.as(theAdmin), "/admin/queue/_replay/j1", map[string]any{}), http.StatusConflict)
	if len(x.auditOps("queue")) != 0 {
		t.Fatalf("refused replay audited %v", x.auditOps("queue"))
	}
}

func TestReplayNoLongerFailedIsTranslated(t *testing.T) {
	const spanish = "Ese trabajo ya no está en estado fallido. No se puso nada en cola."
	cat := i18n.NewMapCatalog()
	cat.Set("es", "ui.admin.replayNothing", i18n.Message{Text: spanish})
	q := struct {
		*fakeQueue
		queue.ReplayReporter
	}{&fakeQueue{}, reporterFunc(func(context.Context, string) (bool, error) { return false, nil })}
	h := inSpanish(queueEnv(t, q).as(theAdmin), cat)
	mustContain(t, mustStatus(t, rpc(h, "/admin/queue/_replay/j1", map[string]any{}), http.StatusConflict), spanish)
	rr := post(h, "/admin/queue/_replay/j1", nil)
	if resultOf(t, rr) != "replay-nothing" {
		t.Fatal("expected replay-nothing")
	}
	mustContain(t, get(h, rr.Header().Get("Location")).Body.String(), spanish)
}

func TestQueueReplayWithoutReplayable(t *testing.T) {
	x := queueEnv(t, browseOnly{&fakeQueue{}})
	if resultOf(t, post(x.as(theAdmin), "/admin/queue/_replay/j1", nil)) != "replay-unsupported" || len(x.auditOps("queue")) != 0 {
		t.Fatal("unexpected replay-unsupported behavior")
	}
}

func TestQueueUnwiredHasNoPage(t *testing.T) {
	h := setup(t, nil, Config{}, nil).as(theAdmin)
	mustStatus(t, get(h, "/admin/queue"), http.StatusNotFound)
	if rr := post(h, "/admin/queue/_replay/j1", nil); rr.Code != http.StatusNotFound && rr.Code != http.StatusMethodNotAllowed {
		t.Errorf("unwired replay = %d", rr.Code)
	}
	mustNotContain(t, get(h, "/admin").Body.String(), `href="/admin/queue"`)
}

func TestDashboardFailedJobsFigure(t *testing.T) {
	x := setup(t, nil, Config{Queue: &fakeQueue{jobs: failedJobs("j1", "j2"), stats: queue.JobStats{"failed": 2}}}, nil)
	dash := get(x.as(theAdmin), "/admin").Body.String()
	mustContain(t, dash, "Failed jobs", `href="/admin/queue?status=failed"`, "Needs a replay", "fui-stat-card__trend--down", `data-cui-poll-src="/admin/_metric/jobs"`)
	mustContain(t, dash[strings.Index(dash, "Needs attention"):], "/admin/queue/_replay/j1")
	mustNotContain(t, dash, ">Failed jobs</h2>")
	mustContain(t, get(x.as(theAdmin), "/admin/_metric/jobs").Body.String(), ">2<")
	mustStatus(t, get(x.as(aReader), "/admin/_metric/jobs"), http.StatusForbidden)
}

func TestQueueReplayRefusesUnstorableID(t *testing.T) {
	q := &fakeQueue{}
	x := queueEnv(t, q)
	for _, id := range []string{"a%FFb", "a%00b"} {
		if resultOf(t, post(x.as(theAdmin), "/admin/queue/_replay/"+id, nil)) != "bad-input" {
			t.Errorf("replay %s not bad-input", id)
		}
	}
	if len(q.replayed) != 0 || len(x.auditOps("queue")) != 0 {
		t.Fatalf("unstorable id reached queue/audit")
	}
}

type llenRedis struct{ *listRedis }

func (m llenRedis) LLen(_ context.Context, key string) (int64, error) {
	return int64(len(m.lists[key])), nil
}

func TestRedisQueueJobsPageCountsOnlyWithLLEN(t *testing.T) {
	for _, llen := range []bool{true, false} {
		t.Run(fmt.Sprintf("llen=%v", llen), func(t *testing.T) {
			ctx := context.Background()
			bare := &listRedis{lists: map[string][]string{}, hashes: map[string]map[string]string{}}
			var client queue.RedisClient = bare
			if llen {
				client = llenRedis{bare}
			}
			q := queue.NewRedisQueue(client, "jobs")
			t.Cleanup(func() { _ = q.Close() })
			for _, id := range []string{"j1", "j2"} {
				mustNoErr(t, q.Enqueue(ctx, queue.Job{ID: id, Type: "send.email", MaxAttempts: 1}))
				job, err := q.Dequeue(ctx)
				mustNoErr(t, err)
				mustNoErr(t, q.Nack(ctx, job))
			}
			body := get(queueEnv(t, q).as(theAdmin), "/admin/queue").Body.String()
			mustContain(t, body, `<tr id="j1"`, `<tr id="j2"`)
			if strings.Contains(body, `class="fui-seglinks__count"`) != llen || strings.Contains(body, "Replay 2 failed") != llen {
				t.Errorf("llen=%v count/replay mismatch", llen)
			}
		})
	}
}

var jobRowIDRe = regexp.MustCompile(`<tr id="(q[0-9])"`)

func jobIDsShown(body string) []string {
	var out []string
	for _, m := range jobRowIDRe.FindAllStringSubmatch(body, -1) {
		out = append(out, m[1])
	}
	return out
}

func TestQueuePagesOlderJobs(t *testing.T) {
	q := newDBQueue(t, newDB(t))
	now := time.Now().UTC()
	for i, id := range []string{"q1", "q2", "q3", "q4", "q5"} {
		mustNoErr(t, q.Enqueue(context.Background(), queue.Job{ID: id, Type: "send.email", CreatedAt: now.Add(time.Duration(i) * time.Second), ScheduledAt: now.Add(time.Hour)}))
	}
	h := setup(t, nil, Config{Queue: q, QueueListLimit: 2}, nil).as(theAdmin)
	for _, c := range []struct {
		query string
		want  []string
	}{
		{"status=pending", []string{"q5", "q4"}}, {"status=pending&p=2", []string{"q3", "q2"}},
		{"status=pending&p=3", []string{"q1"}}, {"status=pending&p=99", []string{"q1"}}, {"status=claimed&p=2", nil},
	} {
		if got := jobIDsShown(get(h, "/admin/queue?"+c.query).Body.String()); !slices.Equal(got, c.want) {
			t.Errorf("%s shows %v, want %v", c.query, got, c.want)
		}
	}
	next := regexp.MustCompile(`<a[^>]*href="([^"]*)"[^>]*>3</a>`).FindStringSubmatch(get(h, "/admin/queue?status=pending").Body.String())
	if next == nil {
		t.Fatal("missing page 3 link")
	}
	mustContain(t, html.UnescapeString(next[1]), "status=pending", "p=3")
}

func TestQueueKeepsPageWhenCountFails(t *testing.T) {
	q := &fakeQueue{jobs: []queue.Job{{ID: "q3", Status: "pending"}, {ID: "q2", Status: "pending"}, {ID: "q1", Status: "pending"}}, stats: queue.JobStats{"pending": 10}, statsErr: errors.New("counts unavailable")}
	body := get(setup(t, nil, Config{Queue: q, QueueListLimit: 2}, nil).as(theAdmin), "/admin/queue?status=pending&p=2").Body.String()
	if got := jobIDsShown(body); !slices.Equal(got, []string{"q1"}) {
		t.Errorf("page 2 shows %v", got)
	}
	mustContain(t, body, "Job counts and page navigation are unavailable.")
	mustNotContain(t, body, `class="fui-seglinks__count"`, `class="fui-pagination`)
}

func TestQueueReplayAllPassesOnePage(t *testing.T) {
	ids := []string{"j0", "j1", "j2", "j3", "j4"}
	q := &fakeQueue{jobs: failedJobs(ids...)}
	if resultOf(t, post(setup(t, nil, Config{Queue: q, QueueListLimit: 2}, nil).as(theAdmin), "/admin/queue/_replay_all", nil)) != "replayed-all" || !slices.Equal(q.replayed, ids) {
		t.Fatalf("replayed %v, want %v", q.replayed, ids)
	}
}

func TestQueueReplayAllStopsOnARepeat(t *testing.T) {
	q := &fakeQueue{jobs: failedJobs("j1", "j2"), ignoreOffset: true}
	if resultOf(t, post(setup(t, nil, Config{Queue: q, QueueListLimit: 2}, nil).as(theAdmin), "/admin/queue/_replay_all", nil)) != "replayed-all" || !slices.Equal(q.replayed, []string{"j1", "j2"}) {
		t.Fatalf("replayed %v", q.replayed)
	}
}

func TestQueueReplayAllIsBounded(t *testing.T) {
	ids := make([]string, maxReplayAll+3)
	for i := range ids {
		ids[i] = fmt.Sprintf("j%d", i)
	}
	q := &fakeQueue{jobs: failedJobs(ids...)}
	if resultOf(t, post(setup(t, nil, Config{Queue: q, QueueListLimit: 7}, nil).as(theAdmin), "/admin/queue/_replay_all", nil)) != "replayed-all" || len(q.replayed) != maxReplayAll {
		t.Fatalf("replayed %d, want %d", len(q.replayed), maxReplayAll)
	}
}

func TestQueueHugePageWithoutCountsShowsNoJobs(t *testing.T) {
	q := &fakeQueue{jobs: []queue.Job{{ID: "q2", Status: "pending"}, {ID: "q1", Status: "pending"}}, statsErr: errors.New("counts unavailable")}
	body := mustStatus(t, get(setup(t, nil, Config{Queue: q}, nil).as(theAdmin), "/admin/queue?p=4611686018427387905&limit=2"), http.StatusOK)
	if len(jobIDsShown(body)) != 0 {
		t.Errorf("huge page showed jobs")
	}
}

func TestQueueCountsUseLocale(t *testing.T) {
	assertQueueCountsUseLocale(t, queue.JobStats{"pending": 1234}, []string{"/admin/queue"}, ".fui-seglinks__count")
}

func assertQueueCountsUseLocale(t *testing.T, stats queue.JobStats, paths []string, selector string) {
	t.Helper()
	executable, ok := browserpath.Find()
	if !ok {
		t.Skip("Chrome required")
	}
	h := queueEnv(t, &fakeQueue{stats: stats}).as(theAdmin)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(i18n.WithContext(r.Context(), i18n.Locale{Tag: "ar-EG"})))
	}))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(chromedptest.Context(t, chromedptest.AllocatorOptions(chromedp.ExecPath(executable))), 30*time.Second)
	defer cancel()
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			var count string
			var image []byte
			mustNoErr(t, chromedp.Do(ctx, chromedp.Navigate(server.URL+path), chromedptest.Into(&count, chromedp.Text(chromedp.CSS(selector))), chromedptest.Into(&image, chromedp.FullScreenshot(90))))
			if out := os.Getenv("GOFASTR_TEST_SCREENSHOT"); out != "" {
				mustNoErr(t, os.WriteFile(out, image, 0600))
			}
			if count != "١٬٢٣٤" {
				t.Errorf("ar-EG count=%q, want ١٬٢٣٤", count)
			}
		})
	}
}
