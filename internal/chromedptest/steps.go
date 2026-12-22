package chromedptest

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

// Into runs a, a step of chromedp.Do, and stores its value in *dst.
func Into[T any](dst *T, a chromedp.Action[T]) chromedp.Action[chromedp.Void] {
	return func(ctx context.Context, t *chromedp.Target) (chromedp.Void, error) {
		v, err := a(ctx, t)
		if err != nil {
			return chromedp.Void{}, err
		}
		*dst = v
		return chromedp.Void{}, nil
	}
}

// EvalInto evaluates expr, a step of chromedp.Do, and decodes its result
// into dst, a pointer, as chromedp.Evaluate does, or drops it when dst is
// nil. A JavaScript null leaves dst unchanged where chromedp.Evaluate
// returns ErrJSNull.
func EvalInto(expr string, dst any, opts ...chromedp.EvaluateOption) chromedp.Action[chromedp.Void] {
	if dst == nil {
		return chromedp.Evaluate[chromedp.Void](expr, opts...)
	}
	if raw, ok := dst.(**runtime.RemoteObject); ok {
		return Into(raw, chromedp.Evaluate[*runtime.RemoteObject](expr, opts...))
	}
	opts = append([]chromedp.EvaluateOption{chromedp.EvalAsValue}, opts...)
	return func(ctx context.Context, t *chromedp.Target) (chromedp.Void, error) {
		obj, err := chromedp.Evaluate[*runtime.RemoteObject](expr, opts...)(ctx, t)
		if err != nil {
			return chromedp.Void{}, err
		}
		return chromedp.Void{}, decodeResult(obj, dst)
	}
}

func decodeResult(obj *runtime.RemoteObject, dst any) error {
	if b, ok := dst.(*[]byte); ok {
		*b = obj.Value
		return nil
	}
	value := []byte(obj.Value)
	if value == nil {
		if rv := reflect.ValueOf(dst); rv.Kind() == reflect.Pointer {
			switch rv.Elem().Kind() {
			case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Chan, reflect.Func, reflect.Interface:
			default:
				if obj.Type == runtime.RemoteObjectTypeUndefined {
					return chromedp.ErrJSUndefined
				}
				return chromedp.ErrJSNull
			}
		}
		value = []byte("null")
	}
	return json.Unmarshal(value, dst)
}

// PollInto polls expr, a step of chromedp.Do, until it is truthy and
// stores that value in *dst.
func PollInto[T any](expr string, dst *T, opts ...chromedp.PollOption) chromedp.Action[chromedp.Void] {
	return Into(dst, chromedp.Poll[T](expr, opts...))
}

// Send runs the protocol command, a step of chromedp.Do, and drops its
// result.
func Send[P, R any](cmd cdp.Command[P, R], params P) chromedp.Action[chromedp.Void] {
	return func(ctx context.Context, t *chromedp.Target) (chromedp.Void, error) {
		_, err := cdp.Call(ctx, t, cmd, params)
		return chromedp.Void{}, err
	}
}

// AttrInto runs a, a chromedp.AttributeValue step of chromedp.Do, and
// stores the attribute in *dst when the element has it.
func AttrInto(dst *string, a chromedp.Action[chromedp.AttributeResult]) chromedp.Action[chromedp.Void] {
	return func(ctx context.Context, t *chromedp.Target) (chromedp.Void, error) {
		r, err := a(ctx, t)
		if err == nil && r.Exists {
			*dst = r.Value
		}
		return chromedp.Void{}, err
	}
}

// MustDo runs actions in ctx and stops the test on the first error.
func MustDo(t testing.TB, ctx context.Context, actions ...chromedp.Action[chromedp.Void]) {
	t.Helper()
	if err := chromedp.Do(ctx, actions...); err != nil {
		t.Fatal(err)
	}
}

// MustDof runs actions in ctx and stops the test on the first error,
// prefixed with what the actions were doing.
func MustDof(t testing.TB, ctx context.Context, what string, actions ...chromedp.Action[chromedp.Void]) {
	t.Helper()
	if err := chromedp.Do(ctx, actions...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// PressEnter presses Enter as a keyboard does: one keyDown carrying the
// text, so a cancelled keydown also cancels a form's implicit
// submission. chromedp's KeyEvent sends the text as a separate char
// event, which submits a form whatever the keydown listeners did.
func PressEnter() chromedp.Action[chromedp.Void] {
	down := input.DispatchKeyEventParams{Type: input.DispatchKeyEventTypeKeyDown, Key: "Enter", Code: "Enter",
		WindowsVirtualKeyCode: 13, Text: "\r", UnmodifiedText: "\r"}
	up := input.DispatchKeyEventParams{Type: input.DispatchKeyEventTypeKeyUp, Key: "Enter", Code: "Enter",
		WindowsVirtualKeyCode: 13}
	return func(ctx context.Context, t *chromedp.Target) (chromedp.Void, error) {
		if _, err := Send(input.DispatchKeyEvent, down)(ctx, t); err != nil {
			return chromedp.Void{}, err
		}
		return Send(input.DispatchKeyEvent, up)(ctx, t)
	}
}
