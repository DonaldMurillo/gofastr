package livehub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/fanout"
)

// The numbers are live-data.md's, written out.

func TestSyncAndMutationBodiesAreUpTo64KiB(t *testing.T) {
	h, m := newTestHub(newMemStore()), uniq("mut")
	h.RegisterMutation(&MutationSpec{Name: m, Field: valField(h, uniq("ent")), Fn: func(context.Context, Change) error { return nil }})
	for _, c := range []struct {
		name  string
		serve http.HandlerFunc
		read  int // the answer to a body that was read and holds nothing
	}{
		{"sync", h.ServeSync, http.StatusOK},
		{"mutation", func(w http.ResponseWriter, r *http.Request) { h.ServeMutation(w, r, m) }, http.StatusBadRequest},
	} {
		for size, want := range map[int]int{64 << 10: c.read, 64<<10 + 1: http.StatusRequestEntityTooLarge} {
			body := "{" + strings.Repeat(" ", size-2) + "}"
			r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)).WithContext(asUser("u1"))
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			if c.serve(w, r); w.Code != want {
				t.Errorf("a %d-byte %s body = %d, want %d", size, c.name, w.Code, want)
			}
		}
	}
}

func TestEnvelopeIsUpTo64KiB(t *testing.T) {
	h := newTestHub(newMemStore())
	var body []byte
	h.fan.mu.Lock()
	h.fan.send, h.fan.nodeID = func(raw []byte, _ func(error)) { _, body, _ = fanout.Unwrap(raw) }, "node"
	h.fan.mu.Unlock()
	// send publishes one change whose id is n bytes and answers the
	// envelope's size and whether it still names the change.
	send := func(n int) (size int, kept bool) {
		h.fan.publish("x", []*group{{T: "t", C: []wireChange{{E: "issues", I: strings.Repeat("x", n)}}}})
		var env envelope
		if err := json.Unmarshal(body, &env); err != nil || len(env.By) != 1 {
			t.Fatalf("envelope %.200s: %v", body, err)
		}
		return len(body), len(env.By[0].C) == 1
	}
	one, _ := send(1)
	empty := one - 1
	if size, kept := send(64<<10 - empty); size != 64<<10 || !kept {
		t.Errorf("a 64 KiB envelope went out as %d bytes, its change kept = %v", size, kept)
	}
	if size, kept := send(64<<10 - empty + 1); kept {
		t.Errorf("an envelope of 64 KiB and a byte kept its change, in %d bytes", size)
	}
}
