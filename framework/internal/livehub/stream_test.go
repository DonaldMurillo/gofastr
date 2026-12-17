package livehub

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/island"
	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/handler"
)

func readUntil(t *testing.T, body io.Reader, want string) string {
	t.Helper()
	var buf strings.Builder
	tmp := make([]byte, 4096)
	for !strings.Contains(buf.String(), want) {
		n, err := body.Read(tmp)
		buf.Write(tmp[:n])
		if err != nil {
			t.Fatalf("stream ended before %q: %v\n%s", want, err, buf.String())
		}
	}
	return buf.String()
}

var helloRe = regexp.MustCompile(`data: \{"c":"([^"]+)"\}`)

// A write reaches an open stream as a numbered live frame naming only the
// subscription, and closing every stream leaves no connection, index
// entry or goroutine behind.
func TestStreamCarriesStaleFramesAndCleansUp(t *testing.T) {
	before := runtime.NumGoroutine()
	s := newMemStore()
	h := newTestHub(s)
	e := uniq("ent")
	spec := listRegion(h, e, "grp")
	s.put(e, map[string]any{"id": "1", "grp": "a", "val": "SECRET-VALUE"})
	mgr := island.NewManager(island.WithSSEHeartbeat(50 * time.Millisecond))
	h.Attach(mgr)
	client := &http.Client{Transport: &http.Transport{}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(handler.SetUser(r.Context(), testUser{"u1"}))
		mgr.ServeSSEWithPresence(w, r, island.PresenceIdentityFromContext(r.Context()), island.PresenceTopics{})
	}))

	var cancels []context.CancelFunc
	for i := range 3 {
		ctx, cancel := context.WithCancel(t.Context())
		cancels = append(cancels, cancel)
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"?session=s"+itoa(i), nil)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out := readUntil(t, resp.Body, `{"c":"`)
		out = readUntil(t, io.MultiReader(strings.NewReader(out), resp.Body), `"}`)
		conn := helloRe.FindStringSubmatch(out)[1]
		d := h.sign("u1", descriptor{Name: spec.Name, Params: map[string]string{"grp": "a"}})
		if _, status := syncAs(h, "u1", syncRequest{C: conn, Subs: []syncSub{{I: 2, D: d}}, Recs: map[string]map[string]string{e: {"1": ""}}}); status != http.StatusOK {
			t.Fatalf("sync status %d", status)
		}
		h.Changed(context.Background(), e, "1", map[string]any{"grp": "a"})
		out = readUntil(t, resp.Body, `{"s":[0,2]}`)
		if !regexp.MustCompile(`id: \d+\nevent: live\ndata: \{"s":\[0,2\]\}`).MatchString(out) {
			t.Fatalf("stale frame is not a numbered live event:\n%s", out)
		}
		if strings.Contains(out, "SECRET") || strings.Contains(out, e) {
			t.Fatalf("a frame named the entity or carried a value:\n%s", out)
		}
	}

	for _, cancel := range cancels {
		cancel()
	}
	client.CloseIdleConnections()
	server.Close()
	waitForCleanup(t, h, before)
}

// waitForCleanup waits for every hub index entry and stream goroutine to
// go, and dumps the goroutines if they do not.
func waitForCleanup(t *testing.T, h *Hub, before int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		h.mu.Lock()
		left := len(h.conns) + len(h.topicConns) + len(h.prefixConns) + len(h.entityConns)
		h.mu.Unlock()
		if left == 0 && runtime.NumGoroutine() <= before+1 {
			return
		}
		if time.Now().After(deadline) {
			buf := make([]byte, 1<<16)
			t.Log(string(buf[:runtime.Stack(buf, true)]))
			t.Fatalf("after close: %d hub entries, %d goroutines (started with %d)", left, runtime.NumGoroutine(), before)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestFanoutCarriesTopicsToOtherReplicas(t *testing.T) {
	f := fanout.NewInProcess()
	a, b := newTestHub(newMemStore()), newTestHub(newMemStore())
	stopA, err := a.SetFanout(f)
	if err != nil {
		t.Fatal(err)
	}
	defer stopA()
	stopB, err := b.SetFanout(f)
	if err != nil {
		t.Fatal(err)
	}
	b.Attach(island.NewManager()) // only a replica serving pages listens
	e := uniq("ent")
	valField(a, e) // every replica runs the same registration
	valField(b, e)
	c := newFakeConn("far", "u1")
	b.Open(c)
	cs, _ := b.conn("far")
	b.install(cs, map[int][]string{recordsSub: []string{recordTopic(e, "7")}}, nil, 0)

	a.Changed(context.Background(), e, "7", nil)
	deadline := time.Now().Add(2 * time.Second)
	for {
		c.mu.Lock()
		got := c.stale[recordsSub]
		c.mu.Unlock()
		if got {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("a change on one replica never marked a stream on the other")
		}
		time.Sleep(10 * time.Millisecond)
	}
	c.take()
	stopB()
	a.Changed(context.Background(), e, "7", nil)
	time.Sleep(50 * time.Millisecond)
	if got := c.take(); slices.Contains(got, recordsSub) {
		t.Fatal("a stopped replica still received changes")
	}
}

type idOnlyUser struct{ id string }

func (u idOnlyUser) GetID() string { return u.id }

// Security F4: a user type with GetID and no GetEmail is still a signed-in
// viewer. Its stream belongs to it, another user's sync is not tracked on
// it, and its descriptors verify for no other user.
func TestViewerNeedsOnlyGetID(t *testing.T) {
	h := newTestHub(newMemStore())
	spec := listRegion(h, uniq("ent"), "grp")
	mgr := island.NewManager(island.WithSSEHeartbeat(50 * time.Millisecond))
	h.Attach(mgr)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(handler.SetUser(r.Context(), idOnlyUser{"u1"}))
		mgr.ServeSSEWithPresence(w, r, island.PresenceIdentityFromContext(r.Context()), island.PresenceTopics{})
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"?session=s1", nil)
	resp, err := (&http.Client{Transport: &http.Transport{}}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out := readUntil(t, resp.Body, `{"c":"`)
	out = readUntil(t, io.MultiReader(strings.NewReader(out), resp.Body), `"}`)
	conn := helloRe.FindStringSubmatch(out)[1]

	as := func(uid string) context.Context { return handler.SetUser(context.Background(), idOnlyUser{uid}) }
	if got := viewer(as("u1")); got != "u1" {
		t.Fatalf("viewer %q, want u1", got)
	}
	if cs, ok := h.conn(conn); !ok || cs.conn.UserID() != viewer(as("u1")) {
		t.Fatal("the stream's own user is not tracked on it")
	}
	for _, other := range []context.Context{as("u2"), context.Background()} {
		if cs, ok := h.conn(conn); ok && cs.conn.UserID() == viewer(other) {
			t.Fatalf("a sync as %q is tracked on u1's stream", viewer(other))
		}
	}
	d := h.sign(viewer(as("u1")), descriptor{Name: spec.Name, Params: map[string]string{"grp": "a"}})
	if _, ok := h.verify(viewer(as("u2")), d); ok {
		t.Fatal("u1's descriptor verified for u2")
	}
}
