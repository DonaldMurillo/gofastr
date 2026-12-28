package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

type refundInput struct {
	ID     string `path:"id" json:"-"`
	Notify bool   `query:"notify" json:"-"`
	Amount string `json:"amount"`
}

func echoRefund(_ context.Context, in refundInput) (refundInput, error) { return in, nil }

func TestToolAdapterBindsLikeTheRoute(t *testing.T) {
	out, err := ToolAdapter(Handler[refundInput, refundInput](echoRefund))(context.Background(), map[string]any{
		"id": "42", "notify": true, "amount": "9.50",
	})
	if err != nil || out.(refundInput) != (refundInput{ID: "42", Notify: true, Amount: "9.50"}) {
		t.Fatalf("got %+v %v", out, err)
	}
}

func TestToolAdapterRefusesUnknownKey(t *testing.T) {
	if _, err := ToolAdapter(Handler[refundInput, refundInput](echoRefund))(context.Background(), map[string]any{"id": "42", "amont": "9.50"}); err == nil {
		t.Fatal("misspelled param was dropped")
	}
}

func TestToolAdapterRefusesPathEscape(t *testing.T) {
	for _, id := range []string{"42/../7", "..", "4\n2", "a/b"} {
		if _, err := ToolAdapter(Handler[refundInput, refundInput](echoRefund))(context.Background(), map[string]any{"id": id}); err == nil {
			t.Errorf("path param %q accepted", id)
		}
	}
}

func TestToolAdapterPanicIsGeneric(t *testing.T) {
	boom := Handler[refundInput, refundInput](func(context.Context, refundInput) (refundInput, error) {
		panic("db password=hunter2")
	})
	if _, err := ToolAdapter(boom)(context.Background(), map[string]any{"id": "1"}); err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("panic leaked or vanished: %v", err)
	}
}

func TestToolAdapterNumberPathParam(t *testing.T) {
	out, err := ToolAdapter(Handler[refundInput, refundInput](echoRefund))(context.Background(), map[string]any{"id": float64(42)})
	if err != nil || out.(refundInput).ID != "42" {
		t.Fatalf("got %v %v", out, err)
	}
}

type metaInput struct {
	Meta map[string]any `json:"meta"`
}

func TestToolAdapterKeepsBigIntegers(t *testing.T) {
	echo := Handler[metaInput, metaInput](func(_ context.Context, in metaInput) (metaInput, error) { return in, nil })
	out, err := ToolAdapter(echo)(context.Background(), map[string]any{
		"meta": map[string]any{"n": json.Number("9007199254740993"), "small": float64(7)},
	})
	if err != nil {
		t.Fatal(err)
	}
	meta := out.(metaInput).Meta
	if n, ok := meta["n"].(json.Number); !ok || n.String() != "9007199254740993" {
		t.Errorf("big integer = %#v", meta["n"])
	}
	if s, ok := meta["small"].(float64); !ok || s != 7 {
		t.Errorf("small number = %#v", meta["small"])
	}
}

type foldTwinInput struct {
	Q     string `query:"q"`
	Limit int    `json:"limit"`
}

func echoFoldTwin(_ context.Context, in foldTwinInput) (foldTwinInput, error) { return in, nil }

func TestToolAdapterRefusesFoldedTwinAcrossHalves(t *testing.T) {
	for _, params := range []map[string]any{
		{"q": "safe", "Q": "danger"},
		{"Q": "danger", "q": "safe"},
		{"q": "safe", "Q": "danger", "limit": float64(5)},
		{"limit": float64(5), "LIMIT": float64(9)},
	} {
		out, err := ToolAdapter(Handler[foldTwinInput, foldTwinInput](echoFoldTwin))(context.Background(), params)
		if err == nil {
			t.Errorf("params %v accepted: %+v", params, out)
			continue
		}
		var he *Error
		if !errors.As(err, &he) || he.Code != 400 || he.Reason.Code() != ReasonJSONFoldedKeys.Code() {
			t.Errorf("params %v: want 400 %s, got %v", params, ReasonJSONFoldedKeys.Code(), err)
		}
	}
}

func TestToolAdapterFoldCheckKeepsLegitCalls(t *testing.T) {
	out, err := ToolAdapter(Handler[foldTwinInput, foldTwinInput](echoFoldTwin))(context.Background(),
		map[string]any{"q": "safe", "limit": float64(5)})
	if err != nil || out.(foldTwinInput) != (foldTwinInput{Q: "safe", Limit: 5}) {
		t.Fatalf("got %+v %v", out, err)
	}
	out, err = ToolAdapter(Handler[refundInput, refundInput](echoRefund))(context.Background(),
		map[string]any{"id": "42", "notify": true, "amount": "9.50"})
	if err != nil || out.(refundInput) != (refundInput{ID: "42", Notify: true, Amount: "9.50"}) {
		t.Fatalf("got %+v %v", out, err)
	}
}

func TestToolParamErrorsUseJSONTypes(t *testing.T) {
	for _, tc := range []struct {
		value any
		want  string
	}{
		{[]any{"x"}, "an array is not accepted here"},
		{map[string]any{"x": true}, "an object is not accepted here"},
		{nil, "null is not accepted here"},
		{(*string)(nil), "null is not accepted here"},
		{(*int)(nil), "null is not accepted here"},
		{[]string(nil), "null is not accepted here"},
		{[]byte(nil), "null is not accepted here"},
		{map[string]any(nil), "null is not accepted here"},
	} {
		var input struct {
			Query string `query:"q"`
		}
		err := bindToolParams(t.Context(), map[string]any{"q": tc.value}, &input)
		var refusal *Error
		if !errors.As(err, &refusal) || refusal.Code != 400 {
			t.Fatalf("refusal = %v; want typed 400", err)
		}
		if detail := fmt.Sprint(refusal.Params["detail"]); detail != tc.want {
			t.Errorf("detail = %q; want %q", detail, tc.want)
		}
	}
}

func TestToolParamUnknownTypeIsGeneric(t *testing.T) {
	if _, err := toolParamString(func() {}); err == nil || err.Error() != "the value could not be decoded" {
		t.Fatalf("unknown type refusal = %v", err)
	}
	var input struct{}
	err := bindToolParams(t.Context(), map[string]any{"q": func() {}}, &input)
	var refusal *Error
	if !errors.As(err, &refusal) || fmt.Sprint(refusal.Params["detail"]) != "the value could not be decoded" {
		t.Fatalf("unencodable params refusal = %v", err)
	}
}

func TestToolPathParamFollowsRoutePattern(t *testing.T) {
	type input struct {
		Path string `path:"path"`
	}
	ctx := WithRoutePattern(t.Context(), "/files/{path...}")
	for _, v := range []string{"a/b", "docs/report.pdf", "a/b/c"} {
		var in input
		if err := bindToolParams(ctx, map[string]any{"path": v}, &in); err != nil || in.Path != v {
			t.Errorf("catch-all %q: err=%v got=%q", v, err, in.Path)
		}
	}
	for _, v := range []string{"../etc/passwd", "a/../b", "a//b", "/abs", "a\u0000b", "a\nb"} {
		var in input
		if err := bindToolParams(ctx, map[string]any{"path": v}, &in); err == nil {
			t.Errorf("catch-all accepted %q", v)
		}
	}
	var strict, single input
	if err := bindToolParams(t.Context(), map[string]any{"path": "a/b"}, &strict); err == nil {
		t.Error("tool without route accepted slash")
	}
	if err := bindToolParams(WithRoutePattern(t.Context(), "/files/{name}"), map[string]any{"path": "a/b"}, &single); err == nil {
		t.Error("single-segment route accepted slash")
	}
}
