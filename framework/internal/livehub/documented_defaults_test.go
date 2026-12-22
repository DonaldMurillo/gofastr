package livehub

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/db"
)

// The numbers are live-data.md's, written out.

func TestSyncBodyIsUpTo64KiB(t *testing.T) {
	h := newTestHub(newMemStore())
	for size, want := range map[int]int{64 << 10: http.StatusOK, 64<<10 + 1: http.StatusRequestEntityTooLarge} {
		body := []byte("{" + strings.Repeat(" ", size-2) + "}")
		if w := serveSync(h, asUser("u1"), body); w.Code != want {
			t.Errorf("a %d-byte sync body = %d, want %d", size, w.Code, want)
		}
	}
}

func TestEnvelopeIsUpTo64KiB(t *testing.T) {
	h, c := projectHub(t, nil)
	sizes := sentBodies(h)
	pad := strings.Repeat("x", 200)
	most := 0
	for n := 200; ; n++ {
		ctx, q := db.WithTxQueue(context.Background(), sqliteTx(t))
		for i := range n {
			if err := h.Notify(ctx, c, map[string]string{"id": itoa(i) + pad}); err != nil {
				t.Fatal(err)
			}
		}
		reset := h.batchOn(mustQueue(t, ctx)).groups[0].R
		q.RunAfterCommit()
		if reset {
			break
		}
		got := sizes()
		most = got[len(got)-1]
	}
	// The batch rounds each bump's size up, so it resets a little early.
	if most > 64<<10 || most < 60<<10 {
		t.Errorf("the largest envelope that kept its bumps is %d bytes, want just under 64 KiB", most)
	}
}
