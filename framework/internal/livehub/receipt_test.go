package livehub

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// receiptFor starts a receipt wanting addrs on the viewer ctx.
func receiptFor(t *testing.T, ctx context.Context, addrs ...string) (context.Context, *Receipt) {
	t.Helper()
	rc, ok := NewReceipt(ctx, EncodeJoin(addrs))
	if !ok {
		t.Fatalf("no receipt for %v", addrs)
	}
	return WithReceipt(ctx, rc), rc
}

type receiptOut struct {
	R int `json:"r"`
	B []struct {
		K  string          `json:"k"`
		X  string          `json:"x"`
		R  []string        `json:"r"`
		Pv string          `json:"pv"`
		V  string          `json:"v"`
		P  json.RawMessage `json:"p"`
	} `json:"b"`
}

func parseReceipt(t *testing.T, raw string) receiptOut {
	t.Helper()
	var out receiptOut
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatalf("receipt %q: %v", raw, err)
		}
	}
	return out
}

func TestReceiptWantBounds(t *testing.T) {
	for name, want := range map[string]string{
		"missing":     "",
		"past 4 KiB":  strings.Repeat("a", MaxReceipt+1),
		"not base64":  "!!",
		"empty array": EncodeJoin([]string{}),
		"not strings": base64.RawURLEncoding.EncodeToString([]byte(`[1]`)),
	} {
		if _, ok := NewReceipt(context.Background(), want); ok {
			t.Errorf("%s: a receipt started", name)
		}
	}
}

// A write's answer names what its commit bumped on the addresses the page
// wants, with the commit id the stream carries too, so the page applies
// it once.
func TestReceiptNamesTheWritersBumps(t *testing.T) {
	h, c := projectHub(t, nil)
	_, mb, _ := admit(t, h, asUser("u1"), "project/1")
	ctx, rc := receiptFor(t, asUser("u1"), "project/1", "project/2")
	h.Changed(ctx, "issues", "9", map[string]any{"project_id": "1"})
	if err := h.Notify(ctx, c, map[string]string{"id": "2"}); err != nil {
		t.Fatal(err)
	}
	if err := h.Notify(ctx, c, map[string]string{"id": "3"}); err != nil {
		t.Fatal(err)
	}
	out := parseReceipt(t, h.ReceiptHeader(ctx, rc))
	if len(out.B) != 2 {
		t.Fatalf("receipt %+v, want project/1 and project/2", out)
	}
	stream := mb.takeBumps()
	if len(stream) != 1 || out.B[0].K != "project/1" || out.B[0].X != stream[0].Commit {
		t.Fatalf("receipt entry %+v, stream bump %+v: want one commit id", out.B[0], stream)
	}
	if len(out.B[0].R) != 1 || out.B[0].R[0] != h.tag("", "issues", "9") {
		t.Fatalf("receipt tags %v", out.B[0].R)
	}
	if out.B[1].K != "project/2" || out.B[1].R != nil {
		t.Fatalf("a Notify entry %+v, want project/2 unkeyed", out.B[1])
	}
}

// A NotifyTo goes in only when the writer's audience is one it names,
// and a Send only when the writer is admitted.
func TestReceiptRunsTheJoinForAudiencesAndValues(t *testing.T) {
	h, c := projectHub(t, func(ctx context.Context, _ map[string]string) (string, error) {
		switch viewer(ctx) {
		case "owner":
			return "owner", nil
		case "stranger":
			return Deny, nil
		}
		return "member", nil
	})
	h.SetValues(c, func(context.Context, map[string]string, string) (uint64, map[string]any, error) {
		return 1, nil, nil
	})
	p := map[string]string{"id": "1"}
	for uid, want := range map[string]int{"owner": 2, "u2": 1, "stranger": 0} {
		ctx, rc := receiptFor(t, asUser(uid), "project/1")
		if err := h.NotifyTo(ctx, c, p, []string{"owner"}); err != nil {
			t.Fatal(err)
		}
		if err := h.Send(ctx, c, p, 1, 2, map[string]any{"n": 1}); err != nil {
			t.Fatal(err)
		}
		if got := len(parseReceipt(t, h.ReceiptHeader(ctx, rc)).B); got != want {
			t.Errorf("%s's receipt has %d entries, want %d", uid, got, want)
		}
	}
}

// A receipt keeps to the writer's tenant, and resets past a bound.
func TestReceiptBounds(t *testing.T) {
	h, c := projectHub(t, nil)
	h.SetValues(c, func(context.Context, map[string]string, string) (uint64, map[string]any, error) {
		return 1, nil, nil
	})
	ctx, rc := receiptFor(t, asUser("u1"), "project/1")
	if got := h.ReceiptHeader(ctx, rc); got != "" {
		t.Fatalf("a receipt of no commits is %q", got)
	}
	h.Changed(inTenant(ctx, "t2"), "issues", "9", map[string]any{"project_id": "1"})
	if got := h.ReceiptHeader(ctx, rc); got != "" {
		t.Fatalf("another tenant's commit went into the receipt: %q", got)
	}

	ctx, rc = receiptFor(t, asUser("u1"), "project/1")
	for range maxReceiptCommits + 1 {
		h.Changed(ctx, "issues", "9", map[string]any{"project_id": "1"})
	}
	if got := h.ReceiptHeader(ctx, rc); got != `{"r":1}` {
		t.Fatalf("past %d commits the receipt is %q, want a reset", maxReceiptCommits, got)
	}

	ctx, rc = receiptFor(t, asUser("u1"), "project/1")
	if err := h.Send(ctx, c, map[string]string{"id": "1"}, 1, 2, map[string]any{"s": strings.Repeat("x", MaxPatch-100)}); err != nil {
		t.Fatal(err)
	}
	h.Changed(ctx, "issues", "9", map[string]any{"project_id": "1"})
	if got := h.ReceiptHeader(ctx, rc); got != `{"r":1}` {
		t.Fatalf("a receipt past MaxReceipt is %q, want a reset", got)
	}

	ctx, rc = receiptFor(t, asUser("u1"), "project/1")
	rc.add("c1", []*group{{R: true}})
	if got := h.ReceiptHeader(ctx, rc); got != `{"r":1}` {
		t.Fatalf("a commit that passed a bound gave the receipt %q, want a reset", got)
	}
}

// A receipt header is ASCII: every other character of its JSON goes as a
// \u escape, an emoji as a surrogate pair, so a fetch that reads the
// header's bytes one per character parses the strings the stream
// carries. The 4 KiB bound counts the escaped header.
func TestReceiptHeaderIsASCII(t *testing.T) {
	h, c := projectHub(t, nil)
	h.SetValues(c, func(context.Context, map[string]string, string) (uint64, map[string]any, error) {
		return 1, nil, nil
	})
	p := map[string]string{"id": "1"}
	ctx, rc := receiptFor(t, asUser("u1"), "project/1")
	patch := map[string]any{"title": "Café résumé", "mood": "ship it 🚀"}
	if err := h.Send(ctx, c, p, 1, 2, patch); err != nil {
		t.Fatal(err)
	}
	raw := h.ReceiptHeader(ctx, rc)
	for i := range len(raw) {
		if raw[i] < 0x20 || raw[i] > 0x7e {
			t.Fatalf("receipt byte %d is %#x, want printable ASCII: %s", i, raw[i], raw)
		}
	}
	if !strings.Contains(raw, `\ud83d\ude80`) {
		t.Fatalf("the emoji is not a surrogate pair: %s", raw)
	}
	out := parseReceipt(t, raw)
	var got map[string]any
	if len(out.B) != 1 || json.Unmarshal(out.B[0].P, &got) != nil || got["title"] != patch["title"] || got["mood"] != patch["mood"] {
		t.Fatalf("receipt %s decodes to %+v, want the patch %v", raw, got, patch)
	}

	ctx, rc = receiptFor(t, asUser("u1"), "project/1")
	if err := h.Send(ctx, c, p, 2, 3, map[string]any{"s": strings.Repeat("é", 1500)}); err != nil {
		t.Fatal(err)
	}
	if got := h.ReceiptHeader(ctx, rc); got != `{"r":1}` {
		t.Fatalf("a receipt past MaxReceipt once escaped is %d bytes, want a reset", len(got))
	}
}

// Every receipt entry passes the writer's join after the commit: a
// change's bump and record tags, a Notify, and an address the write
// itself just revoked stay out for a writer the join refuses.
func TestReceiptEntryPassesTheWritersJoin(t *testing.T) {
	var revoked atomic.Bool
	h, c := projectHub(t, func(ctx context.Context, _ map[string]string) (string, error) {
		if viewer(ctx) == "stranger" || revoked.Load() {
			return Deny, nil
		}
		return "member", nil
	})
	write := func(ctx context.Context) {
		h.Changed(ctx, "issues", "9", map[string]any{"project_id": "1"})
		if err := h.Notify(ctx, c, map[string]string{"id": "2"}); err != nil {
			t.Fatal(err)
		}
	}
	ctx, rc := receiptFor(t, asUser("member"), "project/1", "project/2")
	write(ctx)
	if got := len(parseReceipt(t, h.ReceiptHeader(ctx, rc)).B); got != 2 {
		t.Fatalf("an admitted writer's receipt has %d entries, want 2", got)
	}
	ctx, rc = receiptFor(t, asUser("stranger"), "project/1", "project/2")
	write(ctx)
	if got := h.ReceiptHeader(ctx, rc); got != "" {
		t.Fatalf("a writer the join refuses got the receipt %s", got)
	}
	ctx, rc = receiptFor(t, asUser("member"), "project/1", "project/2")
	write(ctx)
	revoked.Store(true)
	if got := h.ReceiptHeader(ctx, rc); got != "" {
		t.Fatalf("a writer whose write revoked its access got the receipt %s", got)
	}
}

// A receipt runs the join only for addresses its commits hit, once per
// address however many commits hit it, and at most MaxJoin joins.
func TestReceiptJoinsOnlyTheAddressesItsCommitsHit(t *testing.T) {
	var calls atomic.Int32
	h, c := projectHub(t, func(context.Context, map[string]string) (string, error) {
		calls.Add(1)
		return "member", nil
	})
	want := make([]string, MaxJoin)
	for i := range want {
		want[i] = "project/" + itoa(i)
	}
	ctx, rc := receiptFor(t, asUser("u1"), want...)
	for range 3 {
		h.Changed(ctx, "issues", "9", map[string]any{"project_id": "1"})
	}
	if err := h.Notify(ctx, c, map[string]string{"id": "1"}); err != nil {
		t.Fatal(err)
	}
	if got := len(parseReceipt(t, h.ReceiptHeader(ctx, rc)).B); got != 4 || calls.Load() != 1 {
		t.Fatalf("4 commits on one of %d wanted addresses: %d entries, %d joins, want 4 and 1", MaxJoin, got, calls.Load())
	}

	h.AddSource(c, "everything", map[string]string{})
	calls.Store(0)
	rc = &Receipt{want: append(want, "project/x1", "project/x2")}
	ctx = WithReceipt(asUser("u1"), rc)
	h.Changed(ctx, "everything", "1", map[string]any{})
	h.ReceiptHeader(ctx, rc)
	if n := calls.Load(); n != MaxJoin {
		t.Fatalf("a commit hitting %d wanted addresses ran %d joins, want the cap %d", len(rc.want), n, MaxJoin)
	}
}

// A receipt's joins share the admission deadline: a join still running
// then drops its entries, no join starts after it, and the answer does
// not wait for one deadline per address.
func TestReceiptJoinsStopAtTheDeadline(t *testing.T) {
	var calls atomic.Int32
	h, _ := projectHub(t, func(ctx context.Context, _ map[string]string) (string, error) {
		calls.Add(1)
		<-ctx.Done()
		return "member", nil
	})
	ctx, rc := receiptFor(t, asUser("u1"), "project/1", "project/2", "project/3")
	for _, id := range []string{"1", "2", "3"} {
		h.Changed(ctx, "issues", id, map[string]any{"project_id": id})
	}
	start := time.Now()
	got := h.ReceiptHeader(ctx, rc)
	if took := time.Since(start); took > admitDeadline+time.Second {
		t.Fatalf("the receipt took %v, want at most the %v deadline", took, admitDeadline)
	}
	if got != "" {
		t.Fatalf("joins past the deadline let entries through: %s", got)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("%d joins ran, want 1: none starts after the deadline", n)
	}
}
