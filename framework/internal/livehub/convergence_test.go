package livehub

import (
	"context"
	"fmt"
	"math/rand/v2"
	"runtime"
	"sync"
	"testing"
	"time"
)

// model is a permission table the channel joins read, so a test can
// change who may join what and check the hub follows.
type model struct {
	mu      sync.Mutex
	members map[string]map[string]bool // user → project → member
}

func (m *model) join(ctx context.Context, p map[string]string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.members[viewer(ctx)][p["id"]] {
		return "member", nil
	}
	return Deny, nil
}

func (m *model) set(user, project string, on bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.members[user] == nil {
		m.members[user] = map[string]bool{}
	}
	m.members[user][project] = on
}

func (m *model) is(user, project string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.members[user][project]
}

// runChecks does what a stream does with the checks its mailbox was
// asked for: rerun the joins they name, as the stream's viewer.
func runChecks(s *stream, mb *fakeMailbox) {
	for _, c := range mb.takeChecks() {
		s.Recheck(asUser(s.user), c.addrs, false)
	}
}

// Random writes and membership changes: after each step's checks ran,
// every stream holds exactly the projects its user may still join of the
// ones it joined, and every issue write reached exactly the streams
// holding its old or new project.
func TestModelMembershipsTrackPermissions(t *testing.T) {
	for seed := range uint64(5) {
		t.Run(fmt.Sprint("seed", seed), func(t *testing.T) {
			w := newModelWorld(t, seed)
			for step := range 300 {
				w.step(step)
				w.checkHeld(step)
			}
		})
	}
}

// modelTab is one open stream of the model test and its mailbox.
type modelTab struct {
	s  *stream
	mb *fakeMailbox
}

// modelWorld is the hub, the permission model and the open tabs one seed
// of TestModelMembershipsTrackPermissions drives.
type modelWorld struct {
	t        *testing.T
	rng      *rand.Rand
	m        *model
	h        *Hub
	users    []string
	projects []string
	tabs     []modelTab
	issueAt  map[string]string
}

// newModelWorld seeds the memberships at random and opens two tabs per
// user, each asking for every project.
func newModelWorld(t *testing.T, seed uint64) *modelWorld {
	w := &modelWorld{
		t:        t,
		rng:      rand.New(rand.NewPCG(seed, 1)),
		m:        &model{members: map[string]map[string]bool{}},
		users:    []string{"u1", "u2", "u3"},
		projects: []string{"1", "2", "3", "4"},
		issueAt:  map[string]string{},
	}
	for _, u := range w.users {
		for _, p := range w.projects {
			w.m.set(u, p, w.rng.IntN(3) > 0)
		}
	}
	w.h = newTestHub(newMemStore())
	c := testChannel(w.h, "project/{id}", w.m.join)
	w.h.AddSource(c, "issues", map[string]string{"project_id": "id"})
	w.h.RegisterRecheckOn("memberships", "user_id")
	var addrs []string
	for _, p := range w.projects {
		addrs = append(addrs, "project/"+p)
	}
	for _, u := range w.users {
		for range 2 {
			s, mb, _ := admit(t, w.h, asUser(u), addrs...)
			w.tabs = append(w.tabs, modelTab{s, mb})
		}
	}
	return w
}

// step takes one random model step: an issue write two times in three,
// otherwise a membership flip.
func (w *modelWorld) step(step int) {
	switch w.rng.IntN(3) {
	case 0, 1:
		w.moveIssue(step)
	case 2:
		w.flipMembership()
	}
}

// moveIssue writes a random issue into a random project and checks the
// bumps it sent.
func (w *modelWorld) moveIssue(step int) {
	id := fmt.Sprint(w.rng.IntN(10))
	to := w.projects[w.rng.IntN(len(w.projects))]
	from := w.issueAt[id]
	w.issueAt[id] = to
	want := w.holders(from, to)
	w.h.Changed(context.Background(), "issues", id, map[string]any{"project_id": []any{from, to}})
	for _, tb := range w.tabs {
		w.checkBumps(step, tb, want[tb.s], id, from, to)
	}
}

// holders lists the streams holding project to, or project from when it
// is set.
func (w *modelWorld) holders(from, to string) map[*stream]bool {
	want := map[*stream]bool{}
	w.h.mu.Lock()
	defer w.h.mu.Unlock()
	for _, tb := range w.tabs {
		if tb.s.joined["project/"+to] != nil || from != "" && tb.s.joined["project/"+from] != nil {
			want[tb.s] = true
		}
	}
	return want
}

// checkBumps fails unless tb got a bump exactly when wanted, and only
// for projects its user may join.
func (w *modelWorld) checkBumps(step int, tb modelTab, wanted bool, id, from, to string) {
	got := tb.mb.bumped()
	if wanted != (len(got) > 0) {
		w.t.Fatalf("step %d: issue %s %s→%s reached %s's stream %v, want %v", step, id, from, to, tb.s.user, got, wanted)
	}
	for _, a := range got {
		if !w.m.is(tb.s.user, a[len("project/"):]) {
			w.t.Fatalf("step %d: %s got a bump of %s it may not join", step, tb.s.user, a)
		}
	}
}

// flipMembership toggles one random membership, announces it and runs
// the checks it asked every stream for.
func (w *modelWorld) flipMembership() {
	u := w.users[w.rng.IntN(len(w.users))]
	p := w.projects[w.rng.IntN(len(w.projects))]
	w.m.set(u, p, !w.m.is(u, p))
	w.h.Changed(context.Background(), "memberships", uniq("m"), map[string]any{"user_id": u})
	for _, tb := range w.tabs {
		runChecks(tb.s, tb.mb)
		tb.mb.takeBumps()
	}
}

// checkHeld fails when a stream still holds a project its user lost.
func (w *modelWorld) checkHeld(step int) {
	w.h.mu.Lock()
	for _, tb := range w.tabs {
		if a, ok := w.lostHeld(tb); ok {
			w.h.mu.Unlock()
			w.t.Fatalf("step %d: %s still holds %s after losing it", step, tb.s.user, a)
		}
	}
	w.h.mu.Unlock()
}

// lostHeld returns a project tb still holds that its user may no longer
// join. The caller holds the hub's lock.
func (w *modelWorld) lostHeld(tb modelTab) (string, bool) {
	for a := range tb.s.joined {
		if !w.m.is(tb.s.user, a[len("project/"):]) {
			return a, true
		}
	}
	return "", false
}

// Streams opening, writing, rechecking and closing at once leave no
// index entry and no goroutine behind; the hub starts none per event.
func TestConcurrentStreamsLeaveNothingBehind(t *testing.T) {
	h, c := projectHub(t, nil)
	h.RegisterRecheckOn("memberships", "user_id")
	before := runtime.NumGoroutine()
	var wg sync.WaitGroup
	for w := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 50 {
				user := fmt.Sprint("u", w)
				mb := newMailbox()
				conn, _ := h.Admit(inTenant(asUser(user), fmt.Sprint("t", i%2)), joinQuery("project/1", fmt.Sprint("project/", i)), mb)
				h.Changed(context.Background(), "issues", fmt.Sprint(i), map[string]any{"project_id": "1"})
				_ = h.Notify(inTenant(context.Background(), "t1"), c, map[string]string{"id": "1"})
				h.Changed(context.Background(), "memberships", "x", map[string]any{"user_id": user})
				conn.Recheck(asUser(user), nil, i%2 == 0)
				conn.Close()
			}
		}()
	}
	wg.Wait()
	if !h.emptyIndexes() {
		t.Fatal("indexes left after every stream closed")
	}
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > before+2 {
		if time.Now().After(deadline) {
			t.Fatalf("goroutines grew from %d to %d", before, runtime.NumGoroutine())
		}
		time.Sleep(5 * time.Millisecond)
	}
}
