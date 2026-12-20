package island

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/liveseam"
	"github.com/DonaldMurillo/gofastr/internal/streamtest"
)

// secretPatch is a value patch whose data a put-off stream must never
// see.
func secretPatch(mb liveseam.Mailbox, commit string) {
	mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: commit, Prev: "1", Rev: "2", Patch: []byte(`{"secret":1}`)})
}

// While a reset check the join budget put off waits, a value patch goes
// out at once as a quiet bump: no data, no record, flagged so the page
// rereads the value without counting a bump. That holds while the retry
// is asked for, while it runs and after a second put-off. A real bump in
// the same window makes the entry count. An explicit check still holds
// its addresses' patches, and once a check runs a patch carries its data
// again.
func TestMailboxPutOffPatchGoesAsAQuietBump(t *testing.T) {
	mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
	mb.Join(joined("a", "b"))
	drained := func() string { return strings.Join(eventsOf(mb.drain()), "|") }
	mb.Check(nil, liveseam.ThenReset)
	mb.startCheck()
	mb.checked(false)
	if got := drained(); got != `live {"r":1}` {
		t.Fatalf("drain after the put-off = %s, want the reset frame", got)
	}
	secretPatch(mb, "p1")
	if got := drained(); got != `live {"b":[{"k":"a","x":"p1","r":[],"q":1}]}` {
		t.Fatalf("drain while the check waits = %s, want a quiet bump naming no record", got)
	}
	secretPatch(mb, "p2")
	bump(mb, "a", 1, "c2", "secret")
	if got := drained(); got != `live {"b":[{"k":"a","x":["p2","c2"]}]}` {
		t.Fatalf("drain of a patch and a bump = %s, want one counted bump naming no record", got)
	}
	mb.retryBudget()
	secretPatch(mb, "p3")
	if mb.startCheck() == nil {
		t.Fatal("the retried check did not start")
	}
	secretPatch(mb, "p4")
	mb.checked(false)
	if got := drained(); got != `live {"b":[{"k":"a","x":["p3","p4"],"r":[],"q":1}]}|live {"stale":["a","b"]}` {
		t.Fatalf("drain across the retry and a second put-off = %s, want one quiet bump", got)
	}
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	secretPatch(mb, "p5")
	if got := drained(); got != "" {
		t.Fatalf("drain while an explicit check is asked = %s, want nothing", got)
	}
	mb.startCheck()
	mb.checked(true)
	secretPatch(mb, "p6")
	want := `live {"b":[{"k":"a","x":"p6","r":[],"q":1},{"k":"a","x":"p5","r":[],"pv":"1","v":"2","p":{"secret":1}}]}`
	if got := drained(); got != want {
		t.Fatalf("drain after the explicit check ran = %s, want the patch it reviewed and a quiet bump", got)
	}
	mb.retryBudget()
	mb.startCheck()
	mb.checked(true)
	secretPatch(mb, "p7")
	if got := drained(); !strings.Contains(got, `"x":"p7"`) || !strings.Contains(got, `"p":{"secret":1}`) || strings.Contains(got, `"q"`) {
		t.Fatalf("drain after the put-off check ran = %s, want the patch with its data", got)
	}
}

// Past the join budget, with no retry in sight, a pushed value still
// reaches every stream within a bound: the streams whose check ran get
// the patch, every other stream a quiet bump that rereads the value
// through the sync and carries none of the patch's data.
func TestPutOffStreamGetsEachValueWithoutItsData(t *testing.T) {
	const streams, share = 40, 8
	m := NewManager()
	m.recheckEvery, m.recheckSoon = time.Hour, time.Hour
	left := &atomic.Int32{}
	left.Store(share)
	mbs := make(chan liveseam.Mailbox, streams)
	isl, _ := liveseam.IslandsOf(m)
	isl.SetLiveHooks(&liveseam.Hooks{Admit: func(_ context.Context, _ url.Values, mb liveseam.Mailbox) (liveseam.Conn, string) {
		mb.Join(map[string]uint64{"a": 1})
		mbs <- mb
		return budgetConn{left}, `{"ready":1,"denied":[],"skipped":[]}`
	}})
	server := httptest.NewServer(http.HandlerFunc(m.ServeSSE))
	t.Cleanup(server.Close)
	logs := make([]*streamtest.Tail, streams)
	for i := range logs {
		resp, cancel := openStream(t, server.URL+"?session=s"+strconv.Itoa(i))
		t.Cleanup(func() { _ = resp.Body.Close() })
		t.Cleanup(cancel)
		logs[i] = streamtest.Read(resp.Body)
	}
	every := func(frame string) func() bool {
		return func() bool {
			for _, l := range logs {
				if !l.Has(frame) {
					return false
				}
			}
			return true
		}
	}
	waitFor(t, 5*time.Second, "every ready frame", every(`"ready":1`))
	all := make([]liveseam.Mailbox, streams)
	for i := range all {
		all[i] = <-mbs
		all[i].Check(nil, liveseam.ThenReset)
	}
	waitFor(t, 2*time.Second, "every stream's reset frame", every(`{"r":1}`))
	for _, mb := range all {
		secretPatch(mb, "p1")
	}
	waitFor(t, 2*time.Second, "the value on every stream", every(`"x":"p1"`))
	patched := 0
	for i, l := range logs {
		switch {
		case l.Has(`"secret"`):
			patched++
		case !l.Has(`"x":"p1","r":[],"q":1`):
			t.Fatalf("stream %d got the value as neither a patch nor a quiet bump", i)
		}
	}
	if patched > share {
		t.Fatalf("%d streams got the patch's data, want at most the %d whose check ran", patched, share)
	}
}
