package interactive

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/render"
)

type testCustomEffect struct{}

func (testCustomEffect) rpcAttrs() map[string]string {
	return map[string]string{"data-cui-rpc-refresh": "items-list"}
}

func TestActionWriteAttrsCoversAllOptionsAndEffects(t *testing.T) {
	var zero Action
	if !zero.IsZero() {
		t.Fatalf("zero Action must report IsZero")
	}
	var b render.Buf
	zero.WriteAttrs(&b)
	if b.Len() != 0 {
		t.Fatalf("zero Action WriteAttrs wrote %q", b.HTML())
	}

	act := Post("/api/items/1/archive").
		WithBody(`{"force":true}`).
		WithConfirmDialog(Confirm{
			Title:   "Archive item?",
			Message: "This cannot be undone.",
			Accept:  "Archive",
			Danger:  true,
		}).
		OnSuccessToast("Archived").
		OnSuccessToastAction("Undo", Post("/api/items/1/restore")).
		OnErrorToast("Archive failed").
		OnSuccess(
			SetSignal("archived"),
			OpenWidget("confirm-done"),
			CloseWidget(),
			ResetForm(),
			Navigate("/catalog"),
			AfterText("Done"),
			AfterDisable(),
			ScrollTo("#top"),
			PushState("/catalog?archived=1"),
			testCustomEffect{},
		)

	if act.IsZero() {
		t.Fatalf("non-zero Action must not report IsZero")
	}
	act.WriteAttrs(&b)
	got := string(b.HTML())
	for _, want := range []string{
		`data-cui-rpc="/api/items/1/archive"`,
		`data-cui-rpc-method="POST"`,
		`data-cui-rpc-body="{&quot;force&quot;:true}"`,
		`data-cui-confirm="This cannot be undone."`,
		`data-cui-confirm-accept="Archive"`,
		`data-cui-confirm-title="Archive item?"`,
		`data-cui-confirm-tone="danger"`,
		`data-cui-rpc-success-toast="Archived"`,
		`data-cui-rpc-success-action=`,
		`data-cui-rpc-error-toast="Archive failed"`,
		`data-cui-rpc-signal="archived"`,
		`data-cui-rpc-open="confirm-done"`,
		`data-cui-rpc-close="true"`,
		`data-cui-rpc-reset="true"`,
		`data-cui-rpc-navigate="/catalog"`,
		`data-cui-rpc-after-text="Done"`,
		`data-cui-rpc-after-disable=""`,
		`data-cui-rpc-scroll-to="#top"`,
		`data-cui-push-state="/catalog?archived=1"`,
		`data-cui-rpc-refresh="items-list"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("WriteAttrs missing %q\ngot: %s", want, got)
		}
	}
}

func TestActionWriteAttrsPanicsWhenToastActionHasNoSuccessToast(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatalf("expected panic when OnSuccessToastAction is set without OnSuccessToast")
		}
	}()
	var b render.Buf
	Post("/api/x").OnSuccessToastAction("Undo", Post("/api/undo")).WriteAttrs(&b)
}

func TestActionWriteAttrsMatchesAttrsOnRepeatedEffects(t *testing.T) {
	act := Post("/api/items/1").
		WithConfirmDialog(Confirm{Title: "Confirm", Message: "Proceed?", Accept: "Yes", Cancel: "No", Danger: true}).
		OnSuccessToast("Done").
		OnSuccess(
			Navigate("/first"),
			Navigate("/last"),
			AfterText("first"),
			AfterText("second"),
			SetSignal("sig-a"),
			SetSignal("sig-b"),
			PushState("/p1"),
			PushState("/p2"),
		)
	var gotBuf, wantBuf render.Buf
	act.WriteAttrs(&gotBuf)
	wantBuf.WriteAttrs(act.Attrs())
	if gotBuf.HTML() != wantBuf.HTML() {
		t.Fatalf("WriteAttrs mismatch on repeated effects:\ngot:  %s\nwant: %s", gotBuf.HTML(), wantBuf.HTML())
	}
	if strings.Count(string(gotBuf.HTML()), "data-cui-rpc-navigate=") != 1 {
		t.Fatalf("expected single data-cui-rpc-navigate attribute, got %s", gotBuf.HTML())
	}
	if !strings.Contains(string(gotBuf.HTML()), `data-cui-rpc-navigate="/last"`) {
		t.Fatalf("expected last-write-wins navigate=/last, got %s", gotBuf.HTML())
	}
}
