package load

import (
	"context"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/fixture"
)

// TestSmokeContention drives the native path's live mutation the way the
// optimistic-contention workload does: a write with the version the page
// shows commits and reaches a reader of the project; a write from a stale
// version answers 409 and the writer's page shows the value written first;
// a user outside the team cannot write at all.
func TestSmokeContention(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	root := startSmokeSUT(t, ctx, "native")
	project := fixture.ViewProject(2)
	issue := fixture.ContendedIssue(project)
	writers := fixture.Viewers(project)
	a, b := openSmokeKind(t, ctx, root, writers[0], "issue"), openSmokeKind(t, ctx, root, writers[1], "issue")
	reader := openSmokeOn(t, ctx, root, writers[2], project)
	id := strconv.Itoa(issue)

	start := shownRecord(a, issue)
	status := "done"
	if start.status == status {
		status = "todo"
	}
	res := a.write(ctx, "issues", id, "status", status)
	if res.err != nil || res.status != http.StatusOK || res.version != start.version+1 {
		t.Fatalf("write from version %d: status %d, committed %d, %v", start.version, res.status, res.version, res.err)
	}
	waitFor(t, "the reader's project screen shows the write", func() bool {
		reader.mu.Lock()
		defer reader.mu.Unlock()
		return reader.rows[issue].Version == res.version && reader.rows[issue].Status == status
	})

	// b clicks on what its page showed before a's write landed there.
	b.mu.Lock()
	r := b.live.recs["issues#"+id]
	r.v = "w" + strconv.Itoa(start.version)
	for _, s := range r.f {
		s.v = r.v
	}
	b.mu.Unlock()
	other := "todo"
	for _, v := range fixture.Statuses {
		if v != start.status && v != status {
			other = v
		}
	}
	stale := b.write(ctx, "issues", id, "status", other)
	if stale.status != http.StatusConflict {
		t.Fatalf("write from stale version %d: status %d, %v; want 409", start.version, stale.status, stale.err)
	}
	// The 409 carries the column it refused, at the version that won.
	if got := shownRecord(b, issue); got.version != res.version || got.status != status {
		t.Errorf("after the 409, b shows w%d %s; want w%d %s", got.version, got.status, res.version, status)
	}

	// A user outside the team gets no write trigger and cannot post one.
	_, _, outsider := smokeUsers(t)
	o := openClient(t, ctx, root, outsider, "issue", project)
	if res := o.write(ctx, "issues", id, "status", "doing"); res.err != errNoTrigger {
		t.Errorf("outsider %d found a write trigger on issue %d: %+v", outsider, issue, res)
	}
	code, _, err := o.postMutation(ctx, "issue-field", map[string]string{"e": "issues", "id": id, "field": "status", "value": "doing",
		"v": "w" + strconv.Itoa(res.version), "k": "outsider"}, "", "", "outsider")
	if err != nil || code != http.StatusNotFound {
		t.Errorf("outsider %d posted a write to issue %d: status %d, %v; want 404", outsider, issue, code, err)
	}
}

type recordView struct {
	version          int
	status, priority string
}

func shownRecord(c *client, issue int) recordView {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.live.recs["issues#"+strconv.Itoa(issue)]
	if r == nil {
		return recordView{}
	}
	return recordView{version: versionNumber(r.v), status: r.slot("status").html, priority: r.slot("priority").html}
}
